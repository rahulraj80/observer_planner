package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// daemon_handoff.go is the CLI's one seam for "hand this work to the running
// daemon" (decisions log L-125). Every CLI verb that asks the daemon to act
// on this machine over its owner-local dashboard routes (org push-now, the
// live sandboxed-run question and its end, the live sandbox apply, the
// update apply, the config reload poke) resolves its target here first. A
// CLI only hands work to a daemon that serves the same database: the daemon
// names its database (dashapi.DBIdentity) when asked, and the decision is
// the table in dashapi.DaemonHandoff. Anything else runs in this process, or
// reports no daemon, as it would with none running.

// daemonHandoffProbeTimeout bounds the one probe request.
const daemonHandoffProbeTimeout = 2 * time.Second

// daemonTarget is where a CLI may send work, and the identity it sends with
// every request so a newer daemon still refuses it if the address changed
// hands in between.
type daemonTarget struct {
	// Base is "http://host:port" of the daemon's dashboard.
	Base string
	// DBIdentity is this CLI's database identity, sent in
	// dashapi.DBIdentityRequestHeader on every request.
	DBIdentity string
	// Use: the daemon serves this database (or is the one recorded beside
	// it); hand it the work.
	Use bool
	// Listening: something answered at Base (false: nothing listens).
	Listening bool
	// Match is what the probe learned (dashapi.DBNoDaemon when nothing
	// listens or the config could not be loaded).
	Match dashapi.DBMatch
	// Reason is the handoff table's reason, for a note.
	Reason string
}

// setDBIdentity names the CLI's database on req.
func (t daemonTarget) setDBIdentity(req *http.Request) {
	if t.DBIdentity != "" {
		req.Header.Set(dashapi.DBIdentityRequestHeader, t.DBIdentity)
	}
}

// resolveDaemonHandoff resolves the daemon for the config at configPath
// ("" = the default lookup). A package seam so tests never dial.
var resolveDaemonHandoff = func(ctx context.Context, configPath string) daemonTarget {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
	if err != nil {
		// No database to name: never hand work to whatever answers the
		// default address.
		return daemonTarget{Base: "http://" + daemonDashboardAddr(configPath), Reason: "the config could not be loaded"}
	}
	return daemonHandoffFor(ctx, cfg.Observer.DBPath, daemonDashboardAddrFor(cfg))
}

// daemonHandoffFor resolves the daemon at addr for the database at dbPath:
// one probe naming this database, then the handoff table.
func daemonHandoffFor(ctx context.Context, dbPath, addr string) daemonTarget {
	t := daemonTarget{Base: "http://" + addr, DBIdentity: dashapi.DBIdentity(dbPath)}
	match := probeDaemonDB(ctx, t.Base, t.DBIdentity)
	t.Match = match
	t.Listening = match != dashapi.DBNoDaemon
	t.Use, t.Reason = dashapi.DaemonHandoff(match, daemonRecordEvidence(dbPath))
	return t
}

// daemonRecordEvidence reports whether this database carries local evidence
// of its own running daemon: the dashboard listen record beside it and a
// live start lock for it. A package seam so tests need no live daemon.
var daemonRecordEvidence = func(dbPath string) bool {
	if strings.TrimSpace(dbPath) == "" {
		return false
	}
	if _, ok := readDashboardListenRecord(dbPath); !ok {
		return false
	}
	_, live := liveDaemonFor(dbPath)
	return live
}

// probeDaemonDB asks the dashboard at base which database it serves: a HEAD
// of the SPA shell (cheap on every build) naming this database. A refused
// connection is no daemon; any answer without an identity, or no answer in
// time, is unknown.
var probeDaemonDB = func(ctx context.Context, base, want string) dashapi.DBMatch {
	ctx, cancel := context.WithTimeout(ctx, daemonHandoffProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, base+"/", nil)
	if err != nil {
		return dashapi.DBUnknown
	}
	if want != "" {
		req.Header.Set(dashapi.DBIdentityRequestHeader, want)
	}
	resp, err := (&http.Client{Timeout: daemonHandoffProbeTimeout}).Do(req) //nolint:gosec // G704: this node's own dashboard address from its config or listen record
	if err != nil {
		if isConnRefused(err) {
			return dashapi.DBNoDaemon
		}
		return dashapi.DBUnknown
	}
	_ = resp.Body.Close()
	return dashapi.ClassifyDBIdentity(want, resp.Header.Get(dashapi.DBIdentityHeader))
}

// isDBIdentityRefusal reports whether resp is a daemon's refusal of a
// request that named another database (the address changed hands after the
// probe): the caller treats it as no daemon for this database.
func isDBIdentityRefusal(resp *http.Response, want string) bool {
	if resp == nil || resp.StatusCode != http.StatusConflict {
		return false
	}
	return dashapi.ClassifyDBIdentity(want, resp.Header.Get(dashapi.DBIdentityHeader)) == dashapi.DBOther
}

// The CLI half of web/CLI parity for the local dashboard
// (T10, 2026-12-06): every page and action the dashboard serves to the web UI
// has a CLI verb with the same permission, JSON output and scripting-safe
// exit codes. A verb here never reimplements a page: it calls the very route
// the page calls, on the daemon that serves THIS database (resolveDaemonHandoff,
// the one hand-off seam), so the data source, the guards (component gate,
// org-hidden sections, the box-caller refusal, the launch hold) and the
// permission are the route's own by construction. the dashboardWebParity table maps every
// registered route to its verb; daemon_handoff_test.go fails when one has none.
//
// Exit codes (every verb here, `observer api` and the `observer cloud`
// console verbs; the scheme shctl uses, plus 6):
//
//	0  the daemon answered 2xx; its JSON body is on stdout
//	1  error: a local failure, or an answer outside the classes below (a 400
//	   or 422 bad request: the body on stdout, the status on stderr)
//	2  usage: a missing argument, a bad flag value, a mutation without --yes
//	3  not found: HTTP 404 (or 410)
//	4  refused: HTTP 401, 403, 409, 423 or 429 (signed out, forbidden, a
//	   policy refusal such as a component gate, the box-caller refusal or a
//	   conflict), or the daemon now serves another database
//	5  upstream failure: HTTP 5xx, or the daemon/server did not answer
//	   (connection refused, timeout, no daemon serves this database)
//	6  held: the daemon attributed the request to an agent and holds the launch
//	   for a human's confirm (HTTP 202, code confirm_required); nothing ran yet.
//	   The same code `observer launch` uses for a held launch.

// Exit codes of the daemon-backed verbs.
const (
	dashExitOK       = 0
	dashExitFailed   = 1
	dashExitUsage    = 2
	dashExitNotFound = 3
	dashExitRefused  = 4
	dashExitUpstream = 5
	// dashExitHeld is launchExitPending's value (launch_cli.go, which a build
	// without terminals leaves out): a launch route answered 202
	// confirm_required, so no agent has started.
	dashExitHeld = 6
)

// dashExitCodesHelp is the exit-code paragraph of every verb's help.
const dashExitCodesHelp = "Exit codes: 0 ok, 1 error, 2 usage, 3 not found (HTTP 404), 4 refused\n" +
	"(HTTP 401/403/409, a policy refusal), 5 upstream failure (5xx, the daemon or\n" +
	"server did not answer), 6 held for a human's confirm (a launch an agent asked\n" +
	"for; nothing started). The HTTP status is on stderr, the answer on stdout."

// dashExitForStatus maps a non-2xx HTTP status onto the exit code.
func dashExitForStatus(status int) int {
	switch {
	case status == http.StatusNotFound || status == http.StatusGone:
		return dashExitNotFound
	case status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusConflict ||
		status == http.StatusLocked || status == http.StatusTooManyRequests:
		return dashExitRefused
	case status >= 500:
		return dashExitUpstream
	case status >= 200 && status < 300:
		return dashExitOK
	}
	return dashExitFailed
}

// dashCallError is a failed call that carries its exit code (dashCall's
// errors: no daemon or no answer is upstream, a database mismatch refused).
type dashCallError struct {
	code int
	err  error
}

func (e *dashCallError) Error() string { return e.err.Error() }
func (e *dashCallError) Unwrap() error { return e.err }

// dashErrExit is the exit code of a call that got no HTTP answer: the code a
// dashCallError carries, 5 for a transport failure (refused, reset, timeout,
// unreachable), else 1.
func dashErrExit(err error) int {
	var ce *dashCallError
	if errors.As(err, &ce) {
		return ce.code
	}
	var ue *url.Error
	var ne net.Error
	if errors.As(err, &ue) || errors.As(err, &ne) || errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.ErrUnexpectedEOF) {
		return dashExitUpstream
	}
	return dashExitFailed
}

// dashCallFailed prints a call that got no answer and returns its exit code.
func dashCallFailed(cmd *cobra.Command, err error) error {
	fmt.Fprintf(cmd.ErrOrStderr(), "observer: %v\n", err)
	return exitErr(dashErrExit(err))
}

// dashCallTimeout bounds one daemon request (a scan or a sync started from a
// verb answers with a job id, never by running to completion inline).
const dashCallTimeout = 2 * time.Minute

// dashUsageError prints msg and returns the usage exit code.
func dashUsageError(cmd *cobra.Command, format string, a ...any) error {
	fmt.Fprintf(cmd.ErrOrStderr(), "observer: "+format+"\n", a...)
	return exitErr(dashExitUsage)
}

// dashResponse is one daemon answer.
type dashResponse struct {
	Status int
	Body   []byte
	Type   string
}

// dashCall sends one request to the dashboard route path (with its query) on
// the daemon that serves this CLI's database. A non-GET request carries the
// double-submit confirm pair (header + cookie, the pair the dashboard's own
// page sends after a load) and application/json: those prove the request is
// not a cross-site browser form, which a loopback CLI run by the owner is
// not; every other check (Local/View capability, component, org-hidden
// section, box caller, launch hold) is the route's own and still applies.
var dashCall = func(ctx context.Context, configPath, method, path string, body []byte) (dashResponse, error) {
	t := resolveDaemonHandoff(ctx, configPath)
	if !t.Use {
		reason := t.Reason
		if reason == "" {
			reason = "nothing listens at " + strings.TrimPrefix(t.Base, "http://")
		}
		return dashResponse{}, &dashCallError{dashExitUpstream, fmt.Errorf("no running Observer daemon serves this database (%s); start it with `observer start`", reason)}
	}
	ctx, cancel := context.WithTimeout(ctx, dashCallTimeout)
	defer cancel()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, t.Base+path, rd)
	if err != nil {
		return dashResponse{}, err
	}
	t.setDBIdentity(req)
	req.Header.Set("Accept", "application/json")
	if method != http.MethodGet && method != http.MethodHead {
		req.Header.Set("Content-Type", "application/json")
		token := dashConfirmToken()
		req.Header.Set(pushNowConfirmHeader, token)
		//nolint:gosec // G124: the request half of the double-submit pair, not a cookie this process sets
		req.AddCookie(&http.Cookie{Name: pushNowConfirmCookie, Value: token})
	}
	resp, err := (&http.Client{}).Do(req) //nolint:gosec // G704: this node's own dashboard, resolved by resolveDaemonHandoff
	if err != nil {
		if isConnRefused(err) {
			return dashResponse{}, &dashCallError{dashExitUpstream, errors.New("the Observer daemon stopped answering; start it with `observer start`")}
		}
		return dashResponse{}, &dashCallError{dashExitUpstream, fmt.Errorf("the daemon at %s did not answer: %w", t.Base, err)}
	}
	defer func() { _ = resp.Body.Close() }()
	if isDBIdentityRefusal(resp, t.DBIdentity) {
		return dashResponse{}, &dashCallError{dashExitRefused, errors.New("the daemon at that address now serves another database; nothing was sent")}
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return dashResponse{}, &dashCallError{dashExitUpstream, fmt.Errorf("read the daemon's answer: %w", err)}
	}
	return dashResponse{Status: resp.StatusCode, Body: b, Type: resp.Header.Get("Content-Type")}, nil
}

// dashConfirmToken is a fresh 32-byte hex double-submit token.
func dashConfirmToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(b)
}

// dashPrint writes the daemon's answer: JSON indented on stdout, other bodies
// verbatim (to --output when given, for a download such as the xlsx export),
// and maps the status onto the exit code.
func dashPrint(cmd *cobra.Command, resp dashResponse, outPath string) error {
	out := cmd.OutOrStdout()
	// A launch held for a human is not a download and not a success: its JSON
	// answer (the hold's id) goes to stdout even under --output, the confirm
	// command to stderr, and the exit code is the held one, so a script or an
	// agent never reads "2xx" as "the agent started".
	held := dashHeldForConfirm(resp)
	if outPath != "" && resp.Status >= 200 && resp.Status < 300 && !held {
		if err := os.WriteFile(outPath, resp.Body, 0o600); err != nil {
			fmt.Fprintf(cmd.ErrOrStderr(), "observer: write %s: %v\n", outPath, err)
			return exitErr(dashExitFailed)
		}
		fmt.Fprintf(cmd.ErrOrStderr(), "wrote %d bytes to %s\n", len(resp.Body), outPath)
	} else {
		var v any
		if len(bytes.TrimSpace(resp.Body)) > 0 && json.Unmarshal(resp.Body, &v) == nil {
			enc := json.NewEncoder(out)
			enc.SetIndent("", "  ")
			_ = enc.Encode(v)
		} else if len(resp.Body) > 0 {
			// A non-JSON answer (an http.Error line, a CSV): stdout keeps it
			// byte for byte so a script can still read it.
			_, _ = out.Write(resp.Body)
			if !bytes.HasSuffix(resp.Body, []byte("\n")) {
				fmt.Fprintln(out)
			}
		}
	}
	if held {
		fmt.Fprintf(cmd.ErrOrStderr(), "observer: the daemon holds this for a human's confirm and nothing has started: run `observer terminals confirm <id>` (the id is in the answer above) in your own terminal, or confirm it on the dashboard's Terminals page\n")
		return exitErr(dashExitHeld)
	}
	if resp.Status < 200 || resp.Status >= 300 {
		fmt.Fprintf(cmd.ErrOrStderr(), "observer: the daemon answered HTTP %d\n", resp.Status)
		return exitErr(dashExitForStatus(resp.Status))
	}
	return nil
}

// dashHeldForConfirm reports whether the answer is a launch route's hold for a
// human (holdForHuman in the dashboard: HTTP 202 and code confirm_required),
// the one 2xx that means nothing ran.
func dashHeldForConfirm(resp dashResponse) bool {
	if resp.Status != http.StatusAccepted {
		return false
	}
	var b struct {
		Code string `json:"code"`
	}
	return json.Unmarshal(resp.Body, &b) == nil && b.Code == dashapi.PendingCodeConfirmRequired
}

// dashField is one flag of a daemon verb: a query parameter on a GET, a JSON
// body field otherwise.
type dashField struct {
	Flag  string
	JSON  string
	Kind  string // "string" (default), "int", "bool", "strings"
	Usage string
}

// dashVerb declares one CLI verb backed by one dashboard route.
type dashVerb struct {
	// Path is the cobra path under the root, e.g. "remote sessions revoke".
	// Intermediate groups are created when missing.
	Path  string
	Short string
	// Method and Route: the dashboard route the page calls. "{name}" segments
	// are filled from positional Args of the same name, path-escaped.
	Method string
	Route  string
	// Args names the positional arguments. A name with a matching "{name}"
	// in Route fills the path; any other is a JSON body (or query) field. A
	// trailing "name..." takes the rest of the arguments as a list.
	Args []string
	// Fields are the verb's flags.
	Fields []dashField
	// Destructive verbs refuse without --yes (exit 2), as the page asks
	// before acting.
	Destructive bool
	// Download: the answer is a file (--output writes it).
	Download bool
	// NeedsBody: a save that replaces a whole section or document refuses
	// (exit 2) when neither --data nor a field flag gave it a body, so an
	// empty {} never resets the section (T10b).
	NeedsBody bool
}

// dashVerbs is every daemon-backed verb (the named verbs the dashboardWebParity table points
// web routes at). Each row names exactly the route its page calls.
var dashVerbs = []dashVerb{
	// Activity (Sessions > activity feed).
	{
		Path: "actions list", Short: "List recent tool actions (the activity feed)", Method: http.MethodGet, Route: "/api/actions",
		Fields: []dashField{{Flag: "session", JSON: "session"}, {Flag: "project", JSON: "project"}, {Flag: "tool", JSON: "tool"}, {Flag: "limit", JSON: "limit", Kind: "int"}},
	},
	{Path: "actions show", Short: "Show one action in full", Method: http.MethodGet, Route: "/api/action/{id}", Args: []string{"id"}},
	{
		Path: "actions day-counts", Short: "Actions per day (the activity calendar)", Method: http.MethodGet, Route: "/api/actions/day-counts",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int"}},
	},
	// Analysis page.
	{Path: "analysis headline", Short: "Spend headline (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/headline", Fields: dashWindowFields},
	{Path: "analysis trend", Short: "Spend trend (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/trend", Fields: dashWindowFields},
	{Path: "analysis movers", Short: "Biggest spend movers (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/movers", Fields: dashWindowFields},
	{Path: "analysis top-sessions", Short: "Most expensive sessions (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/top-sessions", Fields: dashWindowFields},
	{Path: "analysis cost-by-hour", Short: "Spend by hour of day (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/cost-by-hour", Fields: dashWindowFields},
	{Path: "analysis cost-by-dow-hour", Short: "Spend by weekday and hour (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/cost-by-dow-hour", Fields: dashWindowFields},
	{Path: "analysis cache-savings-trend", Short: "Cache savings trend (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/cache-savings-trend", Fields: dashWindowFields},
	{Path: "analysis routing-suggestions", Short: "Routing suggestions (Analysis page)", Method: http.MethodGet, Route: "/api/analysis/routing-suggestions", Fields: dashWindowFields},
	// Announcements banner.
	{Path: "announcements", Short: "Show the dashboard's announcements", Method: http.MethodGet, Route: "/api/announcements"},
	// Arena.
	{Path: "arena models", Short: "Models available to the arena", Method: http.MethodGet, Route: "/api/arena/models"},
	{Path: "arena runs", Short: "List arena runs", Method: http.MethodGet, Route: "/api/arena/runs"},
	{Path: "arena show", Short: "Show one arena run", Method: http.MethodGet, Route: "/api/arena/runs/{id}", Args: []string{"id"}},
	// Budget (Cost page budget card).
	{Path: "budget show", Short: "Show the spend budget and its use (Cost page)", Method: http.MethodGet, Route: "/api/budget"},
	{Path: "budget status", Short: "Budget status snapshot (the header warning)", Method: http.MethodGet, Route: "/api/budget/status"},
	// Cache page.
	{Path: "cache overview", Short: "Prompt-cache overview (Cache page)", Method: http.MethodGet, Route: "/api/cache/overview", Fields: dashWindowFields},
	{Path: "cache events", Short: "Prompt-cache events (Cache page)", Method: http.MethodGet, Route: "/api/cache/events", Fields: dashWindowFields},
	{Path: "cache entry-states", Short: "Prompt-cache entry states (Cache page)", Method: http.MethodGet, Route: "/api/cache/entry-states"},
	{Path: "cache timeseries", Short: "Prompt-cache time series (Cache page)", Method: http.MethodGet, Route: "/api/cache/timeseries", Fields: dashWindowFields},
	// Compression page.
	{Path: "compression by-model", Short: "Compression savings by model", Method: http.MethodGet, Route: "/api/compression/by-model", Fields: dashWindowFields},
	{Path: "compression events", Short: "Compression events", Method: http.MethodGet, Route: "/api/compression/events", Fields: dashWindowFields},
	{Path: "compression retrieval", Short: "Compressed-content retrievals", Method: http.MethodGet, Route: "/api/compression/retrieval", Fields: dashWindowFields},
	{Path: "compression rolling-cost", Short: "Rolling cost with and without compression", Method: http.MethodGet, Route: "/api/compression/rolling-cost", Fields: dashWindowFields},
	{Path: "compression timeseries", Short: "Compression time series", Method: http.MethodGet, Route: "/api/compression/timeseries", Fields: dashWindowFields},
	// Settings.
	{Path: "config reload", Short: "Ask the daemon to re-read config.toml (Settings > Reload)", Method: http.MethodPost, Route: "/api/config/reload"},
	{Path: "config schema", Short: "Print the settings schema the Settings page renders", Method: http.MethodGet, Route: "/api/config/schema"},
	// Guard (Security > Guard).
	{Path: "guard budget", Short: "Guard budget state (Security > Guard)", Method: http.MethodGet, Route: "/api/guard/budget"},
	{Path: "guard conformance", Short: "Guard conformance report (Security > Guard)", Method: http.MethodGet, Route: "/api/guard/conformance"},
	{Path: "guard hook-coverage", Short: "Which tools' hooks the guard covers (Security > Coverage)", Method: http.MethodGet, Route: "/api/guard/hook-coverage"},
	// Messages.
	{Path: "messages list", Short: "List messages (Messages page)", Method: http.MethodGet, Route: "/api/messages"},
	{Path: "messages show", Short: "Show one message", Method: http.MethodGet, Route: "/api/messages/{id}", Args: []string{"id"}},
	// Models.
	{Path: "models", Short: "List the models Observer knows, with prices", Method: http.MethodGet, Route: "/api/models"},
	// Notifications (the bell).
	{Path: "notifications list", Short: "List notifications (the bell)", Method: http.MethodGet, Route: "/api/notifications"},
	{
		Path: "notifications set", Short: "Mark notifications (action: read, dismiss, ...) by id", Method: http.MethodPost, Route: "/api/notifications/state",
		Args: []string{"ids..."}, Fields: []dashField{{Flag: "action", JSON: "action", Usage: "what to do with the notifications (as the bell: read, dismiss)"}},
	},
	// Remote access (Settings > Remote).
	{Path: "remote audit", Short: "Remote-access audit log (Remote > Audit)", Method: http.MethodGet, Route: "/api/remote/audit"},
	{Path: "remote selfcheck", Short: "Run the remote-access self check", Method: http.MethodGet, Route: "/api/remote/selfcheck"},
	{Path: "remote sessions list", Short: "List paired remote devices and sessions", Method: http.MethodGet, Route: "/api/remote/sessions"},
	{Path: "remote sessions revoke", Short: "Revoke one remote session by its fingerprint", Method: http.MethodDelete, Route: "/api/remote/sessions/{fingerprint}", Args: []string{"fingerprint"}, Destructive: true},
	{Path: "remote sessions revoke-all", Short: "Revoke every remote session", Method: http.MethodPost, Route: "/api/remote/sessions/revoke-all", Destructive: true},
	// Sandbox refusals (Terminals > refusals).
	{Path: "sandbox refusals", Short: "List what the sandbox refused (Terminals > refusals)", Method: http.MethodGet, Route: "/api/sandbox/refusals"},
	// SDK apps (Your apps > SDK apps).
	{Path: "sdk apps list", Short: "List apps that asked to use the SDK on this machine", Method: http.MethodGet, Route: "GET /api/sdk/apps"},
	{Path: "sdk apps approve", Short: "Approve an SDK app", Method: http.MethodPost, Route: "/api/sdk/apps/{id}/approve", Args: []string{"id"}},
	{Path: "sdk apps deny", Short: "Deny an SDK app", Method: http.MethodPost, Route: "/api/sdk/apps/{id}/deny", Args: []string{"id"}},
	{Path: "sdk apps revoke", Short: "Revoke an approved SDK app", Method: http.MethodPost, Route: "/api/sdk/apps/{id}/revoke", Args: []string{"id"}, Destructive: true},
	{Path: "sdk apps allow", Short: "Allow an SDK app a capability", Method: http.MethodPost, Route: "/api/sdk/apps/{id}/allow", Args: []string{"id"}},
	{Path: "sdk apps consent", Short: "Record consent for an SDK app", Method: http.MethodPost, Route: "/api/sdk/apps/{id}/consent", Args: []string{"id"}},
	{Path: "sdk apps rm", Short: "Forget an SDK app", Method: http.MethodDelete, Route: "/api/sdk/apps/{id}", Args: []string{"id"}, Destructive: true},
	// Suggestions page.
	{Path: "suggestions list", Short: "List suggestions (Suggestions page)", Method: http.MethodGet, Route: "/api/suggestions"},
	{
		Path: "suggestions set", Short: "Set a suggestion's state (done, dismissed, snoozed)", Method: http.MethodPost, Route: "/api/suggestions/state",
		Args: []string{"dedup_key"}, Fields: []dashField{{Flag: "status", JSON: "status", Usage: "new state, as the page sets it"}, {Flag: "snooze-days", JSON: "snooze_days", Kind: "int"}},
	},
	// Briefing, evidence, reports and license usage (this fork's Briefing family).
	{Path: "briefing show", Short: "Show the cost briefing (Briefing page)", Method: http.MethodGet, Route: "/api/briefing", Fields: dashWindowFields},
	{Path: "briefing opportunities", Short: "Savings opportunities (Briefing page)", Method: http.MethodGet, Route: "/api/briefing/opportunities", Fields: dashWindowFields},
	{Path: "briefing justify", Short: "The evidence behind a briefing line", Method: http.MethodGet, Route: "/api/briefing/justify"},
	{Path: "briefing actions", Short: "Actions the briefing proposes", Method: http.MethodGet, Route: "/api/briefing/actions"},
	{Path: "briefing suspensions", Short: "Suspended briefing actions", Method: http.MethodGet, Route: "/api/briefing/suspensions"},
	{Path: "briefing ledger", Short: "Applied briefing actions (the action ledger)", Method: http.MethodGet, Route: "/api/briefing/cta/ledger"},
	{Path: "evidence summary", Short: "Evidence summary (Analysis > Evidence)", Method: http.MethodGet, Route: "/api/evidence/summary", Fields: dashWindowFields},
	{Path: "evidence matrix", Short: "Evidence matrix (Analysis > Evidence)", Method: http.MethodGet, Route: "/api/evidence/matrix", Fields: dashWindowFields},
	{Path: "evidence timeseries", Short: "Evidence time series (Analysis > Evidence)", Method: http.MethodGet, Route: "/api/evidence/timeseries", Fields: dashWindowFields},
	{Path: "report latency", Short: "Latency report (Analysis > Reports)", Method: http.MethodGet, Route: "/api/reports/latency", Fields: dashWindowFields},
	{Path: "report errors", Short: "Errors report (Analysis > Reports)", Method: http.MethodGet, Route: "/api/reports/errors", Fields: dashWindowFields},
	{Path: "report cache", Short: "Cache report (Analysis > Reports)", Method: http.MethodGet, Route: "/api/reports/cache", Fields: dashWindowFields},
	{Path: "license usage", Short: "Seat and license use (Cost page)", Method: http.MethodGet, Route: "/api/license/usage"},
	// Downloads.
	{Path: "guard evidence", Short: "Download the guard evidence bundle (Security > Coverage)", Method: http.MethodGet, Route: "/api/guard/evidence/download", Download: true},
	{Path: "export-xlsx", Short: "Download the spreadsheet export the dashboard offers", Method: http.MethodGet, Route: "/api/export.xlsx", Download: true, Fields: dashWindowFields},
	// T10b (2026-12-06): every remaining dashboard page and action, ported row
	// for row from the private fork's dashverbs_<family>.go files.
	{Path: "security assess cancel", Short: "Cancel a held assessment request", Method: http.MethodPost, Route: "/api/security/assessments/cancel", Args: []string{"run"}, Destructive: true},
	{Path: "security assess delete-data", Short: "Delete an assessment run's data", Method: http.MethodPost, Route: "/api/security/assessments/delete-data", Args: []string{"run"}, Destructive: true},
	{
		Path: "security assess export", Short: "Download an assessment run's report", Method: http.MethodGet, Route: "/api/security/assessments/export",
		Args: []string{"run"}, Fields: []dashField{{Flag: "format", JSON: "format", Usage: "json or md, as the page's export menu (the route refuses anything else, and an empty format)"}}, Download: true,
	},
	{
		Path: "security assess fix-plan", Short: "Show the fix prompt for one assessment item", Method: http.MethodGet, Route: "/api/security/assessments/fix",
		Args: []string{"run"}, Fields: []dashField{{Flag: "item", JSON: "item", Usage: "the assessment item to fix"}},
	},
	{
		Path: "security assess fix", Short: "Launch a fix agent for one assessment item", Method: http.MethodPost, Route: "/api/security/assessments/fix",
		Args: []string{"run"},
		Fields: []dashField{
			{Flag: "item", JSON: "item", Usage: "the assessment item to fix"},
			{Flag: "prompt-sha256", JSON: "prompt_sha256", Usage: "digest of the prompt you read (from fix-plan)"},
			{Flag: "tool", JSON: "tool", Usage: "agent to launch"},
			{Flag: "model", JSON: "model", Usage: "model to launch with"},
			{Flag: "sandbox", JSON: "sandbox", Kind: "bool", Usage: "launch in the sandbox (without it the agent edits the project's live folder with your access)"},
		},
		Destructive: true,
	},
	{Path: "security assess import", Short: "Import an assessment run's results into findings", Method: http.MethodPost, Route: "/api/security/assessments/import", Args: []string{"run"}},
	{
		Path: "security assess model", Short: "Show an assessment run's threat model", Method: http.MethodGet, Route: "/api/security/assessments/model",
		Args: []string{"run"}, Fields: []dashField{{Flag: "since", JSON: "since", Usage: "only what changed since this cursor"}},
	},
	{
		Path: "security assess request", Short: "Ask the organization to approve an assessment", Method: http.MethodPost, Route: "/api/security/assessments/request",
		Args: []string{"assessment"},
		Fields: []dashField{
			{Flag: "project", JSON: "project_root_hash", Usage: "project root hash"},
			{Flag: "run-id", JSON: "run_id", Usage: "the run id the plan minted (16 hex digits)"},
			{Flag: "target", JSON: "target", Usage: "what the run may test (a kind that needs a target)"},
			{Flag: "relaxations", JSON: "relaxations", Kind: "strings", Usage: "relaxations to request"},
			{Flag: "start", JSON: "start", Usage: "start command (none declares none)"},
			{Flag: "prepare", JSON: "prepare", Kind: "bool", Usage: "run the plan's preparation steps"},
			{Flag: "objective", JSON: "objective", Usage: "red team objective"},
			{Flag: "of-run", JSON: "of_run", Usage: "the run a retest repeats"},
			{Flag: "finding-ids", JSON: "finding_ids", Kind: "strings", Usage: "the findings a retest repeats, comma separated"},
		},
	},
	{Path: "security assess stop", Short: "Stop a running assessment", Method: http.MethodPost, Route: "/api/security/assessments/stop", Args: []string{"run"}, Destructive: true},
	{
		Path: "security assess validate", Short: "Validate an assessment run's output", Method: http.MethodPost, Route: "/api/security/assessments/validate",
		Args: []string{"run"}, Fields: []dashField{{Flag: "anyway", JSON: "anyway", Kind: "bool", Usage: "validate a run whose terminal has not ended"}},
	},
	{Path: "security coverage", Short: "Show scanner coverage across active projects (Coverage tab)", Method: http.MethodGet, Route: "/api/security/coverage"},
	{Path: "security finding-facets", Short: "Count findings by facet (the findings filter sidebar)", Method: http.MethodGet, Route: "/api/security/findings/facets", Fields: dashSecFindingFilter},
	{
		Path: "security finding-groups", Short: "Group findings (the findings table's group-by)", Method: http.MethodGet, Route: "/api/security/findings/groups",
		Fields: append([]dashField{
			{Flag: "by", JSON: "by", Usage: "group by: rule, package, path, ..."},
			{Flag: "limit", JSON: "limit", Kind: "int"},
			{Flag: "page", JSON: "page", Kind: "int"},
			{Flag: "sort", JSON: "sort"},
			{Flag: "dir", JSON: "dir", Usage: "asc or desc"},
		}, dashSecFindingFilter...),
	},
	{Path: "security editor", Short: "Show the editor integration card for a project root", Method: http.MethodGet, Route: "/api/security/editor", Args: []string{"root"}},
	{Path: "security org-notice", Short: "Show what this node shares with its organization", Method: http.MethodGet, Route: "/api/security/org-notice"},
	{
		Path: "security dast run", Short: "Run a DAST scan against a URL", Method: http.MethodPost, Route: "/api/security/dast/run",
		Args: []string{"project", "url"}, Fields: []dashField{{Flag: "insecure-tls", JSON: "insecure_tls", Kind: "bool"}}, Destructive: true,
	},
	{Path: "security scan reach run", Short: "Run Go source reachability now (pass -q project=<hash>)", Method: http.MethodPost, Route: "/api/security/reach/go-source/run"},
	{Path: "security scan history", Short: "Scan a project's git history for secrets", Method: http.MethodPost, Route: "/api/security/scan-history", Args: []string{"project"}},
	{
		Path: "security fix plan", Short: "Show the fix prompt for the selected findings", Method: http.MethodGet, Route: "/api/security/fix/plan",
		Fields: append([]dashField{{Flag: "finding", JSON: "finding", Usage: "one finding id"}}, dashSecFindingFilter...),
	},
	{
		Path: "security fix launch", Short: "Launch a fix agent on the selected findings", Method: http.MethodPost, Route: "/api/security/fix/launch",
		Fields: []dashField{
			{Flag: "finding", JSON: "finding", Usage: "one finding id"},
			{Flag: "filter", JSON: "query", Usage: "the findings filter as a query string"},
			{Flag: "project", JSON: "project_root_hash", Usage: "project root hash"},
			{Flag: "tool", JSON: "tool", Usage: "agent to launch"},
			{Flag: "model", JSON: "model"},
			{Flag: "sandbox", JSON: "sandbox", Kind: "bool"},
		},
		Destructive: true,
	},
	{Path: "security fix attempts", Short: "List recent fix attempts and what they closed", Method: http.MethodGet, Route: "/api/security/fix/attempts"},
	{Path: "guard cloud show", Short: "Show the cloud guard settings (reputation, LLM judge)", Method: http.MethodGet, Route: "/api/guard/cloud"},
	{
		Path: "guard cloud set", Short: "Save the cloud guard settings (pass -q dry_run=1 to preview)", Method: http.MethodPut, Route: "/api/guard/cloud",
		Fields: []dashField{
			{Flag: "cloud-enabled", JSON: "cloud_enabled", Kind: "bool"},
			{Flag: "reputation-enabled", JSON: "reputation_enabled", Kind: "bool"},
		},
		Destructive: true,
		NeedsBody:   true,
	},
	{
		Path: "guard hook-probe", Short: "Probe one tool's guard hook live", Method: http.MethodPost, Route: "/api/guard/hook-probe",
		Args: []string{"tool"}, Fields: []dashField{{Flag: "gate", JSON: "gate", Usage: "which gate to probe"}},
	},
	{Path: "guard policy show", Short: "Show the guard policy layers (Policies editor)", Method: http.MethodGet, Route: "/api/guard/policy"},
	{
		Path: "guard policy set", Short: "Save the user guard policy (TOML content)", Method: http.MethodPut, Route: "/api/guard/policy",
		Fields: []dashField{{Flag: "content", JSON: "content", Usage: "the policy file content (or --data '{\"content\":...}')"}}, Destructive: true,
		NeedsBody: true,
	},
	{
		Path: "guard policy set-project", Short: "Save a project's trusted guard policy", Method: http.MethodPut, Route: "/api/guard/policy/project",
		Args: []string{"project_root"}, Fields: []dashField{{Flag: "content", JSON: "content", Usage: "the policy file content"}}, Destructive: true,
		NeedsBody: true,
	},
	{
		Path: "guard policy backup show", Short: "Show the guard policy backup", Method: http.MethodGet, Route: "/api/guard/policy/backup",
		Fields: []dashField{{Flag: "layer", JSON: "layer", Usage: "user (default) or trusted_project"}, {Flag: "project-root", JSON: "project_root"}},
	},
	{Path: "guard policy backup restore", Short: "Restore the guard policy backup (-q layer=trusted_project -q project_root=...)", Method: http.MethodPost, Route: "/api/guard/policy/backup", Destructive: true},
	{Path: "guard prompt detectors", Short: "Show the prompt guard detectors", Method: http.MethodGet, Route: "/api/guard/prompt/detectors"},
	{Path: "guard prompt judge", Short: "Show the prompt judge status", Method: http.MethodGet, Route: "/api/guard/prompt/judge"},
	{
		Path: "guard prompt probe", Short: "Probe the prompt guard hook (every tool, or one)", Method: http.MethodPost, Route: "/api/guard/prompt/probe",
		Fields: []dashField{{Flag: "tool", JSON: "tool"}},
	},
	{Path: "process capture estimate", Short: "Estimate capture cost for proposed settings (-q key=value per setting)", Method: http.MethodGet, Route: "/api/process/capture/estimate"},
	{Path: "process capture enable", Short: "Turn process capture on (-q dry_run=1 to preview)", Method: http.MethodPost, Route: "/api/process/enable-capture", Destructive: true},
	{Path: "process etw status", Short: "Show the Windows ETW provider status", Method: http.MethodGet, Route: "/api/process/etw/status"},
	{Path: "process etw register", Short: "Register the Windows ETW provider (elevation prompt)", Method: http.MethodPost, Route: "/api/process/etw/register", Destructive: true},
	{Path: "routing ledger", Short: "Show the routing apply ledger", Method: http.MethodGet, Route: "/api/routing/apply/ledger", Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int"}}},
	{
		Path: "routing revert", Short: "Revert a routing apply", Method: http.MethodPost, Route: "/api/routing/apply/revert",
		Fields:      []dashField{{Flag: "path", JSON: "path", Usage: "the applied file to revert"}, {Flag: "all", JSON: "all", Kind: "bool", Usage: "revert every apply"}},
		Destructive: true,
	},
	{Path: "routing health", Short: "Show per-model error rates (Routing overview)", Method: http.MethodGet, Route: "/api/routing/health"},
	{Path: "routing tiers", Short: "Show the routing tier table", Method: http.MethodGet, Route: "/api/routing/tiers"},
	{
		Path: "sandbox refusal-offers", Short: "List the allow offers for sandbox refusals", Method: http.MethodGet, Route: "/api/sandbox/refusals/allow",
		Fields: []dashField{{Flag: "run", JSON: "run_id"}, {Flag: "project", JSON: "project"}, {Flag: "before", JSON: "before", Kind: "int"}, {Flag: "limit", JSON: "limit", Kind: "int"}},
	},
	{
		Path: "sandbox refusal-allow", Short: "Allow what one sandbox refusal blocked", Method: http.MethodPut, Route: "/api/sandbox/refusals/allow",
		Fields: []dashField{{Flag: "id", JSON: "refusal_id", Kind: "int", Usage: "the refusal id"}}, Destructive: true,
	},
	{Path: "terminals status", Short: "Show one terminal run's live status card", Method: http.MethodGet, Route: "/api/terminal/{handle}/status", Args: []string{"handle"}},
	{Path: "terminals attachable", Short: "List sessions a terminal can attach to (New Terminal > attach)", Method: http.MethodGet, Route: "/api/attach/sessions"},
	{
		Path: "terminals models", Short: "List the models New Terminal offers for a tool", Method: http.MethodGet, Route: "/api/terminal/launch/models",
		Fields: []dashField{{Flag: "tool", JSON: "tool", Usage: "the tool to launch (e.g. claude-code)"}},
	},
	{
		Path: "terminals project-policy", Short: "Show the launch policy that applies to a project folder", Method: http.MethodGet, Route: "/api/terminal/project-policy",
		Fields: []dashField{{Flag: "dir", JSON: "dir", Usage: "the project folder"}},
	},
	{Path: "terminals first-launch show", Short: "Show the first-launch state (playground folder, consent)", Method: http.MethodGet, Route: "/api/terminal/first-launch"},
	{
		Path: "terminals first-launch consent", Short: "Record the first-launch consent for a tool and folder (the launchpad's Continue)", Method: http.MethodPost, Route: "/api/terminal/first-launch",
		Args: []string{"tool"}, Destructive: true,
		Fields: []dashField{{Flag: "folder", JSON: "folder", Usage: "project folder (empty: the playground)"}, {Flag: "changes", JSON: "changes", Kind: "strings", Usage: "the previewed changes being agreed to"}},
	},
	{Path: "terminals installs list", Short: "List the tools the dashboard installed (install record)", Method: http.MethodGet, Route: "/api/terminal/installs"},
	{
		Path: "terminals installs forget", Short: "Forget an install record entry", Method: http.MethodPost, Route: "/api/terminal/installs/forget",
		Args: []string{"tool"}, Destructive: true,
		Fields: []dashField{{Flag: "record-id", JSON: "record_id", Kind: "int", Usage: "the install record id"}},
	},
	{
		Path: "terminals limits set", Short: "Set the terminal limits (max concurrent runs, idle timeout)", Method: http.MethodPost, Route: "/api/terminal/limits",
		Destructive: true,
		Fields:      []dashField{{Flag: "max-concurrent", JSON: "max_concurrent", Kind: "int", Usage: "maximum concurrent terminals"}, {Flag: "idle-timeout", JSON: "idle_timeout", Usage: "idle timeout (e.g. 30m; empty: none)"}},
	},
	{Path: "terminals policy show", Short: "Show the terminal launch policy", Method: http.MethodGet, Route: "/api/terminal/policy"},
	{Path: "terminals policy set", Short: "Save the terminal launch policy (full object via --data, as `policy show` prints)", Method: http.MethodPut, Route: "/api/terminal/policy", Destructive: true, NeedsBody: true},
	{Path: "terminals tool-paths list", Short: "Show the resolved binary path of each launchable tool", Method: http.MethodGet, Route: "/api/launch/tool-paths"},
	{
		Path: "terminals tool-paths set", Short: `Set a tool's binary path (remove an override with --data '{"tool":"X","path":null}')`, Method: http.MethodPut, Route: "/api/launch/tool-paths",
		Args: []string{"tool", "path"}, Destructive: true,
	},
	{Path: "terminals project show", Short: "Show a run's project panel (root, branch)", Method: http.MethodGet, Route: "/api/terminal/project/{token}", Args: []string{"token"}},
	{
		Path: "terminals project files", Short: "List files in a run's project", Method: http.MethodGet, Route: "/api/terminal/project/{token}/files", Args: []string{"token"},
		Fields: []dashField{{Flag: "path", JSON: "path", Usage: "folder inside the project"}},
	},
	{
		Path: "terminals project file", Short: "Show one file of a run's project", Method: http.MethodGet, Route: "/api/terminal/project/{token}/file", Args: []string{"token"},
		Fields: []dashField{{Flag: "path", JSON: "path", Usage: "file inside the project"}},
	},
	{Path: "terminals project git", Short: "Show a run's project git state", Method: http.MethodGet, Route: "/api/terminal/project/{token}/git", Args: []string{"token"}},
	{Path: "terminals ssh-profiles list", Short: "List the SSH launch profiles", Method: http.MethodGet, Route: "/api/terminal/ssh/profiles"},
	{Path: "terminals ssh-profiles set", Short: "Save the SSH launch profiles (full object via --data, as `ssh-profiles list` prints)", Method: http.MethodPut, Route: "/api/terminal/ssh/profiles", Destructive: true, NeedsBody: true},
	{
		Path: "terminals ssh-profiles test", Short: "Test-connect an SSH profile draft", Method: http.MethodPost, Route: "/api/terminal/ssh/profiles/test",
		Args: []string{"name"},
		Fields: []dashField{
			{Flag: "host", JSON: "host"}, {Flag: "user", JSON: "user"}, {Flag: "port", JSON: "port", Kind: "int"},
			{Flag: "key-path", JSON: "key_path"}, {Flag: "label", JSON: "label"},
		},
	},
	{Path: "sandbox config show", Short: "Show the terminal sandbox settings", Method: http.MethodGet, Route: "/api/terminal/sandbox/config"},
	{Path: "sandbox config set", Short: "Save the terminal sandbox settings (full object via --data, as `config show` prints)", Method: http.MethodPut, Route: "/api/terminal/sandbox/config", Destructive: true, NeedsBody: true},
	{
		Path: "sandbox install-versions", Short: "List the tool versions a sandbox can install", Method: http.MethodGet, Route: "/api/terminal/sandbox/install-versions",
		Fields: []dashField{{Flag: "tool", JSON: "tool", Usage: "the tool"}},
	},
	{Path: "sandbox strace show", Short: "Show the sandbox strace (ptrace seize) switch", Method: http.MethodGet, Route: "/api/terminal/sandbox/ptrace-seize"},
	{
		Path: "sandbox strace set", Short: "Turn the sandbox strace (ptrace seize) switch on or off", Method: http.MethodPost, Route: "/api/terminal/sandbox/ptrace-seize",
		Destructive: true, Fields: []dashField{{Flag: "enabled", JSON: "enabled", Kind: "bool", Usage: "on (--enabled) or off (--enabled=false)"}},
	},
	{Path: "sandbox readopt-end", Short: "End a run offered for re-adoption (its container is removed)", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/readopt/end", Args: []string{"run"}, Destructive: true},
	{
		Path: "sandbox hosted workspace", Short: "Show what a hosted run would upload from a folder", Method: http.MethodGet, Route: "GET /api/terminal/sandbox/hosted/workspace",
		Fields: []dashField{{Flag: "dir", JSON: "dir", Usage: "the folder"}},
	},
	{
		Path: "sandbox hosted key-source", Short: "Allow or stop a key source for a tool in hosted runs", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/hosted/key-sources",
		Args: []string{"tool", "source"}, Destructive: true, Fields: []dashField{{Flag: "on", JSON: "on", Kind: "bool", Usage: "allow (--on) or stop (--on=false)"}},
	},
	{Path: "sandbox returns list", Short: "List returned work: saved diffs and local copies", Method: http.MethodGet, Route: "GET /api/terminal/sandbox/returns"},
	{
		Path: "sandbox returns diff", Short: "Preview a saved diff", Method: http.MethodGet, Route: "GET /api/terminal/sandbox/returns/diff",
		Args: []string{"run"},
	},
	{Path: "sandbox returns branch", Short: "Open a saved diff as a branch", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/returns/branch", Args: []string{"run"}, Destructive: true},
	{Path: "sandbox returns remove-diff", Short: "Remove a saved diff", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/returns/remove-diff", Args: []string{"run"}, Destructive: true},
	{Path: "sandbox returns remove-copy", Short: "Remove a local copy (refused while it holds unreturned work)", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/returns/remove-copy", Args: []string{"run"}, Destructive: true},
	{Path: "sandbox returns remove-safe-copies", Short: "Remove every local copy that is safe to remove", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/returns/remove-safe-copies", Destructive: true},
	{Path: "sandbox sandhold plan", Short: "Show the SandHold card's plan (what Use SandHold would change)", Method: http.MethodGet, Route: "GET /api/terminal/sandbox/sandhold/plan"},
	{Path: "sandbox sandhold connect-cancel", Short: "Stop a pending SandHold connect", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/sandhold/connect/cancel", Destructive: true},
	{
		Path: "sandbox sandhold use-undo", Short: "Undo Use SandHold (the fingerprint of the change list `sandbox sandhold plan` shows)", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/sandhold/use/undo",
		Args: []string{"fingerprint"}, Destructive: true,
	},
	{Path: "setup browser status", Short: "Show the browser capture setup state", Method: http.MethodGet, Route: "/api/setup/browser"},
	{
		Path: "setup browser install", Short: "Install browser capture (the native host)", Method: http.MethodPost, Route: "/api/setup/browser",
		Destructive: true,
		Fields:      []dashField{{Flag: "extension-id", JSON: "extension_id", Usage: "the Chromium extension id"}, {Flag: "dry-run", JSON: "dry_run", Kind: "bool", Usage: "preview only"}},
	},
	{Path: "setup login-start status", Short: "Show whether Observer starts at login", Method: http.MethodGet, Route: "/api/setup/login-start"},
	{
		Path: "setup login-start set", Short: "Install or remove start at login (action: install|remove)", Method: http.MethodPost, Route: "/api/setup/login-start",
		Args: []string{"action"}, Destructive: true,
		Fields: []dashField{{Flag: "dry-run", JSON: "dry_run", Kind: "bool", Usage: "preview only"}},
	},
	{Path: "setup windows-homes list", Short: "List the Windows homes a WSL daemon can set up (cross-OS)", Method: http.MethodGet, Route: "/api/setup/windows-homes"},
	{
		Path: "setup windows-homes apply", Short: "Set up a tool's Windows home from WSL", Method: http.MethodPost, Route: "/api/setup/windows-homes/apply",
		Args: []string{"target", "home"}, Destructive: true,
		Fields: []dashField{{Flag: "dry-run", JSON: "dry_run", Kind: "bool", Usage: "preview only"}, {Flag: "force", JSON: "force", Kind: "bool", Usage: "replace entries Observer did not write"}},
	},
	{Path: "health failures", Short: "List recent failures (Settings > Health)", Method: http.MethodGet, Route: "/api/health/failures"},
	{Path: "update terminal show", Short: "Show the update command the update terminal would run", Method: http.MethodGet, Route: "/api/health/update-terminal"},
	{Path: "update terminal open", Short: "Open a setup terminal running the update command", Method: http.MethodPost, Route: "/api/health/update-terminal", Destructive: true},
	{Path: "update auto-apply show", Short: "Show the update auto-apply setting", Method: http.MethodGet, Route: "/api/update/auto-apply"},
	{
		Path: "update auto-apply set", Short: `Set update auto-apply (--auto-apply / --auto-apply=false; unset with --data '{"auto_apply":null}')`, Method: http.MethodPut, Route: "/api/update/auto-apply",
		Destructive: true, Fields: []dashField{{Flag: "auto-apply", JSON: "auto_apply", Kind: "bool", Usage: "apply updates automatically"}},
		NeedsBody: true,
	},
	{
		Path: "update extension-version", Short: "Report the VS Code extension version to the update check", Method: http.MethodPost, Route: "/api/update/extension-version",
		Fields: []dashField{{Flag: "version", JSON: "version", Usage: "the extension's version (empty: none to report)"}},
	},
	{
		Path: "remote add-device", Short: "Mint a fresh pairing secret for one more device (keeps paired devices connected)",
		Method: http.MethodPost, Route: "/api/remote/add-device", Destructive: true,
	},
	{
		Path: "remote allow-terminal", Short: "Allow or refuse remote terminal control (--allow=false also revokes live remote writers)",
		Method: http.MethodPost, Route: "/api/remote/allow-terminal", Destructive: true,
		Fields: []dashField{{Flag: "allow", JSON: "allow_terminal", Kind: "bool", Usage: "true to allow remote terminal control, false to refuse it (required)"}},
	},
	{
		Path: "remote allow-terminal-view", Short: "Allow or refuse read-only remote terminal viewing",
		Method: http.MethodPost, Route: "/api/remote/allow-terminal-view", Destructive: true,
		Fields: []dashField{{Flag: "allow", JSON: "allow_terminal_view", Kind: "bool", Usage: "true to allow remote terminal viewing, false to refuse it (required)"}},
	},
	{
		Path: "remote allow-takeover", Short: "Allow or refuse a remote device taking over a terminal (Terminal control tab)",
		Method: http.MethodPost, Route: "/api/remote/allow-remote-takeover", Destructive: true,
		Fields: []dashField{{Flag: "allow", JSON: "allow_remote_terminal_takeover", Kind: "bool", Usage: "true to allow remote takeover, false to refuse it (required)"}},
	},
	{
		Path: "remote revoke-standing-on-takeover", Short: "Revoke the standing terminal credential whenever a takeover happens (Terminal control tab)",
		Method: http.MethodPost, Route: "/api/remote/standing-revoke-on-takeover", Destructive: true,
		Fields: []dashField{{Flag: "revoke", JSON: "revoke_standing_on_takeover", Kind: "bool", Usage: "true to revoke on takeover, false to keep it (required)"}},
	},
	{Path: "remote standing-terminal status", Short: "Show the standing terminal credential's state", Method: http.MethodGet, Route: "/api/remote/standing-terminal"},
	{
		Path: "remote standing-terminal mint", Short: "Mint (or rotate) the standing terminal credential; a rotate kills writers on the old one",
		Method: http.MethodPost, Route: "/api/remote/standing-terminal/mint", Destructive: true,
	},
	{
		Path: "remote standing-terminal revoke", Short: "Revoke the standing terminal credential and kill every live remote writer",
		Method: http.MethodPost, Route: "/api/remote/standing-terminal/revoke", Destructive: true,
	},
	{Path: "remote tailscale status", Short: "Show Tailscale's install, login and serve state for remote access", Method: http.MethodGet, Route: "/api/remote/tailscale/status"},
	{
		Path: "remote tailscale serve", Short: "Publish the remote-access backend port over tailscale serve",
		Method: http.MethodPost, Route: "/api/remote/tailscale/serve", Destructive: true,
	},
	{
		Path: "remote tailscale operator-grant", Short: "Make this user a Tailscale operator (so serve needs no sudo)",
		Method: http.MethodPost, Route: "/api/remote/tailscale/operator-grant", Destructive: true,
	},
	{
		Path: "remote tailscale login", Short: "Start the Tailscale login (prints the login URL)",
		Method: http.MethodPost, Route: "/api/remote/tailscale/login", Destructive: true,
	},
	{
		Path: "remote tailscale install", Short: "Install Tailscale on this machine",
		Method: http.MethodPost, Route: "/api/remote/tailscale/install", Destructive: true,
	},
	{Path: "projects list", Short: "List projects with sessions, spend, commits and capture (Projects page)", Method: http.MethodGet, Route: "/api/projects"},
	{
		Path: "projects commits", Short: "A project's commits tab", Method: http.MethodGet, Route: "/api/project/{id}/commits", Args: []string{"id"},
		Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int", Usage: "most rows to return"}},
	},
	{
		Path: "projects prompts", Short: "A project's prompts tab", Method: http.MethodGet, Route: "/api/project/{id}/prompts", Args: []string{"id"},
		Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int", Usage: "most rows to return"}},
	},
	{
		Path: "projects grade", Short: "Grade one of a project's prompts (as the prompts tab does)", Method: http.MethodPost,
		Route: "/api/project/{id}/prompts/{action_id}/grade", Args: []string{"id", "action_id"},
		Fields: []dashField{{Flag: "tier", JSON: "tier", Usage: "grading tier, as the page offers"}},
	},
	{
		Path: "projects cost", Short: "A project's cost tab", Method: http.MethodGet, Route: "/api/project/{id}/cost", Args: []string{"id"},
		Fields: []dashField{{Flag: "by", JSON: "by", Usage: "bucket by tool, model, day or session"}},
	},
	{Path: "projects cloud", Short: "A project's cloud lane card", Method: http.MethodGet, Route: "/api/project/{id}/cloud", Args: []string{"id"}},
	{Path: "projects skills", Short: "A project's skills tab", Method: http.MethodGet, Route: "/api/project/{id}/skills", Args: []string{"id"}},
	{Path: "projects quality", Short: "A project's quality tab", Method: http.MethodGet, Route: "/api/project/{id}/quality", Args: []string{"id"}},
	{Path: "projects commit-scan", Short: "Scan a project's git history for commits now", Method: http.MethodPost, Route: "/api/project/{id}/commit-scan", Args: []string{"id"}},
	{
		Path: "sessions calendar", Short: "Sessions and cost per day (Sessions calendar view)", Method: http.MethodGet, Route: "/api/sessions/calendar",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "tool", JSON: "tool"}, {Flag: "project", JSON: "project"}},
	},
	{Path: "session show", Short: "A session's detail (tokens, cost by model, lineage)", Method: http.MethodGet, Route: "/api/session/{id}", Args: dashSessionArg},
	{
		Path: "session messages", Short: "A session's per-message timeline (Messages panel)", Method: http.MethodGet, Route: "/api/session/{id}/messages", Args: dashSessionArg,
		Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int"}, {Flag: "offset", JSON: "offset", Kind: "int"}, {Flag: "tail", JSON: "tail", Kind: "int", Usage: "the last N messages"}, {Flag: "detail", JSON: "detail", Usage: "detail level, as the panel asks"}, {Flag: "locate", JSON: "locate", Usage: "page to the message holding this action id"}},
	},
	{Path: "session cache", Short: "A session's cache tab (tier, entries, events, efficiency)", Method: http.MethodGet, Route: "/api/session/{id}/cache", Args: dashSessionArg},
	{
		Path: "session cache-forecast", Short: "Forecast the cost of switching a session's model", Method: http.MethodGet, Route: "/api/session/{id}/cache/forecast", Args: dashSessionArg,
		Fields: []dashField{{Flag: "model", JSON: "model", Usage: "the model to switch to"}},
	},
	{Path: "session loc", Short: "A session's lines-of-code authorship", Method: http.MethodGet, Route: "/api/session/{id}/loc", Args: dashSessionArg},
	{Path: "session commits", Short: "The commits a session's prompts reached", Method: http.MethodGet, Route: "/api/session/{id}/commits", Args: dashSessionArg},
	{Path: "session delivery", Short: "Where a session's commits went (pushed, PR, landed)", Method: http.MethodGet, Route: "/api/session/{id}/delivery", Args: dashSessionArg},
	{
		Path: "session processes", Short: "A session's process tree (Processes drawer)", Method: http.MethodGet, Route: "/api/session/{id}/processes", Args: dashSessionArg,
		Fields: []dashField{{Flag: "from", JSON: "from", Usage: "RFC3339 start"}, {Flag: "to", JSON: "to", Usage: "RFC3339 end"}, {Flag: "since", JSON: "since", Usage: "RFC3339: rows after this"}, {Flag: "limit", JSON: "limit", Kind: "int"}},
	},
	{Path: "session process-summary", Short: "A session's process capture summary (System tab)", Method: http.MethodGet, Route: "/api/session/{id}/processes/summary", Args: dashSessionArg},
	{
		Path: "session metrics", Short: "A session's CPU, RSS and disk series (Session cockpit)", Method: http.MethodGet, Route: "/api/session/{id}/metrics", Args: dashSessionArg,
		Fields: []dashField{{Flag: "bucket", JSON: "bucket", Usage: "bucket width as a Go duration, e.g. 10s"}},
	},
	{
		Path: "session network", Short: "A session's network egress events", Method: http.MethodGet, Route: "/api/session/{id}/network", Args: dashSessionArg,
		Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int"}, {Flag: "summary", JSON: "summary", Usage: "summary mode, as the page asks (e.g. 1)"}},
	},
	{Path: "session subagents", Short: "A session's sub-agent summaries", Method: http.MethodGet, Route: "/api/session/{id}/subagents", Args: dashSessionArg},
	{
		Path: "session guard", Short: "A session's guard verdicts (deny/ask/flag)", Method: http.MethodGet, Route: "/api/session/{id}/guard", Args: dashSessionArg,
		Fields: []dashField{{Flag: "include-flags", JSON: "include_flags", Usage: "include flag-only verdicts (1)"}},
	},
	{Path: "session mcp-calls", Short: "A session's MCP calls", Method: http.MethodGet, Route: "/api/session/{id}/mcp-calls", Args: dashSessionArg},
	{Path: "session raw-events", Short: "A session's raw hook events", Method: http.MethodGet, Route: "/api/session/{id}/raw-events", Args: dashSessionArg},
	{
		Path: "session handoff-estimate", Short: "Estimate a hand-off of a session to another tool or model", Method: http.MethodGet, Route: "/api/session/{id}/handoff/estimate", Args: dashSessionArg,
		Fields: []dashField{{Flag: "to", JSON: "to", Usage: "target tool"}, {Flag: "target-model", JSON: "target_model"}, {Flag: "fork", JSON: "fork", Usage: "fork after this 1-based message"}, {Flag: "carry", JSON: "carry", Usage: "what to carry over"}},
	},
	{
		Path: "session handoff", Short: "Write a HANDOFF file for a session (the hand-off modal's Confirm)", Method: http.MethodPost, Route: "/api/session/{id}/handoff", Args: dashSessionArg,
		Fields: []dashField{{Flag: "to", JSON: "to", Usage: "target tool"}, {Flag: "target-model", JSON: "target_model"}, {Flag: "fork-message", JSON: "fork_message", Kind: "int", Usage: "fork after this 1-based message (0 = last)"}, {Flag: "carry", JSON: "carry"}, {Flag: "out-path", JSON: "out_path", Usage: "write here instead of the project root"}, {Flag: "dry-run", JSON: "dry_run", Kind: "bool", Usage: "write nothing, show what would be written"}},
	},
	{
		Path: "session launch", Short: "Launch a new terminal that continues a session (prints the terminal token)", Method: http.MethodPost, Route: "/api/session/{id}/launch", Args: dashSessionArg,
		Fields: []dashField{{Flag: "to", JSON: "to", Usage: "target tool"}, {Flag: "carry", JSON: "carry"}, {Flag: "fork-message", JSON: "fork_message", Kind: "int"}},
	},
	{Path: "session resume", Short: "Resume a session in a new dashboard terminal (prints the terminal token)", Method: http.MethodPost, Route: "/api/session/{id}/resume", Args: dashSessionArg},
	{Path: "session predict", Short: "A session's cost and outcome prediction (as `observer predict`)", Method: http.MethodGet, Route: "/api/session/{id}/predict", Args: dashSessionArg},
	{Path: "session tasks", Short: "A session's task report", Method: http.MethodGet, Route: "/api/session/{id}/tasks", Args: dashSessionArg},
	{Path: "session org-intel", Short: "A session's organization intelligence card", Method: http.MethodGet, Route: "/api/session/{id}/org-intel", Args: dashSessionArg},
	{Path: "session tags", Short: "A session's tags, favorite, note, rating and title", Method: http.MethodGet, Route: "/api/session/{id}/tags", Args: dashSessionArg},
	{
		Path: "session tag", Short: "Change a session's tags, favorite, note, rating or title", Method: http.MethodPost, Route: "/api/session/{id}/tags", Args: dashSessionArg,
		Fields: []dashField{{Flag: "add", JSON: "add", Kind: "strings", Usage: "tags to add"}, {Flag: "remove", JSON: "remove", Kind: "strings", Usage: "tags to remove"}, {Flag: "favorite", JSON: "favorite", Kind: "bool"}, {Flag: "note", JSON: "note"}, {Flag: "rating", JSON: "rating", Kind: "int"}, {Flag: "title", JSON: "title"}},
	},
	{Path: "session quality", Short: "A session's quality score", Method: http.MethodGet, Route: "/api/session/{id}/quality", Args: dashSessionArg},
	{Path: "session score", Short: "Score a session's quality now (the quality tab's Score button)", Method: http.MethodPost, Route: "/api/session/{id}/quality", Args: dashSessionArg},
	{Path: "session verbosity", Short: "A session's verbosity analysis", Method: http.MethodGet, Route: "/api/session/{id}/verbosity", Args: dashSessionArg},
	{
		Path: "agent-config preview", Short: "Preview a settings save without writing it (Agent config page)", Method: http.MethodPost, Route: "/api/agent-config/preview",
		Fields: []dashField{
			{Flag: "tool", JSON: "tool", Usage: "AI client, e.g. claude-code"},
			{Flag: "file-id", JSON: "file_id", Usage: "settings file id (agent-config list shows them)"},
			{Flag: "project", JSON: "project", Usage: "project root for a project-scope file"},
			{Flag: "path", JSON: "path", Usage: "file path for a glob row (instruction, skill, agent)"},
			{Flag: "raw", JSON: "raw", Usage: "the whole new file text (edits go in --data as {\"edits\":[...]})"},
		},
	},
	{
		Path: "agent-config common preview", Short: "Preview a shared-key save across clients without writing it (Agent config > Common)", Method: http.MethodPost, Route: "/api/agent-config/common/preview",
		Args: []string{"key"},
		Fields: []dashField{
			{Flag: "value", JSON: "value", Usage: "new value (JSON numbers and objects go in --data)"},
			{Flag: "project", JSON: "project", Usage: "project root for a project-scope save"},
			{Flag: "placement", JSON: "placement", Usage: "where the key is written, as the page offers"},
			{Flag: "clear", JSON: "clear", Kind: "bool", Usage: "preview clearing the key"},
		},
	},
	{
		Path: "agent-config instructions new-path", Short: "Pick the path for a new instruction file (Agent config > Instructions)", Method: http.MethodGet, Route: "/api/agent-config/instructions/new-path",
		Fields: []dashField{
			{Flag: "tool", JSON: "tool", Usage: "AI client"},
			{Flag: "file-id", JSON: "file_id", Usage: "instruction file row id"},
			{Flag: "project", JSON: "project", Usage: "project root"},
			{Flag: "name", JSON: "name", Usage: "the new file's name"},
		},
	},
	{Path: "arena diff", Short: "Show one arena candidate's patch", Method: http.MethodGet, Route: "/api/arena/runs/{id}/diff/{cid}", Args: []string{"id", "cid"}},
	{
		Path: "arena candidate", Short: "Keep (apply) or discard one arena candidate (action: keep | discard)", Method: http.MethodPost, Route: "/api/arena/runs/{id}/action/{cid}",
		Args: []string{"id", "cid", "action"}, Destructive: true,
		Fields: []dashField{{Flag: "strategy", JSON: "strategy", Usage: "keep strategy, as the page offers (default squash)"}},
	},
	{Path: "backfill status", Short: "Backfill status card: what each backfill mode would fix (Settings > Backfill)", Method: http.MethodGet, Route: "/api/backfill/status"},
	{Path: "backfill jobs", Short: "List backfill jobs started from the dashboard", Method: http.MethodGet, Route: "/api/backfill/jobs"},
	{Path: "backfill job", Short: "Show one backfill job's progress", Method: http.MethodGet, Route: "/api/backfill/jobs/{id}", Args: []string{"id"}},
	{
		Path: "cloud digests", Short: "List the stored project digests (Settings > Cloud)", Method: http.MethodGet, Route: "/api/cloud/digests",
		Fields: []dashField{{Flag: "project", JSON: "project", Usage: "limit to one project root"}, {Flag: "limit", JSON: "limit", Kind: "int"}},
	},
	{
		Path: "cloud events", Short: "List recent cloud activity events (Settings > Cloud)", Method: http.MethodGet, Route: "/api/cloud/events",
		Fields: []dashField{{Flag: "since", JSON: "since", Usage: "RFC 3339 start time (default: the page's window)"}},
	},
	{
		Path: "cloud ledger", Short: "Show the cloud egress ledger: what left this machine (Settings > Cloud)", Method: http.MethodGet, Route: "/api/cloud/ledger",
		Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int"}},
	},
	{Path: "cloud session", Short: "Show one session's cloud eligibility, receipts and enrichment", Method: http.MethodGet, Route: "/api/cloud/session/{id}", Args: []string{"id"}},
	{
		Path: "codex-support", Short: "Codex support matrix: what Observer captures from Codex", Method: http.MethodGet, Route: "/api/codex/support",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}},
	},
	{
		Path: "compaction events", Short: "List context-compaction events (Compression page)", Method: http.MethodGet, Route: "/api/compaction/events",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days (default 7)"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}, {Flag: "tool", JSON: "tool", Usage: "limit to one AI client"}},
	},
	{Path: "components preview", Short: "Preview a component selection change (the change goes in --data as {\"change\":{...}})", Method: http.MethodPost, Route: "/api/components/preview", NeedsBody: true},
	{Path: "components purge-preview", Short: "Preview purging a component's data (the plan purge applies)", Method: http.MethodPost, Route: "/api/components/purge/preview", Args: []string{"component"}},
	{Path: "config backup show", Short: "Show the config.toml backup the last dashboard save kept", Method: http.MethodGet, Route: "/api/config/backup"},
	{Path: "config backup restore", Short: "Restore config.toml from its backup (swaps the two files)", Method: http.MethodPost, Route: "/api/config/backup", Destructive: true},
	{Path: "config pricing-defaults", Short: "Show the shipped default prices (Settings > Pricing)", Method: http.MethodGet, Route: "/api/config/pricing/defaults"},
	{Path: "cost display", Short: "Show how cost is displayed (dollars or tokens) and why", Method: http.MethodGet, Route: "/api/cost-display"},
	{Path: "cowork reconcile", Short: "Reconcile Claude cowork sessions against their cost rows", Method: http.MethodGet, Route: "/api/cowork/reconcile"},
	{Path: "org probe", Short: "Probe an organization server address before enrolling", Method: http.MethodPost, Route: "/api/enrolment/probe", Args: []string{"org_url"}},
	{
		Path: "org grant decide", Short: "Accept or decline a changed organization grant (org grant show reads it)", Method: http.MethodPost, Route: "/api/enrolment/grant-decision",
		Args: []string{"offer_id"}, Destructive: true,
		Fields: []dashField{{Flag: "accept", JSON: "accept", Kind: "bool", Usage: "accept the grant (omit to decline)"}},
	},
	{Path: "file state", Short: "Show one file's freshness: last read, last write, tools that touched it", Method: http.MethodGet, Route: "/api/file/state", Args: []string{"path"}},
	{Path: "governance show", Short: "Show the organization's governance of this dashboard (hidden pages, pricing, online)", Method: http.MethodGet, Route: "/api/governance"},
	{Path: "instances list", Short: "List the remote Observer instances (ssh profiles) and their state", Method: http.MethodGet, Route: "/api/instances"},
	{Path: "instances connect", Short: "Connect to a remote instance (opens its forward)", Method: http.MethodPost, Route: "/api/instances/{name}/connect", Args: []string{"name"}, Destructive: true},
	{Path: "instances disconnect", Short: "Disconnect a remote instance", Method: http.MethodPost, Route: "/api/instances/{name}/disconnect", Args: []string{"name"}},
	{Path: "instances test", Short: "Test a remote instance's connection (changes nothing)", Method: http.MethodPost, Route: "/api/instances/{name}/test", Args: []string{"name"}},
	{Path: "intel digests", Short: "List the organization's project digests for this member (Settings > Intel)", Method: http.MethodGet, Route: "/api/intel/digests"},
	{
		Path: "jobs list", Short: "List background command jobs started from the dashboard", Method: http.MethodGet, Route: "/api/jobs",
		Fields: []dashField{{Flag: "mode", JSON: "mode", Usage: "limit to one job kind"}},
	},
	{Path: "jobs show", Short: "Show one background command job", Method: http.MethodGet, Route: "/api/jobs/{id}", Args: []string{"id"}},
	{Path: "jobs cancel doctor-integrity", Short: "Cancel a running integrity check job", Method: http.MethodPost, Route: "/api/jobs/doctor-integrity/cancel", Args: []string{"job_id"}, Destructive: true},
	{Path: "jobs cancel reclaim-cleanup", Short: "Cancel a running reclaim cleanup job", Method: http.MethodPost, Route: "/api/jobs/reclaim-cleanup/cancel", Args: []string{"job_id"}, Destructive: true},
	{
		Path: "mcp value", Short: "MCP value card: calls and bytes served per tool", Method: http.MethodGet, Route: "/api/mcp/value",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days (default 30)"}},
	},
	{
		Path: "me credentials", Short: "List the AI client credentials on this machine (You page)", Method: http.MethodGet, Route: "/api/me/credentials",
		Fields: []dashField{{Flag: "check", JSON: "check", Usage: "1 checks each credential live, as the page's Check button"}},
	},
	{Path: "me machine", Short: "This machine's card (You page)", Method: http.MethodGet, Route: "/api/me/machine"},
	{Path: "me tool-accounts", Short: "The accounts each AI client is signed in as (You page)", Method: http.MethodGet, Route: "/api/me/tool-accounts"},
	{Path: "own-agents list", Short: "List your own agents (Sessions page)", Method: http.MethodGet, Route: "/api/own-agents"},
	{
		Path: "patterns timeseries", Short: "Pattern detections per day (Patterns page)", Method: http.MethodGet, Route: "/api/patterns/timeseries",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}, {Flag: "tool", JSON: "tool", Usage: "limit to one AI client"}},
	},
	{Path: "sdk receiver", Short: "OTLP receiver card: where apps send traces and what arrived", Method: http.MethodGet, Route: "/api/sdk/receiver"},
	{
		Path: "search", Short: "Search sessions, actions and files (the search box)", Method: http.MethodGet, Route: "/api/search",
		Args: []string{"q"}, Fields: []dashField{{Flag: "limit", JSON: "limit", Kind: "int", Usage: "max results (1-50)"}},
	},
	{
		Path: "status scoped", Short: "Status counts for one tool or project window", Method: http.MethodGet, Route: "/api/status/scoped",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}, {Flag: "tool", JSON: "tool", Usage: "limit to one AI client"}},
	},
	{
		Path: "suggest write", Short: "Write the learned suggestions into a project's instruction file (Suggestions page)", Method: http.MethodPost, Route: "/api/suggest/write",
		Destructive: true,
		Fields: []dashField{
			{Flag: "project-root", JSON: "project_root", Usage: "project root to write into"},
			{Flag: "days", JSON: "days", Kind: "int", Usage: "learn from failures in the last N days"},
			{Flag: "target", JSON: "target", Usage: "claude, agents or cursor"},
		},
	},
	{
		Path: "timeseries actions", Short: "Actions per bucket, failures and per-tool split (Analysis page)", Method: http.MethodGet, Route: "/api/timeseries/actions",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}, {Flag: "tool", JSON: "tool", Usage: "limit to one AI client"}, {Flag: "gran", JSON: "gran", Usage: "bucket granularity, as the page's picker"}},
	},
	{
		Path: "tools breakdown", Short: "Per-tool action breakdown (Tools page)", Method: http.MethodGet, Route: "/api/tools/breakdown",
		Fields: []dashField{{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days"}, {Flag: "project", JSON: "project", Usage: "limit to one project"}, {Flag: "tool", JSON: "tool", Usage: "limit to one AI client"}},
	},
	// Briefing page: questions, coaching and the action buttons (T10b).
	{
		Path: "briefing ask", Short: "Ask the briefing a question about a day (Briefing > Ask; an LLM call)", Method: http.MethodPost, Route: "/api/briefing/ask",
		Args: []string{"question"}, Fields: []dashField{{Flag: "date", JSON: "date", Usage: "the day asked about (YYYY-MM-DD)"}, {Flag: "window", JSON: "window", Usage: "window (7d, 30d, ...)"}},
	},
	{
		Path: "briefing ask-past", Short: "Ask about past sessions (Briefing > Ask the past; an LLM call)", Method: http.MethodPost, Route: "/api/briefing/ask-past",
		Args: []string{"question"}, Fields: []dashField{{Flag: "window", JSON: "window"}, {Flag: "project", JSON: "project"}},
	},
	{
		Path: "briefing coaching", Short: "Coaching notes for a window (Briefing > Coaching; an LLM call)", Method: http.MethodPost, Route: "/api/briefing/coaching",
		Fields: []dashField{{Flag: "window", JSON: "window"}, {Flag: "project", JSON: "project"}},
	},
	{
		Path: "briefing triage", Short: "Triage a day's spend (Briefing > Triage)", Method: http.MethodPost, Route: "/api/briefing/triage",
		Fields: []dashField{{Flag: "date", JSON: "date"}, {Flag: "window", JSON: "window"}, {Flag: "project", JSON: "project"}},
	},
	{
		Path: "briefing diagnose", Short: "Diagnose a spend change (Briefing > Diagnose; an LLM call)", Method: http.MethodPost, Route: "/api/briefing/diagnose",
		Fields: []dashField{{Flag: "window", JSON: "window"}, {Flag: "project", JSON: "project"}},
	},
	{Path: "briefing session", Short: "One session as the briefing links it (session detail)", Method: http.MethodGet, Route: "/api/briefing/session/{id}", Args: []string{"id"}},
	{
		Path: "briefing plan", Short: "Plan an opportunity's change, simulate-first (Briefing > action button)", Method: http.MethodPost, Route: "/api/briefing/cta/plan",
		Args: []string{"dedup_key"}, Fields: []dashField{{Flag: "window", JSON: "window"}},
	},
	{
		Path: "briefing apply", Short: "Apply an opportunity's planned change to config.toml", Method: http.MethodPost, Route: "/api/briefing/cta/apply",
		Args: []string{"dedup_key"}, Fields: []dashField{{Flag: "window", JSON: "window"}, {Flag: "change-id", JSON: "change_id", Usage: "the plan's change id"}}, Destructive: true,
	},
	{
		Path: "briefing revert", Short: "Revert an applied briefing change", Method: http.MethodPost, Route: "/api/briefing/cta/revert",
		Fields: []dashField{{Flag: "section", JSON: "section"}, {Flag: "key", JSON: "key"}, {Flag: "all", JSON: "all", Kind: "bool", Usage: "revert every applied change"}}, Destructive: true,
	},
	{
		Path: "briefing suspend", Short: "Snooze or pause a briefing action", Method: http.MethodPost, Route: "/api/briefing/cta/suspend",
		Args: []string{"dedup_key"}, Fields: []dashField{{Flag: "change-id", JSON: "change_id"}, {Flag: "until", JSON: "until", Usage: "snooze until (RFC 3339); empty pauses"}, {Flag: "detector", JSON: "detector"}, {Flag: "title", JSON: "title"}},
	},
	{
		Path: "briefing resume", Short: "Resume a snoozed or paused briefing action", Method: http.MethodPost, Route: "/api/briefing/cta/resume",
		Args: []string{"dedup_key"}, Fields: []dashField{{Flag: "change-id", JSON: "change_id"}},
	},
	// SandHold placement advice (Terminals > SandHold > Advise).
	{Path: "sandbox sandhold advise questions", Short: "The three placement questions SandHold asks", Method: http.MethodGet, Route: "GET /api/terminal/sandbox/sandhold/advise"},
	{
		Path: "sandbox sandhold advise answer", Short: "Answer the placement questions; SandHold advises where to run", Method: http.MethodPost, Route: "POST /api/terminal/sandbox/sandhold/advise",
		Fields: []dashField{{Flag: "runs", JSON: "runs"}, {Flag: "trust", JSON: "trust"}},
	},
}

// dashSessionArg is the session id argument of the session detail verbs.
var dashSessionArg = []string{"id"}

// dashSecFindingFilter is the findings filter the Security > Findings page
// sends to its list, facets, groups and fix plan (securityFindingsFilter).
var dashSecFindingFilter = []dashField{
	{Flag: "project", JSON: "project", Usage: "project root hash(es), comma separated"},
	{Flag: "status", JSON: "status", Usage: "finding status (empty: every status)"},
	{Flag: "severity", JSON: "severity", Usage: "severities, comma separated"},
	{Flag: "category", JSON: "category", Usage: "categories, comma separated"},
	{Flag: "driver", JSON: "driver", Usage: "scanner drivers, comma separated"},
	{Flag: "rule", JSON: "rule", Usage: "exact rule id"},
	{Flag: "package", JSON: "package", Usage: "dependency name@version"},
	{Flag: "path", JSON: "path", Usage: "project-relative path"},
	{Flag: "text", JSON: "q", Usage: "free text over rule, message, path and package"},
}

// dashWindowFields are the time-window query flags the analytics pages send.
var dashWindowFields = []dashField{
	{Flag: "days", JSON: "days", Kind: "int", Usage: "window in days (the page's range picker)"},
	{Flag: "project", JSON: "project", Usage: "limit to one project"},
}

// dashVerbRoutePattern is the route as the dashboardWebParity table keys it: the Route with
// any method prefix kept (a method-split registration) and "{x}" segments
// reduced to the registered subtree prefix when the registration is a bare
// subtree ("/api/action/{id}" -> "/api/action/").
func (v dashVerb) routePath() (method, path string) {
	method, path = v.Method, v.Route
	if m, p, ok := strings.Cut(v.Route, " "); ok {
		method, path = m, p
	}
	return method, path
}

// dashVerbFlags holds one verb's parsed flag values.
type dashVerbFlags struct {
	configPath string
	yes        bool
	outPath    string
	data       string
	query      []string
	strs       map[string]*string
	ints       map[string]*int
	bools      map[string]*bool
	lists      map[string]*[]string
}

// dashUsage is a usage error a verb reports with exit code 2.
type dashUsage struct{ msg string }

func (e dashUsage) Error() string { return e.msg }

// usagef builds a dashUsage.
func usagef(format string, a ...any) error { return dashUsage{msg: fmt.Sprintf(format, a...)} }

// newDashVerbCmd builds one daemon-backed verb.
func newDashVerbCmd(v dashVerb) *cobra.Command {
	use := v.Path[strings.LastIndex(v.Path, " ")+1:]
	for _, a := range v.Args {
		use += " <" + strings.TrimSuffix(a, "...") + ">"
		if strings.HasSuffix(a, "...") {
			use += "..."
		}
	}
	fl := &dashVerbFlags{strs: map[string]*string{}, ints: map[string]*int{}, bools: map[string]*bool{}, lists: map[string]*[]string{}}
	method, route := v.routePath()
	cmd := &cobra.Command{
		Use:   use,
		Short: v.Short,
		Long: v.Short + ".\n\nCalls " + method + " " + route + " on the running daemon for this database,\n" +
			"the same route the dashboard page calls, and prints its JSON answer.\n\n" +
			dashExitCodesHelp,
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if v.Destructive && !fl.yes {
				return dashUsageError(cmd, "%s changes this machine; pass --yes to confirm (the page asks too)", v.Path)
			}
			path, body, err := v.buildRequest(cmd, args, fl)
			if err != nil {
				return dashUsageError(cmd, "%v", err)
			}
			resp, err := dashCall(cmd.Context(), fl.configPath, method, path, body)
			if err != nil {
				return dashCallFailed(cmd, err)
			}
			return dashPrint(cmd, resp, fl.outPath)
		},
	}
	v.addFlags(cmd, fl, method)
	return cmd
}

// addFlags registers the verb's flags.
func (v dashVerb) addFlags(cmd *cobra.Command, fl *dashVerbFlags, method string) {
	f := cmd.Flags()
	f.StringVar(&fl.configPath, "config", "", "Path to config.toml (defaults to ~/.observer/config.toml)")
	f.StringArrayVarP(&fl.query, "query", "q", nil, "extra query parameter key=value (repeatable), as the page sends")
	if method != http.MethodGet {
		f.StringVar(&fl.data, "data", "", "JSON body fields: an object, @file, or - for stdin (flags win)")
	}
	if v.Destructive {
		f.BoolVar(&fl.yes, "yes", false, "confirm the change")
	}
	if v.Download {
		f.StringVarP(&fl.outPath, "output", "o", "", "write the downloaded file here (else stdout)")
	}
	for _, x := range v.Fields {
		switch x.Kind {
		case "int":
			fl.ints[x.Flag] = f.Int(x.Flag, 0, x.Usage)
		case "bool":
			fl.bools[x.Flag] = f.Bool(x.Flag, false, x.Usage)
		case "strings":
			fl.lists[x.Flag] = f.StringSlice(x.Flag, nil, x.Usage)
		default:
			fl.strs[x.Flag] = f.String(x.Flag, "", x.Usage)
		}
	}
}

// buildRequest turns the arguments and flags into the request path (with
// its query) and, for a non-GET, the JSON body. A returned error is a usage
// error.
func (v dashVerb) buildRequest(cmd *cobra.Command, args []string, fl *dashVerbFlags) (string, []byte, error) {
	method, path := v.routePath()
	fields, path, err := v.argFields(args, path)
	if err != nil {
		return "", nil, err
	}
	// bodyGiven: the save's body came from --data or a field flag (a
	// positional argument names what is saved, never its content).
	bodyGiven := strings.TrimSpace(fl.data) != ""
	for _, x := range v.Fields {
		if !cmd.Flags().Changed(x.Flag) {
			continue
		}
		bodyGiven = true
		switch x.Kind {
		case "int":
			fields[x.JSON] = *fl.ints[x.Flag]
		case "bool":
			fields[x.JSON] = *fl.bools[x.Flag]
		case "strings":
			fields[x.JSON] = *fl.lists[x.Flag]
		default:
			fields[x.JSON] = *fl.strs[x.Flag]
		}
	}
	q := url.Values{}
	for _, kv := range fl.query {
		k, val, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return "", nil, usagef("--query wants key=value, got %q", kv)
		}
		q.Add(k, val)
	}
	var body []byte
	if method == http.MethodGet {
		addQueryFields(q, fields)
	} else {
		payload := map[string]any{}
		if strings.TrimSpace(fl.data) != "" {
			raw, err := readDashData(fl.data)
			if err != nil {
				return "", nil, usagef("--data: %v", err)
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				return "", nil, usagef("--data is not a JSON object: %v", err)
			}
		}
		for k, x := range fields {
			payload[k] = x
		}
		if v.NeedsBody && !bodyGiven {
			return "", nil, usagef("%s replaces what it saves: give the body with --data (or its flags)", v.Path)
		}
		body, _ = json.Marshal(payload) //nolint:errchkjson // strings, ints, bools and decoded JSON always encode
	}
	if enc := q.Encode(); enc != "" {
		path += "?" + enc
	}
	return path, body, nil
}

// argFields fills "{name}" path segments from the positional arguments and
// returns the rest as fields.
func (v dashVerb) argFields(args []string, path string) (map[string]any, string, error) {
	fields := map[string]any{}
	ai := 0
	for _, a := range v.Args {
		if name, ok := strings.CutSuffix(a, "..."); ok {
			if ai >= len(args) {
				return nil, "", usagef("%s needs at least one <%s>", v.Path, name)
			}
			fields[name] = args[ai:]
			ai = len(args)
			break
		}
		if ai >= len(args) {
			return nil, "", usagef("%s needs <%s>", v.Path, a)
		}
		val := strings.TrimSpace(args[ai])
		ai++
		if val == "" {
			return nil, "", usagef("<%s> is empty", a)
		}
		if strings.Contains(path, "{"+a+"}") {
			path = strings.ReplaceAll(path, "{"+a+"}", url.PathEscape(val))
		} else {
			fields[a] = val
		}
	}
	if ai < len(args) {
		return nil, "", usagef("%s takes %d argument(s), got %d", v.Path, ai, len(args))
	}
	return fields, path, nil
}

// addQueryFields adds fields to a GET's query in a stable order.
func addQueryFields(q url.Values, fields map[string]any) {
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if list, ok := fields[k].([]string); ok {
			for _, s := range list {
				q.Add(k, s)
			}
			continue
		}
		q.Set(k, fmt.Sprint(fields[k]))
	}
}

// readDashData reads a --data value: inline JSON, @file, or - (stdin).
func readDashData(v string) ([]byte, error) {
	switch {
	case v == "-":
		return io.ReadAll(io.LimitReader(os.Stdin, 16<<20))
	case strings.HasPrefix(v, "@"):
		return os.ReadFile(strings.TrimPrefix(v, "@")) //nolint:gosec // G703: the operator names their own body file on their own command line
	default:
		return []byte(v), nil
	}
}

// installDashVerbs adds every dashVerbs row to root, creating missing
// intermediate groups. A row whose full path already exists is a programming
// error (two verbs for one name): it panics, and TestDashVerbsInstall pins it.
func installDashVerbs(root *cobra.Command) {
	for _, v := range dashVerbs {
		parts := strings.Fields(v.Path)
		parent := root
		for _, p := range parts[:len(parts)-1] {
			next := dashChild(parent, p)
			if next == nil {
				next = &cobra.Command{Use: p, Short: "Dashboard " + p + " views and actions"}
				parent.AddCommand(next)
			}
			parent = next
		}
		if dashChild(parent, parts[len(parts)-1]) != nil {
			panic("dashverbs: verb already exists: " + v.Path)
		}
		parent.AddCommand(newDashVerbCmd(v))
	}
}

// dashChild finds parent's direct subcommand called name (or aliased to it).
func dashChild(parent *cobra.Command, name string) *cobra.Command {
	for _, c := range parent.Commands() {
		if c.Name() == name || c.HasAlias(name) {
			return c
		}
	}
	return nil
}

// newAPICmd is `observer api`: the generic caller of any dashboard route the
// web UI uses ("gh api" for the local dashboard), for a route whose named
// verb is still on the parity TODO list (the dashboardWebParity table) and for scripts. Same
// daemon, same route, same guards and permission as the page.
func newAPICmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "api",
		Short: "Call any local dashboard API route the web UI uses (JSON out)",
		Long: "Calls a route of the running daemon's dashboard for this database, exactly\n" +
			"as the web UI does, and prints its JSON answer.\n\n" +
			"  observer api get /api/status\n" +
			"  observer api post /api/config/reload\n" +
			"  observer api routes            # every route and its named CLI verb\n\n" +
			dashExitCodesHelp,
	}
	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		cmd.AddCommand(newAPIMethodCmd(m))
	}
	cmd.AddCommand(newAPIRoutesCmd())
	return cmd
}

// newAPIMethodCmd is `observer api <method> <path>`.
func newAPIMethodCmd(method string) *cobra.Command {
	var (
		configPath string
		data       string
		outPath    string
		yes        bool
	)
	cmd := &cobra.Command{
		Use:   strings.ToLower(method) + " <path>",
		Short: method + " a dashboard API route",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 || !strings.HasPrefix(args[0], "/api/") {
				return dashUsageError(cmd, "api %s takes one path starting with /api/", strings.ToLower(method))
			}
			if method == http.MethodDelete && !yes {
				return dashUsageError(cmd, "api delete changes this machine; pass --yes to confirm")
			}
			var body []byte
			if method != http.MethodGet {
				body = []byte("{}")
				if strings.TrimSpace(data) != "" {
					raw, err := readDashData(data)
					if err != nil {
						return dashUsageError(cmd, "--data: %v", err)
					}
					if !json.Valid(raw) {
						return dashUsageError(cmd, "--data is not valid JSON")
					}
					body = raw
				}
			}
			resp, err := dashCall(cmd.Context(), configPath, method, args[0], body)
			if err != nil {
				return dashCallFailed(cmd, err)
			}
			return dashPrint(cmd, resp, outPath)
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "Path to config.toml (defaults to ~/.observer/config.toml)")
	cmd.Flags().StringVarP(&outPath, "output", "o", "", "write a non-JSON answer (a download) to this file")
	if method != http.MethodGet {
		cmd.Flags().StringVar(&data, "data", "", "JSON body: inline, @file, or - for stdin (default {})")
	}
	if method == http.MethodDelete {
		cmd.Flags().BoolVar(&yes, "yes", false, "confirm the deletion")
	}
	return cmd
}

// newAPIRoutesCmd is `observer api routes`: the web/CLI parity table.
func newAPIRoutesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "routes",
		Short: "List every dashboard route the web UI uses and its CLI verb",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			type row struct {
				Route  string   `json:"route"`
				Verb   string   `json:"verb,omitempty"`
				Also   []string `json:"also,omitempty"`
				Exempt string   `json:"exempt,omitempty"`
				TODO   string   `json:"todo,omitempty"`
			}
			keys := make([]string, 0, len(dashboardWebParity))
			for k := range dashboardWebParity {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			rows := make([]row, 0, len(keys))
			for _, k := range keys {
				p := dashboardWebParity[k]
				r := row{Route: k, Exempt: p.Exempt, TODO: p.TODO}
				if p.Verb != "" {
					r.Verb = "observer " + p.Verb
				}
				for _, a := range p.Also {
					r.Also = append(r.Also, "observer "+a)
				}
				rows = append(rows, r)
			}
			w := cmd.OutOrStdout()
			if asJSON {
				enc := json.NewEncoder(w)
				enc.SetIndent("", "  ")
				return enc.Encode(rows)
			}
			for _, r := range rows {
				switch {
				case r.Verb != "":
					fmt.Fprintf(w, "%-55s %s\n", r.Route, strings.Join(append([]string{r.Verb}, r.Also...), " | "))
				case r.Exempt != "":
					fmt.Fprintf(w, "%-55s (browser only: %s)\n", r.Route, r.Exempt)
				default:
					fmt.Fprintf(w, "%-55s observer api ... (named verb TODO: %s)\n", r.Route, r.TODO)
				}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the table as JSON")
	return cmd
}

// the dashboardWebParity table is the web/CLI parity table of the LOCAL DASHBOARD (T10,
// 2026-12-06): every route the dashboard registers for the web UI (core
// routes, the ExtraRoutes of AI Apps, hosted and SandHold sandboxes, the SDK
// sandbox and telemetry) maps to exactly one of
//
//   - Verb: the `observer` verb that does the same thing with the same
//     permission (a named verb, or a dashVerbs verb that calls the route);
//   - Exempt: why the route has no CLI verb by design (the SPA shell, a
//     browser websocket or event stream, browser view state, an ingest or
//     runtime endpoint that apps, the SDK or an editor extension call);
//   - TODO: a page or action whose named verb is not built yet. It is
//     reachable today with the same permission through `observer api`; the
//     reason names the page. The list may only shrink:
//     TestDashboardWebCLIParity fails when it grows past webParityTODOMax.
//
// TestDashboardWebCLIParity (daemon_handoff_test.go) reads the routes from the
// real registration (dashboard.Server.RegisteredRoutes plus the ExtraRoute
// builders), so a new route without a row fails, and checks every Verb
// resolves in the real command tree. `observer api routes` prints this table.

// webParity is one row of the table.
type webParity struct {
	Verb string
	// Also names the other verbs that call the same route: an un-split
	// registration that serves the page's read (GET) and its save (POST) has
	// a verb for each, e.g. "guard policy show" (Verb) and "guard policy set".
	Also   []string
	Exempt string
	TODO   string
}

// names reports every verb the row names (Verb first, then Also).
func (p webParity) names() []string {
	if p.Verb == "" {
		return nil
	}
	return append([]string{p.Verb}, p.Also...)
}

// has reports whether verb is one of the row's verbs.
func (p webParity) has(verb string) bool {
	for _, v := range p.names() {
		if v == verb {
			return true
		}
	}
	return false
}

// webParityTODOMax is the ratchet on the TODO rows: lower it when a verb
// lands, never raise it (add the verb instead).
const webParityTODOMax = 0

// dashboardWebParity maps each registered dashboard route pattern to its CLI verb.
var dashboardWebParity = map[string]webParity{
	"/":                                                     {Exempt: "the SPA shell: the page itself, no data"},
	"/api/action/":                                          {Verb: "actions show"},
	"/api/actions":                                          {Verb: "actions list"},
	"/api/actions/day-counts":                               {Verb: "actions day-counts"},
	"/api/admin/antigravity-bridge.exe":                     {Exempt: "Windows bridge binary download for a cross-OS install; the CLI host already has `observer antigravity-cli`"},
	"/api/admin/restart":                                    {Verb: "service restart"},
	"/api/agent-config/common":                              {Verb: "agent-config common list"},
	"/api/agent-config/common/preview":                      {Verb: "agent-config common preview"},
	"/api/agent-config/common/save":                         {Verb: "agent-config common set"},
	"/api/agent-config/coverage":                            {Verb: "agent-config coverage"},
	"/api/agent-config/file":                                {Verb: "agent-config inspect"},
	"/api/agent-config/history":                             {Verb: "agent-config history"},
	"/api/agent-config/instructions":                        {Verb: "agent-config instructions"},
	"/api/agent-config/instructions/new-path":               {Verb: "agent-config instructions new-path"},
	"/api/agent-config/org":                                 {Verb: "agent-config org status"},
	"/api/agent-config/org/apply":                           {Verb: "agent-config org apply"},
	"/api/agent-config/preview":                             {Verb: "agent-config preview"},
	"/api/agent-config/save":                                {Verb: "agent-config set"},
	"/api/agent-config/tool":                                {Verb: "agent-config inspect"},
	"/api/agent-config/tools":                               {Verb: "agent-config inspect"},
	"/api/analysis/cache-savings-trend":                     {Verb: "analysis cache-savings-trend"},
	"/api/analysis/cost-by-dow-hour":                        {Verb: "analysis cost-by-dow-hour"},
	"/api/analysis/cost-by-hour":                            {Verb: "analysis cost-by-hour"},
	"/api/analysis/headline":                                {Verb: "analysis headline"},
	"/api/analysis/movers":                                  {Verb: "analysis movers"},
	"/api/analysis/routing-suggestions":                     {Verb: "analysis routing-suggestions"},
	"/api/analysis/top-sessions":                            {Verb: "analysis top-sessions"},
	"/api/analysis/trend":                                   {Verb: "analysis trend"},
	"/api/announcements":                                    {Verb: "announcements"},
	"/api/apps/disable":                                     {Verb: "apps off"},
	"/api/apps/enable":                                      {Verb: "apps on"},
	"/api/apps/lanes":                                       {Verb: "apps lane list"},
	"/api/apps/lanes/":                                      {Verb: "apps lane remove"},
	"/api/apps/status":                                      {Verb: "apps status"},
	"/api/arena/models":                                     {Verb: "arena models"},
	"/api/arena/runs":                                       {Verb: "arena runs"},
	"/api/arena/runs/{id}":                                  {Verb: "arena show"},
	"/api/arena/runs/{id}/action/{cid}":                     {Verb: "arena candidate"},
	"/api/arena/runs/{id}/diff/{cid}":                       {Verb: "arena diff"},
	"/api/attach/sessions":                                  {Verb: "terminals attachable"},
	"/api/backfill/jobs":                                    {Verb: "backfill jobs"},
	"/api/backfill/jobs/":                                   {Verb: "backfill job"},
	"/api/backfill/run":                                     {Verb: "backfill"},
	"/api/backfill/status":                                  {Verb: "backfill status"},
	"/api/benchmarks":                                       {Verb: "benchmark list"},
	"/api/benchmarks/":                                      {Verb: "benchmark report"},
	"/api/benchmarks/delete":                                {Verb: "benchmark delete"},
	"/api/benchmarks/run":                                   {Verb: "benchmark run"},
	"/api/briefing":                                         {Verb: "briefing show"},
	"/api/briefing/actions":                                 {Verb: "briefing actions"},
	"/api/briefing/ask":                                     {Verb: "briefing ask"},
	"/api/briefing/ask-past":                                {Verb: "briefing ask-past"},
	"/api/briefing/coaching":                                {Verb: "briefing coaching"},
	"/api/briefing/cta/apply":                               {Verb: "briefing apply"},
	"/api/briefing/cta/ledger":                              {Verb: "briefing ledger"},
	"/api/briefing/cta/plan":                                {Verb: "briefing plan"},
	"/api/briefing/cta/resume":                              {Verb: "briefing resume"},
	"/api/briefing/cta/revert":                              {Verb: "briefing revert"},
	"/api/briefing/cta/suspend":                             {Verb: "briefing suspend"},
	"/api/briefing/diagnose":                                {Verb: "briefing diagnose"},
	"/api/briefing/justify":                                 {Verb: "briefing justify"},
	"/api/briefing/opportunities":                           {Verb: "briefing opportunities"},
	"/api/briefing/session/":                                {Verb: "briefing session"},
	"/api/briefing/suspensions":                             {Verb: "briefing suspensions"},
	"/api/briefing/triage":                                  {Verb: "briefing triage"},
	"/api/browser/sites":                                    {Verb: "browser health"},
	"/api/budget":                                           {Verb: "budget show"},
	"/api/budget/status":                                    {Verb: "budget status"},
	"/api/budget/status/stream":                             {Exempt: "server-sent event stream that refreshes the header live; `observer budget status` reads the same snapshot"},
	"/api/cache/entry-states":                               {Verb: "cache entry-states"},
	"/api/cache/events":                                     {Verb: "cache events"},
	"/api/cache/health":                                     {Verb: "cache-health"},
	"/api/cache/overview":                                   {Verb: "cache overview"},
	"/api/cache/status":                                     {Verb: "cache-status"},
	"/api/cache/timeseries":                                 {Verb: "cache timeseries"},
	"/api/cloud-agents":                                     {Verb: "cloud-agents status"},
	"/api/cloud-agents/accounts/":                           {Verb: "cloud-agents choose-user"},
	"/api/cloud-agents/connect":                             {Verb: "cloud-agents connect"},
	"/api/cloud-agents/sync":                                {Verb: "cloud-agents sync"},
	"/api/cloud-agents/test":                                {Verb: "cloud-agents test"},
	"/api/cloud-session/ingest":                             {Exempt: "machine ingest endpoint the cloud-session worker posts to, not a page"},
	"/api/cloud-session/tokens":                             {Verb: "cloud-session token list"},
	"/api/cloud-session/tokens/":                            {Verb: "cloud-session token revoke"},
	"/api/cloud/consent":                                    {Verb: "cloud consent list"},
	"/api/cloud/consent/grant":                              {Verb: "cloud consent grant"},
	"/api/cloud/consent/grants":                             {Verb: "cloud consent list"},
	"/api/cloud/consent/revoke":                             {Verb: "cloud consent revoke"},
	"/api/cloud/delete-account":                             {Verb: "cloud delete-account"},
	"/api/cloud/digests":                                    {Verb: "cloud digests"},
	"/api/cloud/disable":                                    {Verb: "cloud disable"},
	"/api/cloud/enable":                                     {Verb: "cloud enable"},
	"/api/cloud/events":                                     {Verb: "cloud events"},
	"/api/cloud/ledger":                                     {Verb: "cloud ledger"},
	"/api/cloud/login":                                      {Verb: "cloud login"},
	"/api/cloud/login/state":                                {Verb: "cloud status"},
	"/api/cloud/logout":                                     {Verb: "cloud logout"},
	"/api/cloud/preview":                                    {Verb: "cloud preview"},
	"/api/cloud/relay":                                      {Verb: "cloud relay status"},
	"/api/cloud/relay/disable":                              {Verb: "cloud relay disable"},
	"/api/cloud/relay/enable":                               {Verb: "cloud relay enable"},
	"/api/cloud/relay/pull":                                 {Verb: "cloud relay pull"},
	"/api/cloud/session/":                                   {Verb: "cloud session"},
	"/api/cloud/status":                                     {Verb: "cloud status"},
	"/api/cloud/sync":                                       {Verb: "cloud sync"},
	"/api/cloud/sync/state":                                 {Verb: "cloud status"},
	"/api/codex/support":                                    {Verb: "codex-support"},
	"/api/compaction/events":                                {Verb: "compaction events"},
	"/api/components":                                       {Verb: "components list"},
	"/api/components/apply":                                 {Verb: "components select"},
	"/api/components/preview":                               {Verb: "components preview"},
	"/api/components/purge/execute":                         {Verb: "components purge"},
	"/api/components/purge/preview":                         {Verb: "components purge-preview"},
	"/api/components/sbom":                                  {Verb: "components artifacts"},
	"/api/components/state":                                 {Verb: "components status"},
	"/api/components/teardown":                              {Verb: "components teardown"},
	"/api/compression/by-model":                             {Verb: "compression by-model"},
	"/api/compression/events":                               {Verb: "compression events"},
	"/api/compression/retrieval":                            {Verb: "compression retrieval"},
	"/api/compression/rolling-cost":                         {Verb: "compression rolling-cost"},
	"/api/compression/timeseries":                           {Verb: "compression timeseries"},
	"/api/config":                                           {Verb: "config list"},
	"/api/config/adopt-defaults":                            {Verb: "config adopt-defaults"},
	"/api/config/backup":                                    {Verb: "config backup show", Also: []string{"config backup restore"}},
	"/api/config/keys":                                      {Verb: "config get"},
	"/api/config/llm/key/":                                  {Verb: "llm add"},
	"/api/config/llm/test/":                                 {Verb: "llm status"},
	"/api/config/pricing":                                   {Verb: "pricing status"},
	"/api/config/pricing/defaults":                          {Verb: "config pricing-defaults"},
	"/api/config/profile-assignments":                       {Verb: "profile assign"},
	"/api/config/profiles":                                  {Verb: "profile list"},
	"/api/config/profiles/":                                 {Verb: "profile show"},
	"/api/config/project-profiles":                          {Verb: "profile assign"},
	"/api/config/proposals":                                 {Verb: "config proposals"},
	"/api/config/proposals/":                                {Verb: "config proposals approve"},
	"/api/config/reload":                                    {Verb: "config reload"},
	"/api/config/schema":                                    {Verb: "config schema"},
	"/api/config/section/":                                  {Verb: "config set"},
	"/api/connect/cancel":                                   {Verb: "connect"},
	"/api/connect/progress":                                 {Verb: "connect"},
	"/api/connect/start":                                    {Verb: "connect"},
	"/api/connect/status":                                   {Verb: "connect"},
	"/api/cost":                                             {Verb: "cost"},
	"/api/cost-display":                                     {Verb: "cost display"},
	"/api/cowork/reconcile":                                 {Verb: "cowork reconcile"},
	"/api/delivery/links":                                   {Verb: "delivery status"},
	"/api/delivery/links/{id}":                              {Verb: "delivery disconnect"},
	"/api/delivery/links/{id}/test":                         {Verb: "delivery test"},
	"/api/delivery/mirrors":                                 {Verb: "delivery mirrors list"},
	"/api/delivery/mirrors/{id}":                            {Verb: "delivery mirrors delete"},
	"/api/demo":                                             {Exempt: "demo-data mode of the browser walkthrough (sample data for a screen tour, nothing on this machine)"},
	"/api/demo/start":                                       {Exempt: "demo-data mode of the browser walkthrough"},
	"/api/demo/stop":                                        {Exempt: "demo-data mode of the browser walkthrough"},
	"/api/discover":                                         {Verb: "discover"},
	"/api/enrolment/enrol":                                  {Verb: "connect"},
	"/api/enrolment/grant":                                  {Verb: "org grant show"},
	"/api/enrolment/grant-decision":                         {Verb: "org grant decide"},
	"/api/enrolment/idp/poll":                               {Verb: "connect"},
	"/api/enrolment/idp/start":                              {Verb: "connect"},
	"/api/enrolment/invite":                                 {Verb: "connect"},
	"/api/enrolment/last-payload":                           {Verb: "org preview"},
	"/api/enrolment/leave":                                  {Verb: "disconnect"},
	"/api/enrolment/manage":                                 {Verb: "org status"},
	"/api/enrolment/policy-families":                        {Verb: "org policy list"},
	"/api/enrolment/policy-families/decide":                 {Verb: "org policy accept"},
	"/api/enrolment/probe":                                  {Verb: "org probe"},
	"/api/enrolment/push-now":                               {Verb: "org push-now"},
	"/api/enrolment/resync":                                 {Verb: "org resync"},
	"/api/enrolment/share-history":                          {Verb: "org push-status"},
	"/api/enrolment/status":                                 {Verb: "org status"},
	"/api/enrolment/unenroll":                               {Verb: "unenroll"},
	"/api/evidence/matrix":                                  {Verb: "evidence matrix"},
	"/api/evidence/summary":                                 {Verb: "evidence summary"},
	"/api/evidence/timeseries":                              {Verb: "evidence timeseries"},
	"/api/experiments":                                      {Verb: "experiment list"},
	"/api/experiments/report":                               {Verb: "experiment report"},
	"/api/experiments/stop":                                 {Verb: "experiment stop"},
	"/api/export.xlsx":                                      {Verb: "export-xlsx"},
	"/api/file/state":                                       {Verb: "file state"},
	"/api/firstrun":                                         {Exempt: "first-run walkthrough state of the browser page (which cards were shown)"},
	"/api/firstrun/glance":                                  {Verb: "status"},
	"/api/firstrun/seen":                                    {Exempt: "first-run walkthrough state of the browser page"},
	"/api/governance":                                       {Verb: "governance show"},
	"/api/guard/approvals":                                  {Verb: "guard approvals"},
	"/api/guard/approvals/":                                 {Verb: "guard approve"},
	"/api/guard/budget":                                     {Verb: "guard budget"},
	"/api/guard/cloud":                                      {Verb: "guard cloud show", Also: []string{"guard cloud set"}},
	"/api/guard/conformance":                                {Verb: "guard conformance"},
	"/api/guard/events":                                     {Verb: "guard events"},
	"/api/guard/evidence":                                   {Verb: "guard export"},
	"/api/guard/evidence/download":                          {Verb: "guard evidence"},
	"/api/guard/hook-coverage":                              {Verb: "guard hook-coverage"},
	"/api/guard/hook-doctor":                                {Verb: "doctor"},
	"/api/guard/hook-probe":                                 {Verb: "guard hook-probe"},
	"/api/guard/jobs/chain":                                 {Verb: "guard verify-audit"},
	"/api/guard/jobs/mcp":                                   {Verb: "guard mcp scan"},
	"/api/guard/jobs/policy":                                {Verb: "guard compile"},
	"/api/guard/mcp":                                        {Verb: "guard mcp list"},
	"/api/guard/mcp/approve":                                {Verb: "guard mcp approve"},
	"/api/guard/mcp/reputation":                             {Verb: "guard mcp reputation"},
	"/api/guard/policy":                                     {Verb: "guard policy show", Also: []string{"guard policy set"}},
	"/api/guard/policy/backup":                              {Verb: "guard policy backup show", Also: []string{"guard policy backup restore"}},
	"/api/guard/policy/lint":                                {Verb: "guard lint"},
	"/api/guard/policy/project":                             {Verb: "guard policy set-project"},
	"/api/guard/prompt/allow/":                              {Verb: "guard prompt allow"},
	"/api/guard/prompt/clear":                               {Verb: "guard prompt clear"},
	"/api/guard/prompt/detectors":                           {Verb: "guard prompt detectors"},
	"/api/guard/prompt/events":                              {Verb: "guard prompt events"},
	"/api/guard/prompt/judge":                               {Verb: "guard prompt judge"},
	"/api/guard/prompt/probe":                               {Verb: "guard prompt probe"},
	"/api/guard/prompt/status":                              {Verb: "guard prompt status"},
	"/api/guard/recipes":                                    {Verb: "guard recipe list"},
	"/api/guard/recipes/apply":                              {Verb: "guard recipe apply"},
	"/api/guard/recipes/preview":                            {Verb: "guard recipe show"},
	"/api/guard/recipes/remove":                             {Verb: "guard recipe remove"},
	"/api/guard/recipes/show":                               {Verb: "guard recipe show"},
	"/api/guard/recipes/user":                               {Verb: "guard recipe save"},
	"/api/guard/recipes/user/delete":                        {Verb: "guard recipe delete"},
	"/api/guard/rules":                                      {Verb: "guard rules"},
	"/api/guard/simulate":                                   {Verb: "guard simulate"},
	"/api/guard/summary":                                    {Verb: "guard status"},
	"/api/guard/test":                                       {Verb: "guard test"},
	"/api/health/doctor":                                    {Verb: "doctor"},
	"/api/health/doctor/tool":                               {Verb: "doctor"},
	"/api/health/failures":                                  {Verb: "health failures"},
	"/api/health/update-terminal":                           {Verb: "update terminal show", Also: []string{"update terminal open"}},
	"/api/health/watcher":                                   {Verb: "status"},
	"/api/instances":                                        {Verb: "instances list"},
	"/api/instances/":                                       {Verb: "instances connect", Also: []string{"instances disconnect", "instances test"}},
	"/api/intel/accept":                                     {Verb: "intel accept"},
	"/api/intel/digests":                                    {Verb: "intel digests"},
	"/api/intel/enrich":                                     {Verb: "intel enrich"},
	"/api/intel/ledger":                                     {Verb: "intel ledger"},
	"/api/intel/preview":                                    {Verb: "intel preview"},
	"/api/intel/session/":                                   {Verb: "intel results"},
	"/api/intel/status":                                     {Verb: "intel status"},
	"/api/intel/withdraw":                                   {Verb: "intel disable"},
	"/api/jobs":                                             {Verb: "jobs list"},
	"/api/jobs/":                                            {Verb: "jobs show"},
	"/api/jobs/calibration":                                 {Verb: "obs admission calibrate"},
	"/api/jobs/doctor-integrity":                            {Verb: "doctor"},
	"/api/jobs/doctor-integrity/cancel":                     {Verb: "jobs cancel doctor-integrity"},
	"/api/jobs/mcp-doctor":                                  {Verb: "mcp doctor"},
	"/api/jobs/mcp-relay-disable":                           {Verb: "mcp-relay disable"},
	"/api/jobs/mcp-relay-enable":                            {Verb: "mcp-relay enable"},
	"/api/jobs/mcp-unwrap":                                  {Verb: "mcp unwrap"},
	"/api/jobs/mcp-wrap":                                    {Verb: "mcp wrap"},
	"/api/jobs/patterns":                                    {Verb: "patterns"},
	"/api/jobs/pricing-sync":                                {Verb: "pricing sync"},
	"/api/jobs/reclaim-cleanup":                             {Verb: "archive reclaim-cleanup"},
	"/api/jobs/reclaim-cleanup/cancel":                      {Verb: "jobs cancel reclaim-cleanup"},
	"/api/jobs/score":                                       {Verb: "score"},
	"/api/jobs/summarize":                                   {Verb: "summarize"},
	"/api/launch/":                                          {Verb: "launch"},
	"/api/launch/tool-paths":                                {Verb: "terminals tool-paths list", Also: []string{"terminals tool-paths set"}},
	"/api/license/usage":                                    {Verb: "license usage"},
	"/api/live":                                             {Verb: "tail"},
	"/api/loc/editor-change":                                {Exempt: "ingest endpoint the VS Code extension posts saves to, not a page"},
	"/api/loc/summary":                                      {Verb: "loc show"},
	"/api/mcp-access/status":                                {Verb: "mcp status"},
	"/api/mcp/value":                                        {Verb: "mcp value"},
	"/api/me/aggregate-share":                               {Verb: "aggregate status"},
	"/api/me/credentials":                                   {Verb: "me credentials"},
	"/api/me/machine":                                       {Verb: "me machine"},
	"/api/me/tool-accounts":                                 {Verb: "me tool-accounts"},
	"/api/messages":                                         {Verb: "messages list"},
	"/api/messages/":                                        {Verb: "messages show"},
	"/api/models":                                           {Verb: "models"},
	"/api/notifications":                                    {Verb: "notifications list"},
	"/api/notifications/state":                              {Verb: "notifications set"},
	"/api/own-agents":                                       {Verb: "own-agents list"},
	"/api/patterns":                                         {Verb: "patterns"},
	"/api/patterns/timeseries":                              {Verb: "patterns timeseries"},
	"/api/plans":                                            {Verb: "plans status"},
	"/api/plans/accounts":                                   {Verb: "plans add"},
	"/api/plans/accounts/":                                  {Verb: "plans remove"},
	"/api/plans/optin":                                      {Verb: "plans optin"},
	"/api/plans/probe":                                      {Verb: "plans probe"},
	"/api/plans/statusline":                                 {Verb: "statusline"},
	"/api/privacy/scrub-test":                               {Verb: "privacy"},
	"/api/process/capture/estimate":                         {Verb: "process capture estimate"},
	"/api/process/enable-capture":                           {Verb: "process capture enable"},
	"/api/process/etw/register":                             {Verb: "process etw register"},
	"/api/process/etw/status":                               {Verb: "process etw status"},
	"/api/process/findings":                                 {Verb: "process findings"},
	"/api/process/network/":                                 {Verb: "process network show"},
	"/api/project/{id}":                                     {Verb: "project"},
	"/api/project/{id}/cloud":                               {Verb: "projects cloud"},
	"/api/project/{id}/commit-scan":                         {Verb: "projects commit-scan"},
	"/api/project/{id}/commits":                             {Verb: "projects commits"},
	"/api/project/{id}/cost":                                {Verb: "projects cost"},
	"/api/project/{id}/delivery":                            {Verb: "delivery project"},
	"/api/project/{id}/delivery/check":                      {Verb: "delivery check"},
	"/api/project/{id}/delivery/settings":                   {Verb: "delivery project"},
	"/api/project/{id}/prompts":                             {Verb: "projects prompts"},
	"/api/project/{id}/prompts/{action_id}/grade":           {Verb: "projects grade"},
	"/api/project/{id}/quality":                             {Verb: "projects quality"},
	"/api/project/{id}/skills":                              {Verb: "projects skills"},
	"/api/projects":                                         {Verb: "projects list"},
	"/api/projects/guidance":                                {Verb: "guidance list"},
	"/api/projects/guidance/file":                           {Verb: "guidance list"},
	"/api/projects/guidance/summary":                        {Verb: "guidance"},
	"/api/prune/run":                                        {Verb: "prune"},
	"/api/remote/add-device":                                {Verb: "remote add-device"},
	"/api/remote/allow-remote-takeover":                     {Verb: "remote allow-takeover"},
	"/api/remote/allow-terminal":                            {Verb: "remote allow-terminal"},
	"/api/remote/allow-terminal-view":                       {Verb: "remote allow-terminal-view"},
	"/api/remote/approve-execute":                           {Verb: "remote approve-execute"},
	"/api/remote/audit":                                     {Verb: "remote audit"},
	"/api/remote/config":                                    {Verb: "remote status"},
	"/api/remote/disable":                                   {Verb: "remote disable"},
	"/api/remote/enable":                                    {Verb: "remote enable"},
	"/api/remote/rotate":                                    {Verb: "remote rotate"},
	"/api/remote/selfcheck":                                 {Verb: "remote selfcheck"},
	"/api/remote/sessions":                                  {Verb: "remote sessions list"},
	"/api/remote/sessions/":                                 {Verb: "remote sessions revoke"},
	"/api/remote/sessions/revoke-all":                       {Verb: "remote sessions revoke-all"},
	"/api/remote/standing-revoke-on-takeover":               {Verb: "remote revoke-standing-on-takeover"},
	"/api/remote/standing-terminal":                         {Verb: "remote standing-terminal status"},
	"/api/remote/standing-terminal/mint":                    {Verb: "remote standing-terminal mint"},
	"/api/remote/standing-terminal/revoke":                  {Verb: "remote standing-terminal revoke"},
	"/api/remote/tailscale/install":                         {Verb: "remote tailscale install"},
	"/api/remote/tailscale/login":                           {Verb: "remote tailscale login"},
	"/api/remote/tailscale/operator-grant":                  {Verb: "remote tailscale operator-grant"},
	"/api/remote/tailscale/serve":                           {Verb: "remote tailscale serve"},
	"/api/remote/tailscale/status":                          {Verb: "remote tailscale status"},
	"/api/report/monthly":                                   {Verb: "report"},
	"/api/reports/cache":                                    {Verb: "report cache"},
	"/api/reports/errors":                                   {Verb: "report errors"},
	"/api/reports/latency":                                  {Verb: "report latency"},
	"/api/reprice/apply":                                    {Verb: "reprice"},
	"/api/reprice/plan":                                     {Verb: "reprice"},
	"/api/reprice/revert":                                   {Verb: "reprice"},
	"/api/reprice/status":                                   {Verb: "reprice"},
	"/api/requests":                                         {Verb: "requests"},
	"/api/requests/":                                        {Verb: "request cancel"},
	"/api/routing/apply":                                    {Verb: "routing apply"},
	"/api/routing/apply/ledger":                             {Verb: "routing ledger"},
	"/api/routing/apply/revert":                             {Verb: "routing revert"},
	"/api/routing/decisions":                                {Verb: "routing explain"},
	"/api/routing/health":                                   {Verb: "routing health"},
	"/api/routing/policy":                                   {Verb: "routing export"},
	"/api/routing/policy/lint":                              {Verb: "routing lint"},
	"/api/routing/savings":                                  {Verb: "routing savings"},
	"/api/routing/shadow":                                   {Verb: "routing shadow"},
	"/api/routing/simulate":                                 {Verb: "routing simulate"},
	"/api/routing/status":                                   {Verb: "routing status"},
	"/api/routing/tiers":                                    {Verb: "routing tiers"},
	"/api/sandbox/refusals":                                 {Verb: "sandbox refusals"},
	"/api/sandbox/refusals/allow":                           {Verb: "sandbox refusal-offers", Also: []string{"sandbox refusal-allow"}},
	"/api/scan/run":                                         {Verb: "scan"},
	"/api/sdk/credential":                                   {Verb: "sdk status"},
	"/api/sdk/credential/key":                               {Verb: "sdk use-key"},
	"/api/sdk/destination":                                  {Verb: "sdk status"},
	"/api/sdk/receiver":                                     {Verb: "sdk receiver"},
	"/api/search":                                           {Verb: "search"},
	"/api/security/artifacts":                               {Verb: "security scan artifacts list"},
	"/api/security/assessments":                             {Verb: "security assess box"},
	"/api/security/assessments/box-profiles":                {Verb: "security assess box profiles"},
	"/api/security/assessments/cancel":                      {Verb: "security assess cancel"},
	"/api/security/assessments/delete-data":                 {Verb: "security assess delete-data"},
	"/api/security/assessments/export":                      {Verb: "security assess export"},
	"/api/security/assessments/fix":                         {Verb: "security assess fix-plan", Also: []string{"security assess fix"}},
	"/api/security/assessments/import":                      {Verb: "security assess import"},
	"/api/security/assessments/launch":                      {Verb: "security assess box"},
	"/api/security/assessments/model":                       {Verb: "security assess model"},
	"/api/security/assessments/plan":                        {Verb: "security assess box"},
	"/api/security/assessments/report":                      {Verb: "security assess box"},
	"/api/security/assessments/request":                     {Verb: "security assess request"},
	"/api/security/assessments/stop":                        {Verb: "security assess stop"},
	"/api/security/assessments/validate":                    {Verb: "security assess validate"},
	"/api/security/baseline":                                {Verb: "security baseline"},
	"/api/security/code/install":                            {Verb: "security code install"},
	"/api/security/coverage":                                {Verb: "security coverage"},
	"/api/security/dast":                                    {Verb: "security dast candidates"},
	"/api/security/dast/accept":                             {Verb: "security dast accept"},
	"/api/security/dast/run":                                {Verb: "security dast run"},
	"/api/security/deps":                                    {Verb: "security deps status"},
	"/api/security/editor":                                  {Verb: "security editor"},
	"/api/security/exceptions":                              {Verb: "security exception list"},
	"/api/security/exceptions/revoke":                       {Verb: "security exception revoke"},
	"/api/security/findings":                                {Verb: "security findings"},
	"/api/security/findings/facets":                         {Verb: "security finding-facets"},
	"/api/security/findings/groups":                         {Verb: "security finding-groups"},
	"/api/security/findings/{id}":                           {Verb: "security explain"},
	"/api/security/findings/{id}/explain":                   {Verb: "security explain"},
	"/api/security/fix/attempts":                            {Verb: "security fix attempts"},
	"/api/security/fix/launch":                              {Verb: "security fix launch"},
	"/api/security/fix/plan":                                {Verb: "security fix plan"},
	"/api/security/githooks":                                {Verb: "security githooks status"},
	"/api/security/iac/install":                             {Verb: "security iac install"},
	"/api/security/import-sarif":                            {Verb: "security import-sarif"},
	"/api/security/lookup":                                  {Verb: "security lookup status"},
	"/api/security/org-notice":                              {Verb: "security org-notice"},
	"/api/security/provenance":                              {Verb: "security provenance status"},
	"/api/security/reach/go-source":                         {Verb: "security scan reach status"},
	"/api/security/reach/go-source/run":                     {Verb: "security scan reach run"},
	"/api/security/sbom":                                    {Verb: "security sbom"},
	"/api/security/scan":                                    {Verb: "security scan"},
	"/api/security/scan-history":                            {Verb: "security scan history"},
	"/api/security/scanners":                                {Verb: "security scanners list"},
	"/api/security/scanners/custom":                         {Verb: "security scanners import"},
	"/api/security/scanners/custom/":                        {Verb: "security scanners remove"},
	"/api/security/scanners/db":                             {Verb: "security scan db"},
	"/api/security/scanners/trivydb":                        {Verb: "security scan trivy-db"},
	"/api/security/status":                                  {Verb: "security status"},
	"/api/security/trust":                                   {Verb: "security trust list"},
	"/api/session/":                                         {Verb: "session show", Also: []string{"session messages", "session cache", "session cache-forecast", "session loc", "session commits", "session delivery", "session processes", "session process-summary", "session metrics", "session network", "session subagents", "session guard", "session mcp-calls", "session raw-events", "session handoff-estimate", "session handoff", "session launch", "session resume", "session predict", "session tasks", "session org-intel", "session tags", "session tag", "session quality", "session score", "session verbosity"}},
	"/api/sessions":                                         {Verb: "sessions"},
	"/api/sessions/calendar":                                {Verb: "sessions calendar"},
	"/api/sessions/tags":                                    {Verb: "tags list"},
	"/api/sessions/tags/manage":                             {Verb: "tags rename"},
	"/api/setup/agent/launch":                               {Verb: "setup launch"},
	"/api/setup/agent/plan":                                 {Verb: "setup launch"},
	"/api/setup/browser":                                    {Verb: "setup browser status", Also: []string{"setup browser install"}},
	"/api/setup/claude":                                     {Verb: "init"},
	"/api/setup/codex":                                      {Verb: "init"},
	"/api/setup/codex-hooks":                                {Verb: "init"},
	"/api/setup/hooks":                                      {Verb: "init"},
	"/api/setup/login-start":                                {Verb: "setup login-start status", Also: []string{"setup login-start set"}},
	"/api/setup/mcp":                                        {Verb: "init"},
	"/api/setup/statusline":                                 {Verb: "init"},
	"/api/setup/telemetry":                                  {Verb: "telemetry consent"},
	"/api/setup/windows-homes":                              {Verb: "setup windows-homes list"},
	"/api/setup/windows-homes/apply":                        {Verb: "setup windows-homes apply"},
	"/api/shell-wrap/apply":                                 {Verb: "shell-wrap enable"},
	"/api/shell-wrap/disable":                               {Verb: "shell-wrap disable"},
	"/api/shell-wrap/status":                                {Verb: "shell-wrap status"},
	"/api/status":                                           {Verb: "status"},
	"/api/status/scoped":                                    {Verb: "status scoped"},
	"/api/statusline":                                       {Verb: "statusline"},
	"/api/storage":                                          {Verb: "db stats"},
	"/api/storage/backup":                                   {Verb: "db backup"},
	"/api/storage/vacuum":                                   {Verb: "db vacuum"},
	"/api/suggest":                                          {Verb: "suggest"},
	"/api/suggest/write":                                    {Verb: "suggest write"},
	"/api/suggestions":                                      {Verb: "suggestions list"},
	"/api/suggestions/state":                                {Verb: "suggestions set"},
	"/api/tags/definitions":                                 {Verb: "tags list"},
	"/api/tasks":                                            {Verb: "tasks"},
	"/api/telemetry/notice":                                 {Verb: "telemetry show"},
	"/api/terminal/":                                        {Verb: "terminals status"},
	"/api/terminal/first-launch":                            {Verb: "terminals first-launch show", Also: []string{"terminals first-launch consent"}},
	"/api/terminal/install":                                 {Verb: "setup install"},
	"/api/terminal/installs":                                {Verb: "terminals installs list"},
	"/api/terminal/installs/forget":                         {Verb: "terminals installs forget"},
	"/api/terminal/launch":                                  {Verb: "launch"},
	"/api/terminal/launch/models":                           {Verb: "terminals models"},
	"/api/terminal/launch/preflight":                        {Verb: "setup preflight"},
	"/api/terminal/limits":                                  {Verb: "terminals limits set"},
	"/api/terminal/pending":                                 {Verb: "terminals ls"},
	"/api/terminal/pending/":                                {Verb: "terminals confirm"},
	"/api/terminal/policy":                                  {Verb: "terminals policy show", Also: []string{"terminals policy set"}},
	"/api/terminal/project-policy":                          {Verb: "terminals project-policy"},
	"/api/terminal/project/":                                {Verb: "terminals project show", Also: []string{"terminals project files", "terminals project file", "terminals project git"}},
	"/api/terminal/runs":                                    {Verb: "terminals ls"},
	"/api/terminal/sandbox":                                 {Verb: "sandbox status"},
	"/api/terminal/sandbox/config":                          {Verb: "sandbox config show", Also: []string{"sandbox config set"}},
	"/api/terminal/sandbox/install-versions":                {Verb: "sandbox install-versions"},
	"/api/terminal/sandbox/ptrace-seize":                    {Verb: "sandbox strace show", Also: []string{"sandbox strace set"}},
	"/api/terminal/sandbox/readopt/attach":                  {Verb: "sandbox readopt"},
	"/api/terminal/sandbox/runs":                            {Verb: "sandbox runs"},
	"/api/terminal/sandbox/setup":                           {Verb: "sandbox setup status"},
	"/api/terminal/sandbox/setup/":                          {Verb: "sandbox setup run"},
	"/api/terminal/session/":                                {Verb: "terminals show"},
	"/api/terminal/sessions":                                {Verb: "terminals ls"},
	"/api/terminal/ssh":                                     {Verb: "ssh"},
	"/api/terminal/ssh/profiles":                            {Verb: "terminals ssh-profiles list", Also: []string{"terminals ssh-profiles set"}},
	"/api/terminal/ssh/profiles/test":                       {Verb: "terminals ssh-profiles test"},
	"/api/terminal/uninstall":                               {Verb: "setup uninstall"},
	"/api/terminal/workspace-layout":                        {Exempt: "browser terminal pane layout (per-browser view state)"},
	"/api/terminal/workspace-layout/save":                   {Exempt: "browser terminal pane layout (per-browser view state)"},
	"/api/timeseries/actions":                               {Verb: "timeseries actions"},
	"/api/timeseries/cost":                                  {Verb: "chart spend"},
	"/api/timeseries/tokens-by-model":                       {Verb: "chart models"},
	"/api/tools":                                            {Verb: "adapters"},
	"/api/tools/breakdown":                                  {Verb: "tools breakdown"},
	"/api/tools/launch":                                     {Verb: "launch"},
	"/api/tools/status":                                     {Verb: "adapters"},
	"/api/update/apply":                                     {Verb: "update apply"},
	"/api/update/auto-apply":                                {Verb: "update auto-apply show", Also: []string{"update auto-apply set"}},
	"/api/update/extension-version":                         {Verb: "update extension-version"},
	"/api/update/history":                                   {Verb: "update history"},
	"/api/update/status":                                    {Verb: "update status"},
	"/api/verbosity/aggregate":                              {Verb: "verbosity"},
	"/api/workspace/default":                                {Verb: "workspaces ls"},
	"/ws/launch/":                                           {Exempt: "browser terminal websocket (PTY bridge); a CLI launch runs in the caller's own terminal (`observer launch`, `observer <tool>`)"},
	"/ws/terminal/status":                                   {Exempt: "websocket push of run status to the open page; `observer terminals ls`/`wait` read the same state"},
	"DELETE /api/sdk/apps/{id}":                             {Verb: "sdk apps rm"},
	"DELETE /api/sdk/sandbox/boxes/{id}":                    {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"DELETE /api/terminal/sandbox/sandhold/profiles/{name}": {Verb: "sandbox profiles rm"},
	"GET /api/sdk/apps":                                     {Verb: "sdk apps list"},
	"GET /api/sdk/sandbox/boxes/{id}/files":                 {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"GET /api/sdk/sandbox/status":                           {Verb: "sdk status"},
	"GET /api/telemetry/link":                               {Verb: "telemetry link"},
	"GET /api/telemetry/settings":                           {Verb: "telemetry show"},
	"GET /api/terminal/sandbox/credentials":                 {Verb: "sandbox credentials list"},
	"GET /api/terminal/sandbox/hosted":                      {Verb: "sandbox hosted status"},
	"GET /api/terminal/sandbox/hosted/workspace":            {Verb: "sandbox hosted workspace"},
	"GET /api/terminal/sandbox/orgshell":                    {Verb: "sandbox org-shell status"},
	"GET /api/terminal/sandbox/readopt":                     {Verb: "sandbox readopt"},
	"GET /api/terminal/sandbox/returns":                     {Verb: "sandbox returns list"},
	"GET /api/terminal/sandbox/returns/diff":                {Verb: "sandbox returns diff"},
	"GET /api/terminal/sandbox/sandhold":                    {Verb: "sandbox status"},
	"GET /api/terminal/sandbox/sandhold/advise":             {Verb: "sandbox sandhold advise questions"},
	"GET /api/terminal/sandbox/sandhold/connect":            {Verb: "sandbox connect"},
	"GET /api/terminal/sandbox/sandhold/plan":               {Verb: "sandbox sandhold plan"},
	"GET /api/terminal/sandbox/sandhold/profiles":           {Verb: "sandbox profiles ls"},
	"GET /api/terminal/sandbox/sandhold/profiles/{name}":    {Verb: "sandbox profiles show"},
	"GET /api/terminal/sandbox/sandhold/secrets":            {Verb: "sandbox secrets ls"},
	"POST /api/sdk/app-token":                               {Exempt: "app token the SDK mints for a running app (programmatic), not a page"},
	"POST /api/sdk/apps/{id}/allow":                         {Verb: "sdk apps allow"},
	"POST /api/sdk/apps/{id}/approve":                       {Verb: "sdk apps approve"},
	"POST /api/sdk/apps/{id}/consent":                       {Verb: "sdk apps consent"},
	"POST /api/sdk/apps/{id}/deny":                          {Verb: "sdk apps deny"},
	"POST /api/sdk/apps/{id}/revoke":                        {Verb: "sdk apps revoke"},
	"POST /api/sdk/sandbox/boxes":                           {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"POST /api/sdk/sandbox/boxes/{id}/exec":                 {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"POST /api/sdk/sandbox/run":                             {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"POST /api/telemetry/consent":                           {Verb: "telemetry consent"},
	"POST /api/telemetry/link/join":                         {Verb: "telemetry link join"},
	"POST /api/telemetry/link/leave":                        {Verb: "telemetry link leave"},
	"POST /api/telemetry/link/new":                          {Verb: "telemetry link new"},
	"POST /api/telemetry/link/remove":                       {Verb: "telemetry link remove"},
	"POST /api/terminal/sandbox/content/import":             {Verb: "sandbox content import"},
	"POST /api/terminal/sandbox/credentials":                {Verb: "sandbox credentials add"},
	"POST /api/terminal/sandbox/credentials/remove":         {Verb: "sandbox credentials remove"},
	"POST /api/terminal/sandbox/hosted/connect":             {Verb: "sandbox hosted connect"},
	"POST /api/terminal/sandbox/hosted/consent":             {Verb: "sandbox hosted consent"},
	"POST /api/terminal/sandbox/hosted/disconnect":          {Verb: "sandbox hosted disconnect"},
	"POST /api/terminal/sandbox/hosted/key-sources":         {Verb: "sandbox hosted key-source"},
	"POST /api/terminal/sandbox/hosted/leftovers/delete":    {Verb: "sandbox hosted delete"},
	"POST /api/terminal/sandbox/orgshell/check":             {Verb: "sandbox org-shell check"},
	"POST /api/terminal/sandbox/orgshell/held":              {Verb: "sandbox org-shell held"},
	"POST /api/terminal/sandbox/orgshell/held/{run}/{verb}": {Verb: "sandbox org-shell resume"},
	"POST /api/terminal/sandbox/orgshell/hold-on-end":       {Verb: "sandbox org-shell hold-on-end"},
	"POST /api/terminal/sandbox/orgshell/laptop-relay":      {Verb: "sandbox org-shell opt-in"},
	"POST /api/terminal/sandbox/orgshell/login":             {Verb: "sandbox org-shell login"},
	"POST /api/terminal/sandbox/orgshell/logout":            {Verb: "sandbox org-shell logout"},
	"POST /api/terminal/sandbox/readopt/checkpoint":         {Verb: "sandbox checkpoint"},
	"POST /api/terminal/sandbox/readopt/end":                {Verb: "sandbox readopt-end"},
	"POST /api/terminal/sandbox/readopt/restore":            {Verb: "sandbox restore"},
	"POST /api/terminal/sandbox/returns/branch":             {Verb: "sandbox returns branch"},
	"POST /api/terminal/sandbox/returns/remove-copy":        {Verb: "sandbox returns remove-copy"},
	"POST /api/terminal/sandbox/returns/remove-diff":        {Verb: "sandbox returns remove-diff"},
	"POST /api/terminal/sandbox/returns/remove-safe-copies": {Verb: "sandbox returns remove-safe-copies"},
	"POST /api/terminal/sandbox/sandhold/advise":            {Verb: "sandbox sandhold advise answer"},
	"POST /api/terminal/sandbox/sandhold/connect":           {Verb: "sandbox connect"},
	"POST /api/terminal/sandbox/sandhold/connect/cancel":    {Verb: "sandbox sandhold connect-cancel"},
	"POST /api/terminal/sandbox/sandhold/disconnect":        {Verb: "sandbox disconnect"},
	"POST /api/terminal/sandbox/sandhold/open":              {Verb: "sandbox open"},
	"POST /api/terminal/sandbox/sandhold/profiles/{name}/duplicate": {Verb: "sandbox profiles dup"},
	"POST /api/terminal/sandbox/sandhold/use":                       {Verb: "sandbox use"},
	"POST /api/terminal/sandbox/sandhold/use/undo":                  {Verb: "sandbox sandhold use-undo"},
	"PUT /api/sdk/sandbox/boxes/{id}/files":                         {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"PUT /api/terminal/sandbox/sandhold/profiles/{name}":            {Verb: "sandbox profiles edit"},
}

// cliWebTwins is the CLI -> web parity table (T18, Rahul 2026-12-07:
// "anything that we do on console, we should also be able to do via the web
// UI"), the reverse of webparity.go. A route verb (dashverbs.go, or a verb a
// webparity.go row names) needs no row: its twin is the page that calls its
// route, and TestEveryCLIVerbHasAWebTwin finds that page by scanning the web
// app's sources. Every OTHER leaf verb of the command tree has one row here:
//
//   - Page + Route: the page (a file under web/src, or webcloud/src for an
//     Observer Cloud console route) that does the same thing through Route,
//     which the app must call (checked: the page exists and a file of the
//     app spells the route, usually the page or its lib/api.ts client);
//   - Exempt: why it cannot be a web action. The reason starts with one of
//     the kinds in cliWebExemptKinds;
//   - TODO: a gap not built yet; cliWebTwinTODOMax only shrinks.
//
// The org console (`observer org-console`, web2) is private-only.

// cliWebTwin is one row.
type cliWebTwin struct {
	Page   string
	Route  string
	Exempt string
	TODO   string
}

// cliWebTwinTODOMax is the ratchet on TODO rows: lower it when a twin lands.
const cliWebTwinTODOMax = 158

// cliWebExemptKinds are the only reasons a verb may have no web twin.
var cliWebExemptKinds = []string{
	"tty",       // it runs an interactive program in the caller's own terminal
	"daemon",    // it starts, stops or is the server that serves the web UI (or another foreground server)
	"machine",   // a program calls it (an AI tool's hook, an MCP client, CI, the daemon itself), not a person
	"localfile", // its whole point is a file or directory the caller names on their own machine
	"bootstrap", // it runs before the web server exists, or where none exists
	"generic",   // a generic caller whose every reachable route has a page (checked)
	"help",      // it prints reference text and changes nothing
	"trust",     // it holds or changes the trust root the web session itself depends on
}

// check reports what is wrong with a row ("" = sound).
func (r cliWebTwin) check() string {
	set := 0
	for _, s := range []string{r.Page, r.Exempt, r.TODO} {
		if strings.TrimSpace(s) != "" {
			set++
		}
	}
	if set != 1 {
		return "set exactly one of Page, Exempt, TODO"
	}
	if (r.Page != "") != (r.Route != "") {
		return "a Page row names the Route its page calls (and only a Page row does)"
	}
	if r.Exempt != "" {
		kind, why, ok := strings.Cut(r.Exempt, ": ")
		if !ok || strings.TrimSpace(why) == "" {
			return "an exemption reads \"<kind>: <reason>\""
		}
		for _, k := range cliWebExemptKinds {
			if k == kind {
				return ""
			}
		}
		return "exemption kind " + kind + " is not one of " + strings.Join(cliWebExemptKinds, ", ")
	}
	return ""
}

// cliWebTwins is the table.
var cliWebTwins = map[string]cliWebTwin{
	"update extension-version":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry reset-id":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry register":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry nudge-scan":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry enable":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry disable":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry delete":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"telemetry data":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"security scan history":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"security editor":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report latency":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report errors":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"report cache":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"process findings":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views save":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views list":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs views delete":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces tail":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces show":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs traces list":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts show":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts rollout":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts rollback":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts list":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts label":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts diff":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs prompts create":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs egress lint":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts slack test":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts slack set":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts rules set":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts rules list":           {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts pagerduty test":       {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs alerts pagerduty set":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission test":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission status":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission setup":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"obs admission budget status":     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm setup":                       {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm remove":                      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"llm list":                        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"kinds stats":                     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"kinds backfill":                  {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard rescan":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard repair-anchors":            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard relink-gaps":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"guard dedup-events":              {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"file state":                      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"export-xlsx":                     {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"eval dataset list":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"eval dataset create-from-traces": {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"demoseed":                        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cost":                            {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"config reload":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"components teardown":             {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"codex-support":                   {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cloud-session token revoke":      {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"cloud-session token list":        {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing triage":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing session":                {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing opportunities":          {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ledger":                 {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing diagnose":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing coaching":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ask-past":               {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	"briefing ask":                    {TODO: "no web twin in the planner yet; the private repo builds or tracks one (T18)"},
	// The org console's own verbs (its route verbs are checked against web2).
	// Hidden verbs other programs call.
	"enroll":                            {Page: "pages/settings/EnrolmentSection.tsx", Route: "/api/enrolment/enrol"},
	"org enroll":                        {Page: "pages/settings/EnrolmentSection.tsx", Route: "/api/enrolment/enrol"},
	"org unenroll":                      {Page: "pages/settings/AccountSection.tsx", Route: "/api/enrolment/leave"},
	"cloud-session otel-receiver serve": {Exempt: "daemon: the foreground loopback receiver `otel-receiver ensure` starts inside a cloud agent's sandbox"},
	"cloud-session worker serve":        {Exempt: "daemon: the background proxy `worker start` runs on a customer worker"},
	"guard control-probe-child":         {Exempt: "machine: a child process the guard's control probe spawns to test itself"},
	"hook-bridge":                       {Exempt: "machine: Windows runs it to reach a WSL daemon's hook"},
	"mcp-relay wrap":                    {Exempt: "machine: the stdio wrapper a wrapped AI client spawns for its MCP server"},
	"process-bridge":                    {Exempt: "machine: streams process events to the WSL cross-OS bridge"},
	"sandbox relay-gate":                {Exempt: "machine: the capture relay runs a sandboxed launch's checks host-side through it"},
	"security precommit":                {Exempt: "machine: the git pre-commit hook's secret check"},
	"security prepush":                  {Exempt: "machine: the git pre-push hook's secret check"},
	"security provenance trailer":       {Exempt: "machine: the prepare-commit-msg hook step"},
	"security scan-child":               {Exempt: "machine: the dependency scan child the daemon starts through its runner"},
	"shell-wrap launch-env":             {Exempt: "machine: a Windows bridge shim calls it through wsl.exe"},
	"cloud grade-commit":                {Page: "components/projectdetail/PromptsTab.tsx", Route: "POST /api/project/{id}/prompts/{action_id}/grade"}, // the route's cloud tier calls CommitAlignmentAvailability, the function whose answer the verb prints
	"cloud job":                         {TODO: "no dashboard route shows one hosted enrichment job's status"},
	"unenroll":                          {Page: "pages/settings/AccountSection.tsx", Route: "/api/enrolment/leave"},
	"sdk status":                        {Exempt: "machine: the SDK sandbox status an app reads with its own Bearer sandbox token; the route refuses any browser request by design (SDKSBX-2)"},
	"statusline":                        {Page: "pages/settings/StatuslineCard.tsx", Route: "/api/statusline"},
	"eval run":                          {TODO: "scoring a dataset runs in the CLI process; GET /api/obs/eval/experiments/{id} (AppEvals run slide-over) only reads an SDK experiment"},
	// `observer api`: the dashboard's generic caller.
	"api get":                             {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api post":                            {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api put":                             {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api patch":                           {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"api delete":                          {Exempt: "generic: calls any dashboard route; every route a verb names has a page or a row here (TestGenericCallersReachOnlyTwinnedRoutes), the rest are T10 exemptions (the SPA shell, streams, ingest)"},
	"advise":                              {Page: "pages/Suggestions.tsx", Route: "GET /api/suggestions"},
	"agent-config common clear":           {Page: "pages/agentconfig/CommonTab.tsx", Route: "POST /api/agent-config/common/save"},
	"agent-config unset":                  {Page: "pages/agentconfig/ToolsTab.tsx", Route: "POST /api/agent-config/save"},
	"aggregate disable":                   {TODO: "only GET /api/me/aggregate-share exists; needs disable route + control on You page"},
	"aggregate enable":                    {TODO: "needs consent/enable route + disclosure dialog"},
	"aggregate preview":                   {TODO: "no route"},
	"aggregate submit":                    {TODO: "no route"},
	"aider":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"aigateway env":                       {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway keys mint":                 {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway policy set":                {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway policy show":               {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway providers":                 {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway setup":                     {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway status":                    {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway token clear":               {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway token set":                 {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway token status":              {Exempt: "trust: the CLI's own copy of the org admin API token in this machine's keychain; the browser signs in to the org console with its own session"},
	"aigateway upstreams add":             {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway upstreams disable":         {TODO: "its twin is an org console (web2) page, which is private-only"},
	"aigateway upstreams list":            {TODO: "its twin is an org console (web2) page, which is private-only"},
	"antigravity-cli":                     {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"apps lane add":                       {Page: "pages/apps/ModelCalls.tsx", Route: "POST /api/apps/lanes"},
	"archive reclaim":                     {Exempt: "daemon: --run swaps the live database (VACUUM INTO) and needs the daemon that serves the web UI stopped; the measuring half is Settings > Storage (GET /api/storage)"},
	"archive rehydrate":                   {TODO: "no route"},
	"archive status":                      {TODO: "no route"},
	"benchmark export":                    {Page: "pages/Benchmarks.tsx", Route: "GET /api/benchmarks/{run_id}/export"},
	"browser hook":                        {Exempt: "machine: the browser extension's native host pipes a captured chatbot turn to it on stdin"},
	"chart cache-share":                   {TODO: "timeseries no chart"},
	"claude":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cline-cli":                           {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cloud-agents disconnect":             {Page: "pages/settings/CloudAgentsCard.tsx", Route: "POST /api/cloud-agents/accounts/{id}/disconnect"},
	"cloud-agents users":                  {Page: "pages/settings/CloudAgentsCard.tsx", Route: "POST /api/cloud-agents/accounts/{id}/users"},
	"cloud-session defer":                 {Exempt: "machine: an exit-code probe the plugin's hooks run inside a cloud agent's sandbox"},
	"cloud-session flush":                 {Exempt: "bootstrap: runs inside a managed cloud agent's sandbox, where no dashboard exists"},
	"cloud-session gate":                  {Exempt: "machine: the guard gate the hooks run inside a cloud agent's sandbox"},
	"cloud-session init":                  {TODO: "no route"},
	"cloud-session otel-receiver ensure":  {Exempt: "bootstrap: starts a loopback receiver inside a cloud agent's sandbox, where no dashboard exists"},
	"cloud-session remove":                {TODO: "no route"},
	"cloud-session setup":                 {Exempt: "bootstrap: the vendor sandbox's setup step builds the database the committed MCP server reads; no dashboard exists there"},
	"cloud-session status":                {Exempt: "bootstrap: reports whether this process runs inside a cloud agent's sandbox; it means nothing to the dashboard host"},
	"cloud-session token mint":            {Page: "pages/settings/CloudSessionTokensCard.tsx", Route: "POST /api/cloud-session/tokens"},
	"cloud-session worker check":          {Exempt: "bootstrap: runs on customer-run worker compute for one agent run, where no dashboard exists"},
	"cloud-session worker run":            {Exempt: "daemon: a foreground proxy plus the agent child on a customer worker"},
	"cloud-session worker start":          {Exempt: "daemon: starts a background proxy on a customer worker for one run"},
	"cloud-session worker stop":           {Exempt: "daemon: stops the customer worker's proxy for one run"},
	"codeintel architecture":              {TODO: "no route"},
	"codeintel deadcode":                  {TODO: "no route"},
	"codeintel explain":                   {TODO: "no route"},
	"codeintel impact":                    {TODO: "no route"},
	"codeintel query":                     {TODO: "no route"},
	"codeintel related":                   {TODO: "no route"},
	"codeintel search":                    {TODO: "no route"},
	"codeintel similar":                   {TODO: "no route"},
	"codeintel surfaces":                  {TODO: "no route"},
	"codex":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"command-code":                        {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"components add":                      {Page: "pages/Components.tsx", Route: "POST /api/components/apply"},
	"components remove":                   {Page: "pages/Components.tsx", Route: "POST /api/components/apply"},
	"components show":                     {Page: "pages/Components.tsx", Route: "GET /api/components"},
	"config migrate":                      {TODO: "restart migrates"},
	"config proposals reject":             {Page: "pages/settings/SettingsProposalsCard.tsx", Route: "POST /api/config/proposals/{id}/resolve"},
	"contract":                            {TODO: "no route"},
	"copilot-cli":                         {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"crush":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"cursor":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"dashboard":                           {Exempt: "daemon: it is the server that serves the web UI"},
	"db import":                           {Exempt: "localfile: merges another observer.db file the caller names on their own machine"},
	"delivery connect":                    {Page: "pages/settings/CodeHostsCard.tsx", Route: "POST /api/delivery/links"},
	"devin":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"digest send":                         {TODO: "no route"},
	"droid":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"eval scorers":                        {TODO: "no route"},
	"experiment start":                    {Page: "components/ExperimentsCard.tsx", Route: "POST /api/experiments"},
	"export":                              {TODO: "export.xlsx no caller"},
	"freebuff":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"gemini":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"goose":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"grok":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"guard disable":                       {Page: "pages/Security.tsx", Route: "PUT /api/config/section/guard"},
	"guard enable":                        {Page: "pages/Security.tsx", Route: "PUT /api/config/section/guard"},
	"guard mcp report":                    {Page: "pages/Security.tsx", Route: "GET /api/guard/mcp"},
	"guard report":                        {Page: "pages/Security.tsx", Route: "POST /api/guard/evidence"},
	"guard revoke":                        {Page: "pages/Security.tsx", Route: "DELETE /api/guard/approvals/{id}"},
	"guidance scan":                       {TODO: "no POST"},
	"handoff list":                        {TODO: "no route"},
	"hermes":                              {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"hook":                                {Exempt: "machine: an AI tool's hook calls it with the event on stdin"},
	"ide":                                 {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"index delete":                        {TODO: "no route"},
	"index ignore":                        {TODO: "no route"},
	"index status":                        {TODO: "no route"},
	"intel enable":                        {Page: "pages/settings/OrgIntelSection.tsx", Route: "POST /api/intel/accept"},
	"junie":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kilo":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kimi":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"kiro":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"learn":                               {TODO: "no route"},
	"loc reconcile":                       {TODO: "no route"},
	"mcp connect":                         {Page: "components/security/MCPAccessSection.tsx", Route: "GET /api/mcp-access/status"},
	"mcp relay":                           {Exempt: "machine: the foreground stdio relay a wrapped AI client spawns for its MCP server"},
	"mcp-audit denied":                    {TODO: "no route"},
	"mcp-audit list":                      {TODO: "no route"},
	"mcp-audit purge":                     {TODO: "no route"},
	"mcp-audit stats":                     {TODO: "no route"},
	"mcp-audit top-paths":                 {TODO: "no route"},
	"mcp-relay restore":                   {Page: "components/security/MCPAccessSection.tsx", Route: "POST /api/jobs/mcp-unwrap"},
	"mcp-relay status":                    {Page: "components/security/MCPAccessSection.tsx", Route: "GET /api/mcp-access/status"},
	"metrics":                             {Exempt: "daemon: serves Prometheus /metrics in the foreground"},
	"model-value":                         {TODO: "no route"},
	"muse":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"obs admission lint":                  {TODO: "no route"},
	"obs admission simulate":              {TODO: "no route"},
	"obs admission verify":                {TODO: "no route"},
	"obs alerts pagerduty clear":          {Page: "pages/AppAlerts.tsx", Route: "PUT /api/obs/alerts/pagerduty"},
	"obs alerts slack clear":              {Page: "pages/AppAlerts.tsx", Route: "PUT /api/obs/alerts/slack"},
	"obs eval dataset create-from-traces": {TODO: "snapshotting recent spans into a dataset runs in the CLI process; AppEvals New dataset (POST /api/obs/eval/datasets) creates an empty one"},
	"obs eval dataset list":               {Page: "pages/AppEvals.tsx", Route: "GET /api/obs/eval/datasets"},
	"obs eval run":                        {TODO: "no route"},
	"obs eval scorers":                    {TODO: "no route"},
	"open-interpreter":                    {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"openclaw":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"opencode":                            {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"org backfill":                        {Page: "pages/settings/EnrolmentSection.tsx", Route: "POST /api/enrolment/share-history"},
	"org emit-managed-settings":           {TODO: "no route"},
	"org policy decline":                  {Page: "pages/settings/PolicyFamiliesCard.tsx", Route: "POST /api/enrolment/policy-families/decide"},
	"org policy repair":                   {TODO: "no route"},
	"org request":                         {Page: "pages/Requests.tsx", Route: "POST /api/requests"}, // the route sends through PostAccessRequest; PostOrgRequest wraps it
	"org requests":                        {Page: "pages/Requests.tsx", Route: "GET /api/requests"},  // the handler calls ListMyOrgRequests, as the verb does
	"pi":                                  {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"plans refresh":                       {Page: "pages/Plans.tsx", Route: "POST /api/plans/accounts/{id}/refresh"},
	"plans sources":                       {Page: "components/plans/AddAccountModal.tsx", Route: "GET /api/plans"},
	"plans usage":                         {Page: "components/plans/UsageByDay.tsx", Route: "GET /api/plans/accounts/{id}/usage"},
	"pool":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"predict":                             {Page: "components/cockpit/CockpitContent.tsx", Route: "GET /api/session/{id}/predict"},
	"prime-agent":                         {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"process compact":                     {TODO: "no route"},
	"process list":                        {Page: "components/ProcessesSection.tsx", Route: "GET /api/session/{id}/processes"},
	"process prune":                       {Page: "pages/Settings.tsx", Route: "POST /api/prune/run"},
	"process stats":                       {TODO: "no route"},
	"process status":                      {TODO: "no route"},
	"process tree":                        {Page: "components/ProcessesSection.tsx", Route: "GET /api/session/{id}/processes"},
	"profile create":                      {Page: "pages/Settings.tsx", Route: "POST /api/config/profiles"},
	"profile delete":                      {Page: "pages/Settings.tsx", Route: "DELETE /api/config/profiles/{name}"},
	"profile set":                         {Page: "pages/Settings.tsx", Route: "PATCH /api/config/profiles/{name}"},
	"proxy start":                         {Exempt: "daemon: runs the proxy server in the foreground (the daemon runs it already)"},
	"qoder":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"qwen":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"relay serve":                         {Exempt: "daemon: the foreground fail-open relay server on the Windows host"},
	"relay status":                        {Page: "pages/settings/HealthSection.tsx", Route: "GET /api/health/doctor"},
	"report share":                        {TODO: "no route"},
	"request access":                      {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request budget":                      {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request component":                   {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request feature":                     {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request model":                       {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request tool":                        {Page: "pages/Requests.tsx", Route: "POST /api/requests"},
	"request withdraw":                    {Page: "pages/Requests.tsx", Route: "POST /api/requests/{id}/withdraw"},
	"routing advise":                      {Page: "pages/Routing.tsx", Route: "GET /api/routing/decisions"},
	"routing import-benchmark":            {TODO: "no route"},
	"run":                                 {Exempt: "machine: the shell-filter wrapper the shell-wrap integration runs around a command"},
	"sandbox content fetch":               {TODO: "no route"},
	"sandbox content status":              {TODO: "no route"},
	"sandbox hosted adopt":                {Exempt: "tty: re-attaches the caller's own terminal to a running hosted box whose helper is gone"},
	"sandbox hosted leftovers":            {Page: "components/SandboxHostedStatus.tsx", Route: "GET /api/terminal/sandbox/hosted"},
	"sandbox oci devcontainer accept":     {TODO: "no route"},
	"sandbox oci devcontainer revoke":     {TODO: "no route"},
	"sandbox oci forget-engine":           {TODO: "no route"},
	"sandbox oci image prune":             {TODO: "no route"},
	"sandbox oci image pull":              {TODO: "no route"},
	"sandbox oci pull":                    {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox org-shell discard":           {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/{verb}"},
	"sandbox org-shell fetch":             {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/fetch"},
	"sandbox org-shell hold":              {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/held/{run}/hold"},
	"sandbox org-shell opt-out":           {Page: "components/SandboxOrgShellCard.tsx", Route: "POST /api/terminal/sandbox/orgshell/laptop-relay"},
	"sandbox profiles dup":                {Page: "components/SandholdProfiles.tsx", Route: "PUT /api/terminal/sandbox/sandhold/profiles/{name}"}, // Duplicate opens a copy of the profile in the editor and saves it under the new name
	"sandbox profiles create":             {Page: "components/SandholdProfiles.tsx", Route: "PUT /api/terminal/sandbox/sandhold/profiles/{name}"},
	"sandbox secrets rm":                  {TODO: "no route"},
	"sandbox secrets set":                 {TODO: "no route"},
	"sandbox secrets show":                {Page: "components/SandholdProfiles.tsx", Route: "GET /api/terminal/sandbox/sandhold/secrets"},
	"sandbox setup check":                 {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/check"},
	"sandbox setup records":               {Page: "components/SandboxSetupPanel.tsx", Route: "GET /api/terminal/sandbox/setup/{backend}"},
	"sandbox setup repair":                {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox setup undo":                  {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sandbox setup update":                {Page: "components/SandboxSetupPanel.tsx", Route: "POST /api/terminal/sandbox/setup/{backend}/run"},
	"sdk sign-in":                         {Page: "pages/settings/SdkDestinationCard.tsx", Route: "POST /api/sdk/credential"},
	"sdk sign-out":                        {Page: "pages/settings/SdkDestinationCard.tsx", Route: "DELETE /api/sdk/credential"},
	"security actionlint":                 {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security assess box install-nuclei":  {TODO: "no route"},
	"security assess check":               {Exempt: "machine: a dry-run lint of an assessment.json the agent writes during the run; the dashboard's validate records the run's stored copy (a different operation)"},
	"security code install-opengrep":      {Page: "components/security/OpengrepScannerCard.tsx", Route: "GET /api/security/code/install"},
	"security code refresh":               {TODO: "no route"},
	"security code rules import":          {TODO: "no route"},
	"security code rules list":            {TODO: "no route"},
	"security code scan":                  {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security code status":                {Page: "components/security/OpengrepScannerCard.tsx", Route: "GET /api/security/code/install"},
	"security deps check":                 {TODO: "no route"},
	"security deps disclosure":            {Page: "pages/codesecurity/PackageChecksCard.tsx", Route: "POST /api/security/deps"},
	"security deps import":                {TODO: "no route"},
	"security exception add":              {Page: "pages/codesecurity/FindingDrawer.tsx", Route: "POST /api/security/exceptions"},
	"security exception request":          {TODO: "POST /api/requests; no finding button"},
	"security export":                     {TODO: "no route"},
	"security githooks install":           {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/githooks"},
	"security githooks uninstall":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/githooks"},
	"security iac scan":                   {Page: "pages/codesecurity/ScanDialog.tsx", Route: "POST /api/security/scan"},
	"security iac status":                 {Page: "components/security/IaCInstallCard.tsx", Route: "GET /api/security/iac/install"},
	"security licenses":                   {TODO: "no route"},
	"security lookup kinds":               {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup mode":                {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup private":             {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security lookup withdraw":            {Page: "components/security/PackageLookupCard.tsx", Route: "PUT /api/security/lookup"},
	"security provenance consent":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/provenance"},
	"security provenance export":          {TODO: "no route"},
	"security provenance records":         {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "GET /api/security/provenance"},
	"security provenance rotate-key":      {Page: "pages/codesecurity/BaselinesTab.tsx", Route: "POST /api/security/provenance"},
	"security report":                     {TODO: "no route"},
	"security sbom export":                {Page: "pages/codesecurity/SbomExportButton.tsx", Route: "GET /api/security/sbom"},
	"security sbom scan":                  {TODO: "no route"},
	"security scan artifacts disable":     {Page: "components/security/ArtifactFoldersRow.tsx", Route: "PUT /api/security/artifacts"},
	"security scan artifacts enable":      {Page: "components/security/ArtifactFoldersRow.tsx", Route: "PUT /api/security/artifacts"},
	"security scan db accept":             {Page: "components/security/ScannersCard.tsx", Route: "POST /api/security/scanners/db"},
	"security scan db import":             {TODO: "no route"},
	"security scan db refresh":            {TODO: "no route"},
	"security scan image driver":          {Page: "components/security/ScannersCard.tsx", Route: "PUT /api/config/keys"},
	"security scan install-osv-scanner":   {Page: "components/security/ScannersCard.tsx", Route: "GET /api/security/scanners"},
	"security scan reach disable":         {Page: "components/security/ReachSourceRow.tsx", Route: "PUT /api/security/reach/go-source"},
	"security scan reach enable":          {Page: "components/security/ReachSourceRow.tsx", Route: "PUT /api/security/reach/go-source"},
	"security scan status":                {Page: "components/security/ScannersCard.tsx", Route: "GET /api/security/scanners"},
	"security scan trivy-db accept":       {Page: "components/security/ScannersCard.tsx", Route: "POST /api/security/scanners/trivydb"},
	"security scan trivy-db refresh":      {TODO: "no route"},
	"security scanners audit":             {Page: "components/security/CustomScannersCard.tsx", Route: "GET /api/security/scanners/custom/audit"},
	"security scanners preview":           {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/preview"},
	"security scanners run":               {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/run"},
	"security scanners self-test":         {Page: "components/security/CustomScannersCard.tsx", Route: "POST /api/security/scanners/custom/selftest"},
	"security scanners templates":         {Page: "components/security/CustomScannersCard.tsx", Route: "GET /api/security/scanners/custom"},
	"security trust accept":               {Page: "lib/trustChip.ts", Route: "POST /api/security/trust"},
	"security trust check":                {Page: "lib/trustChip.ts", Route: "GET /api/security/trust"},
	"security trust revoke":               {TODO: "no revoke route"},
	"security verify commits":             {Exempt: "machine: the CI verify step (writes the org lookup request for a pull request's commits)"},
	"security verify fetch":               {Exempt: "machine: the CI verify step with the CI credential"},
	"security verify template":            {Exempt: "machine: prints the CI required-workflow template the CI verify step runs"},
	"serve":                               {Exempt: "daemon: the MCP server on stdio, spawned by AI tools"},
	"service install":                     {Page: "pages/settings/StartAtLoginCard.tsx", Route: "POST /api/setup/login-start"},
	"service logs":                        {TODO: "no route"},
	"service start":                       {Exempt: "daemon: starts the server that serves the web UI"},
	"service status":                      {TODO: "no route"},
	"service stop":                        {Exempt: "daemon: stops the server that serves the web UI"},
	"service uninstall":                   {Exempt: "daemon: stops and removes the unit of the server that serves the web UI (the sign-in entry alone is Settings > Start at login)"},
	"service upgrade":                     {Exempt: "daemon: repoints the unit at the caller's binary and restarts the server that serves the web UI"},
	"sessions hold":                       {TODO: "no route"},
	"sessions holds":                      {TODO: "no route"},
	"sessions release":                    {TODO: "no route"},
	"setup autostart":                     {Page: "pages/settings/StartAtLoginCard.tsx", Route: "POST /api/setup/login-start"},
	"setup path":                          {Exempt: "bootstrap: Windows per-user Path of the install directory, for the shell the CLI itself runs in"},
	"shell-wrap preview":                  {Page: "pages/settings/ShellWrapCard.tsx", Route: "POST /api/shell-wrap/apply"},
	"start":                               {Exempt: "daemon: runs the proxy, watcher and dashboard in the foreground (the server that serves the web UI)"},
	"tag":                                 {Page: "components/sessiondetail/SessionEnrichmentHeader.tsx", Route: "POST /api/session/{id}/tags"},
	"tags rm":                             {Page: "components/TagManageList.tsx", Route: "POST /api/sessions/tags/manage"},
	"terminals reject":                    {Page: "components/HeldLaunches.tsx", Route: "POST /api/terminal/pending/{id}/reject"},
	"terminals stop":                      {TODO: "no route"},
	"terminals wait":                      {Exempt: "machine: a blocking wait that scripts and agents use to sequence a launch"},
	"uninstall":                           {Page: "pages/settings/SetupWizard.tsx", Route: "POST /api/setup/hooks"},
	"update check":                        {Page: "pages/settings/HealthSection.tsx", Route: "GET /api/update/status"},
	"update rollback":                     {Page: "pages/settings/UpdateRollbackControls.tsx", Route: "POST /api/update/apply"},
	"usage":                               {Exempt: "bootstrap: a one-shot cost table with no daemon and a throwaway database"},
	"vibe":                                {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"watch":                               {Exempt: "daemon: the foreground fsnotify watcher"},
	"workspaces rm":                       {TODO: "no route"},
	"zcode":                               {Page: "components/NewTerminalDialog.tsx", Route: "POST /api/terminal/launch"},
	"api routes":                          {Exempt: "help: prints the dashboard route table with each route's verb; changes nothing"},
}
