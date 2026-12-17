package dashboard

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/approvals"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/scrub"
)

// person_hold.go turns a person-only route's refusal of an AI agent into a
// request the person approves (approvals plan
// docs/plans/approvals-inbox-plan-2026-12-15.md 0.2 and 5.2, the 2026-12-15
// demo: a browser an agent started is attributed to the agent, so Terminals >
// Sandboxes > Connect to SandHold was refused there with no way past).
//
// Each row of personOnlyRoutes is a route whose handler refuses a caller the
// daemon attributes to an agent (403 agent_initiated). reg wraps exactly
// those (holdPersonOnly). For an agent's caller the request is not run and
// not refused: the daemon's hold store (Options.PendingLaunches, the store
// held launches use) keeps an action that replays this exact request, and
// the caller gets 202 {code: "approval_required", request_id}. The person
// approves it once, on the Approvals page in their own browser or with
// `observer approvals approve <id>`; the replay carries
// dashapi.WithPersonApproval, which the route's own refusal lets through, and
// its answer goes only to the person who approved. Nothing is redone by the
// agent. An exception the person made (approvals.Store, a span other than
// once) covers a later request of the same kind and subject, which then runs
// at once, recorded as covered; a request with a field marked to look at
// twice is never covered. A person's own request is never held. Who may
// approve is the decision gate's (decision_gate.go): never an agent.

// personHeldTTL is how long a held person-only request waits (plan 5.2).
const personHeldTTL = 24 * time.Hour

// maxPersonHeldBody bounds a held person-only request's body (each is a
// few hundred bytes).
const maxPersonHeldBody = 64 << 10

// personOnlyRoute is one route that only a person may take.
type personOnlyRoute struct {
	// pattern is the registered mux pattern (an ExtraRoute's, with its
	// method).
	pattern string
	// kind is the stable id exceptions are keyed on; what is its words.
	kind, what string
	// subject is what inside the kind a request is bound to (nil: the kind
	// alone, an action on this machine with no operand).
	subject func(members map[string]string) string
	// warn marks body members the person looks at twice: a request with one
	// is never covered by an exception and takes no lasting span.
	warn map[string]string
}

// subjectMembers binds a request to the named body members.
func subjectMembers(names ...string) func(map[string]string) string {
	return func(m map[string]string) string {
		parts := make([][2]string, 0, len(names))
		for _, n := range names {
			parts = append(parts, [2]string{n, m[n]})
		}
		return approvals.SubjectOf(parts...)
	}
}

// personOnlyRoutes is THE table of person-only routes held for the person
// (one row per route; TestPersonOnlyRoutesAreRegistered pins each pattern to
// a real registration).
var personOnlyRoutes = []personOnlyRoute{
	{
		pattern: "POST /api/terminal/sandbox/sandhold/connect", kind: "sandhold.connect",
		what:    "Connect this machine to SandHold",
		subject: subjectMembers("node"),
		warn:    map[string]string{"account": "creates a SandHold account and accepts the node's terms for you"},
	},
	{pattern: "POST /api/terminal/sandbox/sandhold/disconnect", kind: "sandhold.disconnect", what: "Disconnect this machine from SandHold"},
	{pattern: "POST /api/terminal/sandbox/sandhold/open", kind: "sandhold.open", what: "Open the SandHold portal signed in"},
	{pattern: "POST /api/terminal/sandbox/sandhold/use", kind: "sandhold.use", what: "Use SandHold for this machine's sandboxed terminals"},
	{pattern: "POST /api/terminal/sandbox/sandhold/use/undo", kind: "sandhold.use.undo", what: "Stop using SandHold for this machine's sandboxed terminals"},
	{
		pattern: "POST /api/terminal/sandbox/hosted/consent", kind: "sandbox.hosted.consent",
		what:    "Agree to what a hosted sandbox sends from this machine",
		subject: subjectMembers("provider", "workspace", "repository", "revoke"),
	},
}

// personOnlyRouteFor returns the table row of a registered pattern.
func personOnlyRouteFor(pattern string) (personOnlyRoute, bool) {
	for _, r := range personOnlyRoutes {
		if r.pattern == pattern {
			return r, true
		}
	}
	return personOnlyRoute{}, false
}

// holdPersonOnly wraps a person-only route's handler: an agent's request is
// held for the person (or run under the person's exception), anything else
// passes unchanged. A pattern that is not a row is returned as it is.
func (s *Server) holdPersonOnly(pattern string, h http.HandlerFunc) http.HandlerFunc {
	row, ok := personOnlyRouteFor(pattern)
	if !ok {
		return h
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if _, approved := dashapi.PersonApproved(r.Context()); approved {
			h(w, r) // the person's approved replay
			return
		}
		initiator, parent := s.launchOrigin(r)
		if initiator != dashapi.InitiatorAgent {
			h(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxPersonHeldBody+1))
		if err != nil {
			http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
			return
		}
		if len(body) > maxPersonHeldBody {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		if name, dup := foldedDuplicateMember(body); dup {
			writePendingError(w, http.StatusBadRequest, dashapi.PendingCodeDuplicateMember,
				"an agent asked for this, and its body names "+strconv.Quote(name)+" more than once, so what it would do cannot be shown for an approval; nothing was held. Send each member once.")
			return
		}
		details, members := personOnlyDetails(row, body)
		subject := ""
		if row.subject != nil {
			subject = row.subject(members)
		}
		store := s.approvalsStore()
		if ex, ok := store.Covering(row.kind, subject, "", toApprovalDetails(details)); ok {
			_ = store.Closed(approvals.Record{
				ID: "covered-" + ex.ID + "-" + strconv.Itoa(ex.Uses), Kind: row.kind, KindLabel: row.what, Subject: subject,
				What: row.what, Details: toApprovalDetails(details), Agent: parent, State: approvals.StateCovered, ExceptionID: ex.ID,
				DecidedBy: ex.DecidedBy, Via: "exception",
			})
			h(w, r.WithContext(dashapi.WithPersonApproval(r.Context(), dashapi.PersonApproval{ExceptionID: ex.ID})))
			return
		}
		s.holdForPerson(w, r, row, body, details, subject, h, parent)
	}
}

// holdForPerson records the hold and answers 202 approval_required.
func (s *Server) holdForPerson(w http.ResponseWriter, r *http.Request, row personOnlyRoute, body []byte, details []dashapi.PendingLaunchDetail, subject string, h http.HandlerFunc, parent string) {
	if s.opts.PendingLaunches == nil {
		writePendingError(w, http.StatusForbidden, dashapi.PendingCodeConfirmRefused,
			"an AI agent asked to "+lowerFirst(row.what)+"; only a person does that, and this dashboard cannot hold it for you: do it yourself in your own browser")
		return
	}
	method, target, header, remote := r.Method, r.URL.String(), r.Header.Clone(), r.RemoteAddr
	local := r.Context().Value(http.LocalAddrContextKey)
	var heldID string
	start := func(ctx context.Context) (dashapi.PendingLaunchResult, error) {
		ctx = dashapi.WithPersonApproval(ctx, dashapi.PersonApproval{RequestID: heldID})
		if a, ok := local.(net.Addr); ok {
			ctx = context.WithValue(ctx, http.LocalAddrContextKey, a)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(body)) //nolint:gosec // G704: the held request replayed in process through the route handler h, never sent over the network
		if err != nil {
			return dashapi.PendingLaunchResult{}, err
		}
		req.Header, req.RemoteAddr = header, remote
		rec := &captureWriter{header: http.Header{}}
		h(rec, req)
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		return dashapi.PendingLaunchResult{Status: rec.status, ContentType: rec.header.Get("Content-Type"), Body: rec.buf.Bytes()}, nil
	}
	held, err := s.opts.PendingLaunches.Hold(dashapi.PendingLaunch{
		Front: "dashboard", What: row.what, Details: details, Initiator: dashapi.InitiatorAgent, ParentSessionID: parent,
		Kind: row.kind, KindLabel: row.what, Subject: subject, TTL: personHeldTTL,
	}, start)
	if err != nil {
		writePendingFailure(w, err)
		return
	}
	heldID = held.ID
	_ = s.approvalsStore().Opened(approvals.Record{
		ID: held.ID, Kind: row.kind, KindLabel: row.what, Subject: subject, What: row.what,
		Details: toApprovalDetails(details), Agent: parent, OpenedAt: held.CreatedAt,
	})
	short := approvals.Short(held.ID)
	writeJSONStatus(w, http.StatusAccepted, map[string]any{
		"code":       approvalRequiredCode,
		"request_id": held.ID,
		"error": "Waiting for your approval (request " + short + "): " + row.what + ". " +
			"Observer attributes this browser or process to an AI agent, so it holds the request for you instead of refusing it.",
		"fix":            "Approve it from your own browser on the Approvals page (/approvals?item=" + short + "), or in your own terminal with `observer approvals approve " + short + "`. It then runs once, as it was asked.",
		"approvals_path": "/approvals?item=" + held.ID,
		"pending":        held,
	})
}

// approvalRequiredCode is the 202 code of a held person-only request.
const approvalRequiredCode = "approval_required"

// personOnlyDetails is every field a held person-only request is bound to:
// the body's top-level members in order, secret-looking values masked, the
// row's warn members marked. members returns the shown values by name for
// the subject.
func personOnlyDetails(row personOnlyRoute, body []byte) ([]dashapi.PendingLaunchDetail, map[string]string) {
	members := map[string]string{}
	list, ok := orderedMembers(body)
	if !ok {
		var out []dashapi.PendingLaunchDetail
		if t := strings.TrimSpace(string(body)); t != "" {
			out = append(out, dashapi.PendingLaunchDetail{Label: "body", Value: clampDetailValue(scrub.MaskCertainSecrets(t)), Warn: true})
		}
		return out, members
	}
	out := make([]dashapi.PendingLaunchDetail, 0, len(list))
	for _, m := range list {
		d := dashapi.PendingLaunchDetail{Label: m.key, Value: clampDetailValue(scrub.MaskCertainSecrets(m.value))}
		if why, ok := row.warn[m.key]; ok && m.value != "" && m.value != "null" {
			d.Value, d.Warn = why, true
		}
		if scrub.SecretName(m.key) {
			d.Value, d.Warn = maskedDetail, true
		}
		if d.Value != m.value {
			// A changed value (cut, masked, explained) never binds a subject
			// the person did not see.
			members[m.key] = d.Value
		} else {
			members[m.key] = m.value
		}
		out = append(out, d)
	}
	if len(out) == 0 {
		out = append(out, dashapi.PendingLaunchDetail{Label: "on", Value: "this machine"})
	}
	return out, members
}

// toApprovalDetails converts shown details for the register.
func toApprovalDetails(in []dashapi.PendingLaunchDetail) []approvals.Detail {
	out := make([]approvals.Detail, len(in))
	for i, d := range in {
		out[i] = approvals.Detail{Label: d.Label, Value: d.Value, Warn: d.Warn}
	}
	return out
}

// lowerFirst lower-cases a sentence's first letter.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}
