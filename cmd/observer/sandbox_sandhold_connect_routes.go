//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_connect_routes.go is the SandHold card's Connect and
// Disconnect buttons (Rahul, 2026-11-28: connecting runs from the dashboard,
// not the command line). The daemon runs the same browser sign-in
// `observer sandbox connect` runs (sandbox_sandhold_connect.go, one
// implementation); the card shows the code, opens the node's approval page in
// a new tab, and polls until the person approved, refused, or the code ran
// out.
//
//   - POST /api/terminal/sandbox/sandhold/connect {"node"?} starts a sign-in
//     (one at a time, at most sandholdFlowMax long) and answers once the node
//     gave the code.
//   - GET  /api/terminal/sandbox/sandhold/connect is where it stands.
//   - POST /api/terminal/sandbox/sandhold/connect/cancel stops it.
//   - POST /api/terminal/sandbox/sandhold/connect/org {"node"?} connects as an
//     enrolled member of the Observer org (`observer sandbox connect --org`),
//     in one step; absent from a build without the org enrolment.
//   - POST /api/terminal/sandbox/sandhold/disconnect is
//     `observer sandbox disconnect`.
//
// The rules a state-changing local action follows here: every route is
// owner-local (CapabilityLocal: a paired remote viewer reaches none); each
// needs the confirm token in its header with its cookie (a double submit no
// other site can make, so it is the CSRF check), and a POST needs a JSON
// body; a connect an AI agent's process sent (the launch hold's caller
// attribution, Options.LaunchCaller) is refused, since connecting signs this
// machine in to an account and only a person does that (the guard asks too:
// rules_selfapproval.go). The key the node gives never reaches the browser:
// it goes from the sign-in into the keystore, and every answer is written
// through sandholdDashJSON.

// sandholdCaller resolves who sent a dashboard request (the launch hold's
// resolver): dashapi.InitiatorAgent when an AI agent's process sent it.
type sandholdCaller func(ctx context.Context, client, server netip.AddrPort) (initiator, parentSession string)

// The bounds of one dashboard sign-in.
const (
	// sandholdFlowMax is the longest a sign-in runs (a node's code works
	// ten minutes; this bounds a node that names a longer one).
	sandholdFlowMax = 15 * time.Minute
	// sandholdStartWait is how long the start waits for the node's code.
	sandholdStartWait = 30 * time.Second
	// sandholdOrgTimeout bounds the org connect (token, whoami, targets).
	sandholdOrgTimeout = time.Minute
)

// The states of a dashboard sign-in.
const (
	sandholdFlowIdle      = "idle"
	sandholdFlowStarting  = "starting"
	sandholdFlowWaiting   = "waiting"
	sandholdFlowConnected = "connected"
	sandholdFlowDenied    = "denied"
	sandholdFlowExpired   = "expired"
	sandholdFlowCancelled = "cancelled"
	sandholdFlowNoSignIn  = "no_sign_in"
	sandholdFlowFailed    = "failed"
)

// sandholdFlowRunning reports a state the sign-in is still in.
func sandholdFlowRunning(state string) bool {
	return state == sandholdFlowStarting || state == sandholdFlowWaiting
}

// sandholdFlowEnd is one row of how a sign-in ended: the first row whose
// test holds names the state and what the card says. An empty msg means
// the error's own words.
type sandholdFlowEnd struct {
	is              func(error) bool
	state, msg, fix string
}

func sandholdErrIs(target error) func(error) bool {
	return func(err error) bool { return errors.Is(err, target) }
}

// sandholdFlowEnds is the table, walked top down.
var sandholdFlowEnds = []sandholdFlowEnd{
	{is: func(err error) bool { return err == nil }, state: sandholdFlowConnected},
	{is: sandholdErrIs(sandhold.ErrNoBrowserSignIn), state: sandholdFlowNoSignIn, msg: "This node has no browser sign-in (it is switched off there, or the node is older).", fix: "Ask the node's operator."},
	{is: sandholdErrIs(sandhold.ErrDenied), state: sandholdFlowDenied, msg: "The sign-in was refused on the approval page. Nothing was kept.", fix: "Press Connect to start again."},
	{is: sandholdErrIs(sandhold.ErrExpired), state: sandholdFlowExpired, msg: "The code was not approved in time. Nothing was kept.", fix: "Press Connect for a new code."},
	{is: sandholdErrIs(context.DeadlineExceeded), state: sandholdFlowExpired, msg: "The code was not approved in time. Nothing was kept.", fix: "Press Connect for a new code."},
	{is: sandholdErrIs(context.Canceled), state: sandholdFlowCancelled, msg: "Connecting was stopped. Nothing was kept.", fix: "Press Connect to start again."},
	{is: func(error) bool { return true }, state: sandholdFlowFailed, fix: "Press Connect to try again."},
}

// sandholdFlowEndOf walks sandholdFlowEnds for err.
func sandholdFlowEndOf(err error) (state, msg, fix string) {
	for _, row := range sandholdFlowEnds {
		if row.is(err) {
			msg = row.msg
			if msg == "" && err != nil {
				msg = sandhold.PlainLine(err.Error())
			}
			return row.state, msg, row.fix
		}
	}
	return sandholdFlowFailed, sandhold.PlainLine(err.Error()), ""
}

// sandholdFlowView is where a dashboard sign-in stands (never the key, never
// the device code: only the code the person compares on the page).
type sandholdFlowView struct {
	State string `json:"state"`
	Node  string `json:"node,omitempty"`
	// Defaulted: no node was named, so this is SandHold's public node.
	Defaulted bool   `json:"defaulted,omitempty"`
	UserCode  string `json:"user_code,omitempty"`
	Page      string `json:"page,omitempty"`
	// SameNode: the page is under the node asked for. OpenPage: the card
	// may open it by itself (same node, a plain web address).
	SameNode  bool   `json:"same_node,omitempty"`
	OpenPage  bool   `json:"open_page,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	// Offer is the node's free offer, in its words.
	Offer   []string `json:"offer,omitempty"`
	Message string   `json:"message,omitempty"`
	Fix     string   `json:"fix,omitempty"`
	Notes   []string `json:"notes,omitempty"`
}

// sandholdFlowRun is one sign-in the daemon runs.
type sandholdFlowRun struct {
	view   sandholdFlowView
	cancel context.CancelFunc
	done   chan struct{}
}

// sandholdFlows owns the daemon's one dashboard sign-in.
type sandholdFlows struct {
	mu  sync.Mutex
	cur *sandholdFlowRun
}

// sandholdFlow is the daemon's sign-in.
var sandholdFlow = &sandholdFlows{}

// errSandholdFlowRunning refuses a second sign-in.
var errSandholdFlowRunning = errors.New("a SandHold sign-in is already running")

// current is a copy of where the sign-in stands (idle when none ran).
func (f *sandholdFlows) current() sandholdFlowView {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cur == nil {
		return sandholdFlowView{State: sandholdFlowIdle}
	}
	v := f.cur.view
	v.Offer = append([]string(nil), v.Offer...)
	v.Notes = append([]string(nil), v.Notes...)
	return v
}

// running reports a sign-in in progress.
func (f *sandholdFlows) running() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cur != nil && sandholdFlowRunning(f.cur.view.State)
}

// start begins a sign-in to node and answers once the node gave the code (or
// the sign-in ended first, or sandholdStartWait passed).
func (f *sandholdFlows) start(deps sandholdDeps, node string, defaulted bool, offer []string) (sandholdFlowView, error) {
	f.mu.Lock()
	if f.cur != nil && sandholdFlowRunning(f.cur.view.State) {
		f.mu.Unlock()
		return f.current(), errSandholdFlowRunning
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandholdFlowMax)
	run := &sandholdFlowRun{
		view:   sandholdFlowView{State: sandholdFlowStarting, Node: node, Defaulted: defaulted, Offer: offer},
		cancel: cancel, done: make(chan struct{}),
	}
	f.cur = run
	f.mu.Unlock()
	if deps.now == nil {
		deps.now = time.Now
	}

	shownCh := make(chan struct{})
	var once sync.Once
	shown := func(s sandhold.Start, sameNode bool) {
		f.mu.Lock()
		page := s.Page()
		run.view.State = sandholdFlowWaiting
		run.view.UserCode, run.view.Page = sandhold.PlainLine(s.UserCode), page
		run.view.SameNode = sameNode
		run.view.OpenPage = sameNode && sandholdBrowserSafe.MatchString(page)
		run.view.ExpiresAt = deps.now().Add(time.Duration(sandholdCodeMinutes(s)) * time.Minute).UTC().Format(time.RFC3339)
		f.mu.Unlock()
		once.Do(func() { close(shownCh) })
	}
	note := func(n string) {
		f.mu.Lock()
		run.view.Notes = append(run.view.Notes, sandhold.PlainLine(n))
		f.mu.Unlock()
	}
	go func() {
		defer close(run.done)
		defer cancel()
		k, err := sandholdSignInKeep(ctx, deps, node, shown, note)
		state, msg, fix := sandholdFlowEndOf(err)
		if state == sandholdFlowConnected {
			msg = "Connected to " + node
			if who, in := k.conn.Who(); who != "" {
				msg += " as " + who
				if in != "" {
					msg += " in " + in
				}
			}
			msg += "."
		}
		f.mu.Lock()
		run.view.State, run.view.Message, run.view.Fix = state, msg, fix
		// The code is spent: never show it again.
		run.view.UserCode, run.view.OpenPage = "", false
		f.mu.Unlock()
	}()
	select {
	case <-shownCh:
	case <-run.done:
	case <-time.After(sandholdStartWait):
	}
	return f.current(), nil
}

// stop cancels a running sign-in and waits briefly for it to end.
func (f *sandholdFlows) stop() sandholdFlowView {
	f.mu.Lock()
	run := f.cur
	f.mu.Unlock()
	if run != nil {
		run.cancel()
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
		}
	}
	return f.current()
}

// sandholdDashDeps are the sign-in's seams for the dashboard (a variable so
// tests give a temporary keystore and no waiting): the CLI's, with no
// browser opened by the daemon (the card opens the page).
var sandholdDashDeps = func(configPath string) (sandholdDeps, error) {
	deps, err := sandholdDefaultDeps(configPath)
	deps.openBrowser = nil
	return deps, err
}

// sandholdDashOrgConnect is the org path of the card's "Connect through
// your org" button (nil in a build without the org enrolment).
var sandholdDashOrgConnect func(ctx context.Context, w io.Writer, deps sandholdDeps, cfgPath, raw string) error

// sandholdDashOrgReady says whether the org path can be offered on this
// machine (enrolled, the org's token service known) and the node it would
// connect to (nil in a build without the org enrolment).
var sandholdDashOrgReady func(cfgPath string) (ok bool, node string)

// sandholdConnectRoutes are the card's connect routes.
func sandholdConnectRoutes(configPath string, caller sandholdCaller) []dashapi.ExtraRoute {
	sec := dashapi.Section("terminals")
	routes := []dashapi.ExtraRoute{
		{Pattern: "POST /api/terminal/sandbox/sandhold/connect", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdConnectStartHandler(configPath, caller)},
		{Pattern: "GET /api/terminal/sandbox/sandhold/connect", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdConnectStateHandler},
		{Pattern: "POST /api/terminal/sandbox/sandhold/connect/cancel", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdConnectCancelHandler},
		{Pattern: "POST /api/terminal/sandbox/sandhold/disconnect", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdDisconnectHandler(configPath)},
		sandholdOpenRoute(caller),
	}
	if sandholdDashOrgConnect != nil {
		routes = append(routes, dashapi.ExtraRoute{Pattern: "POST /api/terminal/sandbox/sandhold/connect/org", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdConnectOrgHandler(configPath, caller)})
	}
	return routes
}

// sandholdRequestEnds is a request's two ends (what the caller resolver
// walks from).
func sandholdRequestEnds(r *http.Request) (client, server netip.AddrPort) {
	return hostedRequestEnds(r)
}

// sandholdAgentRefused refuses a connect an AI agent's process sent.
func sandholdAgentRefused(w http.ResponseWriter, r *http.Request, caller sandholdCaller) bool {
	if caller == nil {
		return false
	}
	client, server := sandholdRequestEnds(r)
	if who, _ := caller(r.Context(), client, server); who != dashapi.InitiatorAgent {
		return false
	}
	sandholdDashJSON(w, http.StatusForbidden, map[string]string{
		"error": "An AI agent asked to connect this machine to SandHold. Only a person connects it.",
		"fix":   "Press Connect on Terminals > Sandboxes yourself.",
		"code":  "agent_initiated",
	}, "")
	return true
}

// sandholdConnectBody is a connect's body: the node, or none for the node a
// sign-in would pick (SANDHOLD_URL, the saved node, SandHold's public node).
type sandholdConnectBody struct {
	Node string `json:"node"`
	// Account is the account the card showed (GET .../account): with no
	// node named, the connect is the one-step sign-up there (no browser).
	Account *sandholdUseAccountReq `json:"account,omitempty"`
}

// sandholdReadConnectBody reads the body ({} or {"node": ...}).
func sandholdReadConnectBody(w http.ResponseWriter, r *http.Request) (sandholdConnectBody, bool) {
	var b sandholdConnectBody
	dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil && !errors.Is(err, io.EOF) {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the request body is not {\"node\": \"<node address>\"}"}, "")
		return b, false
	}
	b.Node = strings.TrimSpace(b.Node)
	if len(b.Node) > 512 || strings.ContainsFunc(b.Node, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the node address is too long or holds a control character"}, "")
		return b, false
	}
	return b, true
}

func sandholdConnectStartHandler(configPath string, caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdAgentRefused(w, r, caller) {
			return
		}
		body, ok := sandholdReadConnectBody(w, r)
		if !ok {
			return
		}
		deps, err := sandholdDashDeps(configPath)
		if err != nil {
			sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": sandhold.PlainLine(err.Error())}, "")
			return
		}
		if sandholdFlow.running() {
			sandholdDashJSON(w, http.StatusConflict, map[string]any{"error": errSandholdFlowRunning.Error(), "fix": "finish it on the approval page, or stop it", "connect": sandholdFlow.current()}, "")
			return
		}
		node, defaulted, err := sandholdConnectNode(deps, body.Node)
		if err != nil {
			sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": sandhold.PlainLine(err.Error())}, "")
			return
		}
		var oneStepNote string
		if body.Node == "" && body.Account != nil && body.Account.Terms != "" && !sandholdConnected(deps) {
			if body.Account.Node != node {
				sandholdDashJSON(w, http.StatusConflict, map[string]string{"error": "The SandHold node changed since the card was shown.", "fix": "Look at the card again and press Connect once more.", "code": "stale"}, "")
				return
			}
			if sandholdConnectOneStepRoute(w, r, deps, node, defaulted, body.Account) {
				return
			}
			oneStepNote = "This node has no one-step sign-up yet, so its sign-in page is next: create your account there with a passkey, or sign in."
		}
		var offer []string
		if oneStepNote != "" {
			offer = append(offer, oneStepNote)
		}
		for _, l := range sandholdNodeOffer(r.Context(), node) {
			offer = append(offer, sandhold.PlainLine(l))
		}
		v, err := sandholdFlow.start(deps, node, defaulted, offer)
		if errors.Is(err, errSandholdFlowRunning) {
			sandholdDashJSON(w, http.StatusConflict, map[string]any{"error": err.Error(), "fix": "finish it on the approval page, or stop it", "connect": v}, "")
			return
		}
		status := http.StatusAccepted
		if !sandholdFlowRunning(v.State) && v.State != sandholdFlowConnected {
			status = http.StatusUnprocessableEntity
		}
		sandholdDashJSON(w, status, v, "")
	}
}

func sandholdConnectStateHandler(w http.ResponseWriter, r *http.Request) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	sandholdDashJSON(w, http.StatusOK, sandholdFlow.current(), "")
}

func sandholdConnectCancelHandler(w http.ResponseWriter, r *http.Request) {
	if !hostedConfirmed(w, r) {
		return
	}
	sandholdDashJSON(w, http.StatusOK, sandholdFlow.stop(), "")
}

func sandholdConnectOrgHandler(configPath string, caller sandholdCaller) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) || sandholdAgentRefused(w, r, caller) {
			return
		}
		body, ok := sandholdReadConnectBody(w, r)
		if !ok {
			return
		}
		if sandholdFlow.running() {
			sandholdDashJSON(w, http.StatusConflict, map[string]any{"error": errSandholdFlowRunning.Error(), "fix": "finish it on the approval page, or stop it", "connect": sandholdFlow.current()}, "")
			return
		}
		deps, err := sandholdDashDeps(configPath)
		if err != nil {
			sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": sandhold.PlainLine(err.Error())}, "")
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), sandholdOrgTimeout)
		defer cancel()
		var out bytes.Buffer
		if err := sandholdDashOrgConnect(ctx, &out, deps, configPath, body.Node); err != nil {
			sandholdDashJSON(w, http.StatusUnprocessableEntity, map[string]string{
				"error": strings.TrimPrefix(sandhold.PlainLine(err.Error()), "sandbox connect --org: "),
				"fix":   "your role needs use:sandbox for that node; ask your org admin",
			}, "")
			return
		}
		sandholdDashJSON(w, http.StatusOK, map[string]any{"connected": true, "message": sandholdLines(out.String())}, "")
	}
}

func sandholdDisconnectHandler(configPath string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !hostedConfirmed(w, r) {
			return
		}
		deps, err := sandholdDashDeps(configPath)
		if err != nil {
			sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": sandhold.PlainLine(err.Error())}, "")
			return
		}
		sandholdFlow.stop()
		ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
		defer cancel()
		var out bytes.Buffer
		if err := runSandholdDisconnect(ctx, &out, deps); err != nil {
			sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": strings.TrimPrefix(sandhold.PlainLine(err.Error()), "sandbox disconnect: ")}, "")
			return
		}
		sandholdDashJSON(w, http.StatusOK, map[string]any{"connected": false, "message": sandholdLines(out.String())}, "")
	}
}

// sandholdLines is a command's output as its non-empty lines, trimmed.
func sandholdLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}

// sandholdConnectOneStepRoute is the card's Connect by the one-step sign-up
// (sandbox_sandhold_register.go): it answers and reports true, or reports
// false when the node has no one-step sign-up (the browser sign-in follows).
func sandholdConnectOneStepRoute(w http.ResponseWriter, r *http.Request, deps sandholdDeps, node string, defaulted bool, acct *sandholdUseAccountReq) bool {
	var notes []string
	k, reg, err := sandholdRegisterKeep(r.Context(), deps, node, &sandhold.Accept{Terms: acct.Terms, DPA: acct.DPA}, func(n string) { notes = append(notes, sandhold.PlainLine(n)) })
	if errors.Is(err, sandhold.ErrNoDeviceRegister) {
		return false
	}
	if err != nil {
		msg, fix, code, status := sandholdRegisterRefusal(err)
		body := map[string]any{"error": msg, "fix": fix, "code": code}
		if code == sandhold.RegisterTermsChanged {
			body["account"] = sandholdAccount(r.Context(), deps, true)
		}
		sandholdDashJSON(w, status, body, "")
		return true
	}
	sandholdDashJSON(w, http.StatusOK, sandholdFlowView{State: sandholdFlowConnected, Node: node, Defaulted: defaulted, Message: sandholdConnectedLine(k, reg.Created), Notes: notes}, "")
	return true
}
