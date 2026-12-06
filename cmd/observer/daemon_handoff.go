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
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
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
// Exit codes (every verb here, and `observer api`):
//
//	0  the daemon answered 2xx; its JSON body is on stdout
//	1  refused or failed: the daemon answered non-2xx (body on stdout, status
//	   on stderr), or no daemon serves this database
//	2  usage: a missing argument, a bad flag value, a mutation without --yes

// Exit codes of the daemon-backed verbs.
const (
	dashExitOK     = 0
	dashExitFailed = 1
	dashExitUsage  = 2
)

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
		return dashResponse{}, fmt.Errorf("no running Observer daemon serves this database (%s); start it with `observer start`", reason)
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
			return dashResponse{}, errors.New("the Observer daemon stopped answering; start it with `observer start`")
		}
		return dashResponse{}, fmt.Errorf("the daemon at %s did not answer: %w", t.Base, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if isDBIdentityRefusal(resp, t.DBIdentity) {
		return dashResponse{}, errors.New("the daemon at that address now serves another database; nothing was sent")
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return dashResponse{}, fmt.Errorf("read the daemon's answer: %w", err)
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
	if outPath != "" && resp.Status >= 200 && resp.Status < 300 {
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
	if resp.Status < 200 || resp.Status >= 300 {
		fmt.Fprintf(cmd.ErrOrStderr(), "observer: the daemon answered HTTP %d\n", resp.Status)
		return exitErr(dashExitFailed)
	}
	return nil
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
			"the same route the dashboard page calls, and prints its JSON answer.\n" +
			"Exit codes: 0 ok, 1 refused or failed (HTTP status on stderr), 2 usage.",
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
				fmt.Fprintf(cmd.ErrOrStderr(), "observer: %v\n", err)
				return exitErr(dashExitFailed)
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
	for _, x := range v.Fields {
		if !cmd.Flags().Changed(x.Flag) {
			continue
		}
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
			"Exit codes: 0 ok, 1 refused or failed (HTTP status on stderr), 2 usage.",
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
				fmt.Fprintf(cmd.ErrOrStderr(), "observer: %v\n", err)
				return exitErr(dashExitFailed)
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
				Route  string `json:"route"`
				Verb   string `json:"verb,omitempty"`
				Exempt string `json:"exempt,omitempty"`
				TODO   string `json:"todo,omitempty"`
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
					fmt.Fprintf(w, "%-55s %s\n", r.Route, r.Verb)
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
	Verb   string
	Exempt string
	TODO   string
}

// webParityTODOMax is the ratchet on the TODO rows: lower it when a verb
// lands, never raise it (add the verb instead).
const webParityTODOMax = 153

// dashboardWebParity maps each registered dashboard route pattern to its CLI verb.
var dashboardWebParity = map[string]webParity{
	"/":                                                     {Exempt: "the SPA shell: the page itself, no data"},
	"/api/action/":                                          {Verb: "actions show"},
	"/api/actions":                                          {Verb: "actions list"},
	"/api/actions/day-counts":                               {Verb: "actions day-counts"},
	"/api/admin/antigravity-bridge.exe":                     {Exempt: "Windows bridge binary download for a cross-OS install; the CLI host already has `observer antigravity-cli`"},
	"/api/admin/restart":                                    {Verb: "service restart"},
	"/api/agent-config/common":                              {Verb: "agent-config common list"},
	"/api/agent-config/common/preview":                      {TODO: "agent-config: preview-only of a shared-key save (set checks before saving but has no preview-only flag)"},
	"/api/agent-config/common/save":                         {Verb: "agent-config common set"},
	"/api/agent-config/coverage":                            {Verb: "agent-config coverage"},
	"/api/agent-config/file":                                {Verb: "agent-config inspect"},
	"/api/agent-config/history":                             {Verb: "agent-config history"},
	"/api/agent-config/instructions":                        {Verb: "agent-config instructions"},
	"/api/agent-config/instructions/new-path":               {TODO: "agent-config: new instruction-file path picker"},
	"/api/agent-config/org":                                 {Verb: "agent-config org status"},
	"/api/agent-config/org/apply":                           {Verb: "agent-config org apply"},
	"/api/agent-config/preview":                             {TODO: "agent-config: preview-only of a settings save"},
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
	"/api/arena/runs/{id}/action/{cid}":                     {TODO: "arena: per-candidate action (keep/discard) on a run"},
	"/api/arena/runs/{id}/diff/{cid}":                       {TODO: "arena: per-candidate diff view"},
	"/api/attach/sessions":                                  {TODO: "attach: attachable sessions list (terminals ls covers dashboard runs only)"},
	"/api/backfill/jobs":                                    {TODO: "backfill: job list (backfill runs inline from the CLI)"},
	"/api/backfill/jobs/":                                   {TODO: "backfill: one job's progress"},
	"/api/backfill/run":                                     {Verb: "backfill"},
	"/api/backfill/status":                                  {TODO: "backfill: status card"},
	"/api/benchmarks":                                       {Verb: "benchmark list"},
	"/api/benchmarks/":                                      {Verb: "benchmark report"},
	"/api/benchmarks/delete":                                {Verb: "benchmark delete"},
	"/api/benchmarks/run":                                   {Verb: "benchmark run"},
	"/api/briefing":                                         {Verb: "briefing show"},
	"/api/briefing/actions":                                 {Verb: "briefing actions"},
	"/api/briefing/ask":                                     {TODO: "briefing: ask a question (LLM call)"},
	"/api/briefing/ask-past":                                {TODO: "briefing: ask about the past (LLM call)"},
	"/api/briefing/coaching":                                {TODO: "briefing: coaching (LLM call)"},
	"/api/briefing/cta/apply":                               {TODO: "briefing: apply an action"},
	"/api/briefing/cta/ledger":                              {Verb: "briefing ledger"},
	"/api/briefing/cta/plan":                                {TODO: "briefing: plan an action"},
	"/api/briefing/cta/resume":                              {TODO: "briefing: resume an action"},
	"/api/briefing/cta/revert":                              {TODO: "briefing: revert an action"},
	"/api/briefing/cta/suspend":                             {TODO: "briefing: suspend an action"},
	"/api/briefing/diagnose":                                {TODO: "briefing: diagnose (LLM call)"},
	"/api/briefing/justify":                                 {Verb: "briefing justify"},
	"/api/briefing/opportunities":                           {Verb: "briefing opportunities"},
	"/api/briefing/session/":                                {TODO: "briefing: one session's briefing"},
	"/api/briefing/suspensions":                             {Verb: "briefing suspensions"},
	"/api/briefing/triage":                                  {TODO: "briefing: triage (LLM call)"},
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
	"/api/cloud/digests":                                    {TODO: "cloud: stored project digests view (cloud sync pulls them; no list verb)"},
	"/api/cloud/disable":                                    {Verb: "cloud disable"},
	"/api/cloud/enable":                                     {Verb: "cloud enable"},
	"/api/cloud/events":                                     {TODO: "cloud: cloud activity events list"},
	"/api/cloud/ledger":                                     {TODO: "cloud: egress ledger view"},
	"/api/cloud/login":                                      {Verb: "cloud login"},
	"/api/cloud/login/state":                                {Verb: "cloud status"},
	"/api/cloud/logout":                                     {Verb: "cloud logout"},
	"/api/cloud/preview":                                    {Verb: "cloud preview"},
	"/api/cloud/relay":                                      {Verb: "cloud relay status"},
	"/api/cloud/relay/disable":                              {Verb: "cloud relay disable"},
	"/api/cloud/relay/enable":                               {Verb: "cloud relay enable"},
	"/api/cloud/relay/pull":                                 {Verb: "cloud relay pull"},
	"/api/cloud/session/":                                   {TODO: "cloud: one session's cloud enrichment result"},
	"/api/cloud/status":                                     {Verb: "cloud status"},
	"/api/cloud/sync":                                       {Verb: "cloud sync"},
	"/api/cloud/sync/state":                                 {Verb: "cloud status"},
	"/api/codex/support":                                    {TODO: "codex: Codex support matrix card"},
	"/api/compaction/events":                                {TODO: "compaction: context-compaction events list"},
	"/api/components":                                       {Verb: "components list"},
	"/api/components/apply":                                 {Verb: "components select"},
	"/api/components/preview":                               {TODO: "components: preview of a selection change"},
	"/api/components/purge/execute":                         {Verb: "components purge"},
	"/api/components/purge/preview":                         {TODO: "components: purge preview"},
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
	"/api/config/backup":                                    {TODO: "config: config.toml backup list/restore"},
	"/api/config/keys":                                      {Verb: "config get"},
	"/api/config/llm/key/":                                  {Verb: "llm add"},
	"/api/config/llm/test/":                                 {Verb: "llm status"},
	"/api/config/pricing":                                   {Verb: "pricing status"},
	"/api/config/pricing/defaults":                          {TODO: "config: shipped default prices view"},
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
	"/api/cost-display":                                     {TODO: "cost-display: dollars vs tokens display setting"},
	"/api/cowork/reconcile":                                 {TODO: "cowork: Claude cowork reconcile action"},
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
	"/api/enrolment/grant-decision":                         {TODO: "enrolment: accept/decline a changed org grant (org grant show reads it)"},
	"/api/enrolment/idp/poll":                               {Verb: "connect"},
	"/api/enrolment/idp/start":                              {Verb: "connect"},
	"/api/enrolment/invite":                                 {Verb: "connect"},
	"/api/enrolment/last-payload":                           {Verb: "org preview"},
	"/api/enrolment/leave":                                  {Verb: "disconnect"},
	"/api/enrolment/manage":                                 {Verb: "org status"},
	"/api/enrolment/policy-families":                        {Verb: "org policy list"},
	"/api/enrolment/policy-families/decide":                 {Verb: "org policy accept"},
	"/api/enrolment/probe":                                  {TODO: "enrolment: probe an org server address before enrolling"},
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
	"/api/file/state":                                       {TODO: "file: one file's freshness state"},
	"/api/firstrun":                                         {Exempt: "first-run walkthrough state of the browser page (which cards were shown)"},
	"/api/firstrun/glance":                                  {Verb: "status"},
	"/api/firstrun/seen":                                    {Exempt: "first-run walkthrough state of the browser page"},
	"/api/governance":                                       {TODO: "governance: which pages the organization hid (org status shows the grant)"},
	"/api/guard/approvals":                                  {Verb: "guard approvals"},
	"/api/guard/approvals/":                                 {Verb: "guard approve"},
	"/api/guard/budget":                                     {Verb: "guard budget"},
	"/api/guard/cloud":                                      {TODO: "guard: cloud guard card"},
	"/api/guard/conformance":                                {Verb: "guard conformance"},
	"/api/guard/events":                                     {Verb: "guard events"},
	"/api/guard/evidence":                                   {Verb: "guard export"},
	"/api/guard/evidence/download":                          {Verb: "guard evidence"},
	"/api/guard/hook-coverage":                              {Verb: "guard hook-coverage"},
	"/api/guard/hook-doctor":                                {Verb: "doctor"},
	"/api/guard/hook-probe":                                 {TODO: "guard: live hook probe"},
	"/api/guard/jobs/chain":                                 {Verb: "guard verify-audit"},
	"/api/guard/jobs/mcp":                                   {Verb: "guard mcp scan"},
	"/api/guard/jobs/policy":                                {Verb: "guard compile"},
	"/api/guard/mcp":                                        {Verb: "guard mcp list"},
	"/api/guard/mcp/approve":                                {Verb: "guard mcp approve"},
	"/api/guard/mcp/reputation":                             {Verb: "guard mcp reputation"},
	"/api/guard/policy":                                     {TODO: "guard: policy editor read/save (guard lint and compile take a file)"},
	"/api/guard/policy/backup":                              {TODO: "guard: policy backups"},
	"/api/guard/policy/lint":                                {Verb: "guard lint"},
	"/api/guard/policy/project":                             {TODO: "guard: per-project policy editor"},
	"/api/guard/prompt/allow/":                              {Verb: "guard prompt allow"},
	"/api/guard/prompt/clear":                               {Verb: "guard prompt clear"},
	"/api/guard/prompt/detectors":                           {TODO: "guard: prompt detector settings"},
	"/api/guard/prompt/events":                              {Verb: "guard prompt events"},
	"/api/guard/prompt/judge":                               {TODO: "guard: prompt judge settings"},
	"/api/guard/prompt/probe":                               {TODO: "guard: prompt judge probe"},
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
	"/api/health/failures":                                  {TODO: "health: recent failures card"},
	"/api/health/update-terminal":                           {TODO: "health: open an update terminal"},
	"/api/health/watcher":                                   {Verb: "status"},
	"/api/instances":                                        {TODO: "instances: other observer instances on this machine"},
	"/api/instances/":                                       {TODO: "instances: one instance"},
	"/api/intel/accept":                                     {Verb: "intel accept"},
	"/api/intel/digests":                                    {TODO: "intel: digests list"},
	"/api/intel/enrich":                                     {Verb: "intel enrich"},
	"/api/intel/ledger":                                     {Verb: "intel ledger"},
	"/api/intel/preview":                                    {Verb: "intel preview"},
	"/api/intel/session/":                                   {Verb: "intel results"},
	"/api/intel/status":                                     {Verb: "intel status"},
	"/api/intel/withdraw":                                   {Verb: "intel disable"},
	"/api/jobs":                                             {TODO: "jobs: background job list"},
	"/api/jobs/":                                            {TODO: "jobs: one background job (verbs that start jobs run inline)"},
	"/api/jobs/calibration":                                 {Verb: "obs admission calibrate"},
	"/api/jobs/doctor-integrity":                            {Verb: "doctor"},
	"/api/jobs/doctor-integrity/cancel":                     {TODO: "jobs: cancel a running integrity check"},
	"/api/jobs/mcp-doctor":                                  {Verb: "mcp doctor"},
	"/api/jobs/mcp-relay-disable":                           {Verb: "mcp-relay disable"},
	"/api/jobs/mcp-relay-enable":                            {Verb: "mcp-relay enable"},
	"/api/jobs/mcp-unwrap":                                  {Verb: "mcp unwrap"},
	"/api/jobs/mcp-wrap":                                    {Verb: "mcp wrap"},
	"/api/jobs/patterns":                                    {Verb: "patterns"},
	"/api/jobs/pricing-sync":                                {Verb: "pricing sync"},
	"/api/jobs/reclaim-cleanup":                             {Verb: "archive reclaim-cleanup"},
	"/api/jobs/reclaim-cleanup/cancel":                      {TODO: "jobs: cancel a reclaim cleanup"},
	"/api/jobs/score":                                       {Verb: "score"},
	"/api/jobs/summarize":                                   {Verb: "summarize"},
	"/api/launch/":                                          {Verb: "launch"},
	"/api/launch/tool-paths":                                {TODO: "launch: resolved tool binary paths"},
	"/api/license/usage":                                    {Verb: "license usage"},
	"/api/live":                                             {Verb: "tail"},
	"/api/loc/editor-change":                                {Exempt: "ingest endpoint the VS Code extension posts saves to, not a page"},
	"/api/loc/summary":                                      {Verb: "loc show"},
	"/api/mcp-access/status":                                {Verb: "mcp status"},
	"/api/mcp/value":                                        {TODO: "mcp: MCP value card"},
	"/api/me/aggregate-share":                               {Verb: "aggregate status"},
	"/api/me/credentials":                                   {TODO: "me: You page credentials card"},
	"/api/me/machine":                                       {TODO: "me: You page machine card"},
	"/api/me/tool-accounts":                                 {TODO: "me: You page tool accounts"},
	"/api/messages":                                         {Verb: "messages list"},
	"/api/messages/":                                        {Verb: "messages show"},
	"/api/models":                                           {Verb: "models"},
	"/api/notifications":                                    {Verb: "notifications list"},
	"/api/notifications/state":                              {Verb: "notifications set"},
	"/api/own-agents":                                       {TODO: "own-agents: your own agents list"},
	"/api/patterns":                                         {Verb: "patterns"},
	"/api/patterns/timeseries":                              {TODO: "patterns: time series"},
	"/api/plans":                                            {Verb: "plans status"},
	"/api/plans/accounts":                                   {Verb: "plans add"},
	"/api/plans/accounts/":                                  {Verb: "plans remove"},
	"/api/plans/optin":                                      {Verb: "plans optin"},
	"/api/plans/probe":                                      {Verb: "plans probe"},
	"/api/plans/statusline":                                 {Verb: "statusline"},
	"/api/privacy/scrub-test":                               {Verb: "privacy"},
	"/api/process/capture/estimate":                         {TODO: "process: capture cost estimate"},
	"/api/process/enable-capture":                           {TODO: "process: turn process capture on"},
	"/api/process/etw/register":                             {TODO: "process: Windows ETW provider registration"},
	"/api/process/etw/status":                               {TODO: "process: Windows ETW status"},
	"/api/process/findings":                                 {Verb: "process findings"},
	"/api/process/network/":                                 {Verb: "process network show"},
	"/api/project/{id}":                                     {Verb: "project"},
	"/api/project/{id}/cloud":                               {TODO: "project: cloud card"},
	"/api/project/{id}/commit-scan":                         {TODO: "project: commit scan trigger"},
	"/api/project/{id}/commits":                             {TODO: "project: commits tab"},
	"/api/project/{id}/cost":                                {TODO: "project: cost tab"},
	"/api/project/{id}/delivery":                            {Verb: "delivery project"},
	"/api/project/{id}/delivery/check":                      {Verb: "delivery check"},
	"/api/project/{id}/delivery/settings":                   {Verb: "delivery project"},
	"/api/project/{id}/prompts":                             {TODO: "project: prompts tab"},
	"/api/project/{id}/prompts/{action_id}/grade":           {TODO: "project: grade a prompt"},
	"/api/project/{id}/quality":                             {TODO: "project: quality tab"},
	"/api/project/{id}/skills":                              {TODO: "project: skills tab"},
	"/api/projects":                                         {TODO: "projects: projects list page"},
	"/api/projects/guidance":                                {Verb: "guidance list"},
	"/api/projects/guidance/file":                           {Verb: "guidance list"},
	"/api/projects/guidance/summary":                        {Verb: "guidance"},
	"/api/prune/run":                                        {Verb: "prune"},
	"/api/remote/add-device":                                {TODO: "remote: add a device (pairing QR)"},
	"/api/remote/allow-remote-takeover":                     {TODO: "remote: allow remote takeover switch"},
	"/api/remote/allow-terminal":                            {TODO: "remote: allow terminal switch"},
	"/api/remote/allow-terminal-view":                       {TODO: "remote: allow terminal view switch"},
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
	"/api/remote/standing-revoke-on-takeover":               {TODO: "remote: standing credential revoke-on-takeover switch"},
	"/api/remote/standing-terminal":                         {TODO: "remote: standing terminal credential status"},
	"/api/remote/standing-terminal/mint":                    {TODO: "remote: mint a standing terminal credential"},
	"/api/remote/standing-terminal/revoke":                  {TODO: "remote: revoke the standing terminal credential"},
	"/api/remote/tailscale/install":                         {TODO: "remote: Tailscale install"},
	"/api/remote/tailscale/login":                           {TODO: "remote: Tailscale login"},
	"/api/remote/tailscale/operator-grant":                  {TODO: "remote: Tailscale operator grant"},
	"/api/remote/tailscale/serve":                           {TODO: "remote: Tailscale serve"},
	"/api/remote/tailscale/status":                          {TODO: "remote: Tailscale status"},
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
	"/api/routing/apply/ledger":                             {TODO: "routing: apply ledger"},
	"/api/routing/apply/revert":                             {TODO: "routing: revert an apply"},
	"/api/routing/decisions":                                {Verb: "routing explain"},
	"/api/routing/health":                                   {TODO: "routing: health card"},
	"/api/routing/policy":                                   {Verb: "routing export"},
	"/api/routing/policy/lint":                              {Verb: "routing lint"},
	"/api/routing/savings":                                  {Verb: "routing savings"},
	"/api/routing/shadow":                                   {Verb: "routing shadow"},
	"/api/routing/simulate":                                 {Verb: "routing simulate"},
	"/api/routing/status":                                   {Verb: "routing status"},
	"/api/routing/tiers":                                    {TODO: "routing: tier table"},
	"/api/sandbox/refusals":                                 {Verb: "sandbox refusals"},
	"/api/sandbox/refusals/allow":                           {TODO: "sandbox: allow a refused host/path"},
	"/api/scan/run":                                         {Verb: "scan"},
	"/api/sdk/credential":                                   {Verb: "sdk status"},
	"/api/sdk/credential/key":                               {Verb: "sdk use-key"},
	"/api/sdk/destination":                                  {Verb: "sdk status"},
	"/api/sdk/receiver":                                     {TODO: "sdk: OTLP receiver card"},
	"/api/search":                                           {TODO: "search: global search box"},
	"/api/security/artifacts":                               {Verb: "security scan artifacts list"},
	"/api/security/assessments":                             {Verb: "security assess box"},
	"/api/security/assessments/box-profiles":                {Verb: "security assess box profiles"},
	"/api/security/assessments/cancel":                      {TODO: "security assessments: cancel (module owned by its own subagent lane)"},
	"/api/security/assessments/delete-data":                 {TODO: "security assessments: delete data"},
	"/api/security/assessments/export":                      {TODO: "security assessments: export"},
	"/api/security/assessments/fix":                         {TODO: "security assessments: fix"},
	"/api/security/assessments/import":                      {TODO: "security assessments: import"},
	"/api/security/assessments/launch":                      {Verb: "security assess box"},
	"/api/security/assessments/model":                       {TODO: "security assessments: model setting"},
	"/api/security/assessments/plan":                        {Verb: "security assess box"},
	"/api/security/assessments/report":                      {Verb: "security assess box"},
	"/api/security/assessments/request":                     {TODO: "security assessments: request"},
	"/api/security/assessments/stop":                        {TODO: "security assessments: stop"},
	"/api/security/assessments/validate":                    {TODO: "security assessments: validate"},
	"/api/security/baseline":                                {Verb: "security baseline"},
	"/api/security/code/install":                            {Verb: "security code install"},
	"/api/security/coverage":                                {TODO: "security: coverage tab"},
	"/api/security/dast":                                    {Verb: "security dast candidates"},
	"/api/security/dast/accept":                             {Verb: "security dast accept"},
	"/api/security/dast/run":                                {TODO: "security: DAST run"},
	"/api/security/deps":                                    {Verb: "security deps status"},
	"/api/security/editor":                                  {TODO: "security: editor integration card"},
	"/api/security/exceptions":                              {Verb: "security exception list"},
	"/api/security/exceptions/revoke":                       {Verb: "security exception revoke"},
	"/api/security/findings":                                {Verb: "security findings"},
	"/api/security/findings/facets":                         {TODO: "security: findings facets"},
	"/api/security/findings/groups":                         {TODO: "security: findings groups"},
	"/api/security/findings/{id}":                           {Verb: "security explain"},
	"/api/security/findings/{id}/explain":                   {Verb: "security explain"},
	"/api/security/fix/attempts":                            {TODO: "security: fix attempts"},
	"/api/security/fix/launch":                              {TODO: "security: launch a fix agent"},
	"/api/security/fix/plan":                                {TODO: "security: fix plan"},
	"/api/security/githooks":                                {Verb: "security githooks status"},
	"/api/security/iac/install":                             {Verb: "security iac install"},
	"/api/security/import-sarif":                            {Verb: "security import-sarif"},
	"/api/security/lookup":                                  {Verb: "security lookup status"},
	"/api/security/org-notice":                              {TODO: "security: org notice"},
	"/api/security/provenance":                              {Verb: "security provenance status"},
	"/api/security/reach/go-source":                         {Verb: "security scan reach status"},
	"/api/security/reach/go-source/run":                     {TODO: "security: run Go reachability"},
	"/api/security/sbom":                                    {Verb: "security sbom"},
	"/api/security/scan":                                    {Verb: "security scan"},
	"/api/security/scan-history":                            {TODO: "security: scan history"},
	"/api/security/scanners":                                {Verb: "security scanners list"},
	"/api/security/scanners/custom":                         {Verb: "security scanners import"},
	"/api/security/scanners/custom/":                        {Verb: "security scanners remove"},
	"/api/security/scanners/db":                             {Verb: "security scan db"},
	"/api/security/scanners/trivydb":                        {Verb: "security scan trivy-db"},
	"/api/security/status":                                  {Verb: "security status"},
	"/api/security/trust":                                   {Verb: "security trust list"},
	"/api/session/":                                         {TODO: "session: session detail page and its sub-routes (predict has `observer predict`)"},
	"/api/sessions":                                         {Verb: "sessions"},
	"/api/sessions/calendar":                                {TODO: "sessions: calendar view"},
	"/api/sessions/tags":                                    {Verb: "tags list"},
	"/api/sessions/tags/manage":                             {Verb: "tags rename"},
	"/api/setup/agent/launch":                               {Verb: "setup launch"},
	"/api/setup/agent/plan":                                 {Verb: "setup launch"},
	"/api/setup/browser":                                    {TODO: "setup: browser extension setup"},
	"/api/setup/claude":                                     {Verb: "init"},
	"/api/setup/codex":                                      {Verb: "init"},
	"/api/setup/codex-hooks":                                {Verb: "init"},
	"/api/setup/hooks":                                      {Verb: "init"},
	"/api/setup/login-start":                                {TODO: "setup: start a tool's login"},
	"/api/setup/mcp":                                        {Verb: "init"},
	"/api/setup/statusline":                                 {Verb: "init"},
	"/api/setup/telemetry":                                  {Verb: "telemetry consent"},
	"/api/setup/windows-homes":                              {TODO: "setup: Windows homes (cross-OS)"},
	"/api/setup/windows-homes/apply":                        {TODO: "setup: apply Windows homes"},
	"/api/shell-wrap/apply":                                 {Verb: "shell-wrap enable"},
	"/api/shell-wrap/disable":                               {Verb: "shell-wrap disable"},
	"/api/shell-wrap/status":                                {Verb: "shell-wrap status"},
	"/api/status":                                           {Verb: "status"},
	"/api/status/scoped":                                    {TODO: "status: scoped status"},
	"/api/statusline":                                       {Verb: "statusline"},
	"/api/storage":                                          {Verb: "db stats"},
	"/api/storage/backup":                                   {Verb: "db backup"},
	"/api/storage/vacuum":                                   {Verb: "db vacuum"},
	"/api/suggest":                                          {Verb: "suggest"},
	"/api/suggest/write":                                    {TODO: "suggest: write suggestions to a file"},
	"/api/suggestions":                                      {Verb: "suggestions list"},
	"/api/suggestions/state":                                {Verb: "suggestions set"},
	"/api/tags/definitions":                                 {Verb: "tags list"},
	"/api/tasks":                                            {Verb: "tasks"},
	"/api/telemetry/notice":                                 {Verb: "telemetry show"},
	"/api/terminal/":                                        {TODO: "terminal: per-run control routes (stop has `terminals stop`)"},
	"/api/terminal/first-launch":                            {TODO: "terminal: first launch state"},
	"/api/terminal/install":                                 {Verb: "setup install"},
	"/api/terminal/installs":                                {TODO: "terminal: guided installs list"},
	"/api/terminal/installs/forget":                         {TODO: "terminal: forget an install"},
	"/api/terminal/launch":                                  {Verb: "launch"},
	"/api/terminal/launch/models":                           {TODO: "terminal: models offered at launch"},
	"/api/terminal/launch/preflight":                        {Verb: "setup preflight"},
	"/api/terminal/limits":                                  {TODO: "terminal: limits"},
	"/api/terminal/pending":                                 {Verb: "terminals ls"},
	"/api/terminal/pending/":                                {Verb: "terminals confirm"},
	"/api/terminal/policy":                                  {TODO: "terminal: launch policy editor"},
	"/api/terminal/project-policy":                          {TODO: "terminal: project policy"},
	"/api/terminal/project/":                                {TODO: "terminal: project settings"},
	"/api/terminal/runs":                                    {Verb: "terminals ls"},
	"/api/terminal/sandbox":                                 {Verb: "sandbox status"},
	"/api/terminal/sandbox/config":                          {TODO: "terminal sandbox: config editor"},
	"/api/terminal/sandbox/install-versions":                {TODO: "terminal sandbox: install versions"},
	"/api/terminal/sandbox/ptrace-seize":                    {TODO: "terminal sandbox: strace switch"},
	"/api/terminal/sandbox/readopt/attach":                  {Verb: "sandbox readopt"},
	"/api/terminal/sandbox/runs":                            {Verb: "sandbox runs"},
	"/api/terminal/sandbox/setup":                           {Verb: "sandbox setup status"},
	"/api/terminal/sandbox/setup/":                          {Verb: "sandbox setup run"},
	"/api/terminal/session/":                                {Verb: "terminals show"},
	"/api/terminal/sessions":                                {Verb: "terminals ls"},
	"/api/terminal/ssh":                                     {Verb: "ssh"},
	"/api/terminal/ssh/profiles":                            {TODO: "terminal: ssh profiles"},
	"/api/terminal/ssh/profiles/test":                       {TODO: "terminal: test an ssh profile"},
	"/api/terminal/uninstall":                               {Verb: "setup uninstall"},
	"/api/terminal/workspace-layout":                        {Exempt: "browser terminal pane layout (per-browser view state)"},
	"/api/terminal/workspace-layout/save":                   {Exempt: "browser terminal pane layout (per-browser view state)"},
	"/api/timeseries/actions":                               {TODO: "timeseries: actions series"},
	"/api/timeseries/cost":                                  {Verb: "chart spend"},
	"/api/timeseries/tokens-by-model":                       {Verb: "chart models"},
	"/api/tools":                                            {Verb: "adapters"},
	"/api/tools/breakdown":                                  {TODO: "tools: per-tool breakdown"},
	"/api/tools/launch":                                     {Verb: "launch"},
	"/api/tools/status":                                     {Verb: "adapters"},
	"/api/update/apply":                                     {Verb: "update apply"},
	"/api/update/auto-apply":                                {TODO: "update: auto-apply setting"},
	"/api/update/extension-version":                         {TODO: "update: VS Code extension version check"},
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
	"GET /api/terminal/sandbox/hosted/workspace":            {TODO: "hosted sandbox: workspace view"},
	"GET /api/terminal/sandbox/orgshell":                    {Verb: "sandbox org-shell status"},
	"GET /api/terminal/sandbox/readopt":                     {Verb: "sandbox readopt"},
	"GET /api/terminal/sandbox/returns":                     {TODO: "sandbox: returned work list"},
	"GET /api/terminal/sandbox/returns/diff":                {TODO: "sandbox: returned work diff"},
	"GET /api/terminal/sandbox/sandhold":                    {Verb: "sandbox status"},
	"GET /api/terminal/sandbox/sandhold/advise":             {TODO: "SandHold: advise card (this fork has no `sandbox targets` verb)"},
	"GET /api/terminal/sandbox/sandhold/connect":            {Verb: "sandbox connect"},
	"GET /api/terminal/sandbox/sandhold/plan":               {TODO: "SandHold: plan card"},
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
	"POST /api/terminal/sandbox/hosted/key-sources":         {TODO: "hosted sandbox: key sources"},
	"POST /api/terminal/sandbox/hosted/leftovers/delete":    {Verb: "sandbox hosted delete"},
	"POST /api/terminal/sandbox/orgshell/check":             {Verb: "sandbox org-shell check"},
	"POST /api/terminal/sandbox/orgshell/held":              {Verb: "sandbox org-shell held"},
	"POST /api/terminal/sandbox/orgshell/held/{run}/{verb}": {Verb: "sandbox org-shell resume"},
	"POST /api/terminal/sandbox/orgshell/hold-on-end":       {Verb: "sandbox org-shell hold-on-end"},
	"POST /api/terminal/sandbox/orgshell/laptop-relay":      {Verb: "sandbox org-shell opt-in"},
	"POST /api/terminal/sandbox/orgshell/login":             {Verb: "sandbox org-shell login"},
	"POST /api/terminal/sandbox/orgshell/logout":            {Verb: "sandbox org-shell logout"},
	"POST /api/terminal/sandbox/readopt/checkpoint":         {Verb: "sandbox checkpoint"},
	"POST /api/terminal/sandbox/readopt/end":                {TODO: "sandbox: end a re-adopted run"},
	"POST /api/terminal/sandbox/readopt/restore":            {Verb: "sandbox restore"},
	"POST /api/terminal/sandbox/returns/branch":             {TODO: "sandbox: returned work to a branch"},
	"POST /api/terminal/sandbox/returns/remove-copy":        {TODO: "sandbox: drop a returned copy"},
	"POST /api/terminal/sandbox/returns/remove-diff":        {TODO: "sandbox: drop a returned diff"},
	"POST /api/terminal/sandbox/returns/remove-safe-copies": {TODO: "sandbox: drop safe copies"},
	"POST /api/terminal/sandbox/sandhold/advise":            {TODO: "SandHold: advise card (this fork has no `sandbox targets` verb)"},
	"POST /api/terminal/sandbox/sandhold/connect":           {Verb: "sandbox connect"},
	"POST /api/terminal/sandbox/sandhold/connect/cancel":    {TODO: "SandHold: cancel a pending connect"},
	"POST /api/terminal/sandbox/sandhold/disconnect":        {Verb: "sandbox disconnect"},
	"POST /api/terminal/sandbox/sandhold/open":              {Verb: "sandbox open"},
	"POST /api/terminal/sandbox/sandhold/profiles/{name}/duplicate": {Verb: "sandbox profiles dup"},
	"POST /api/terminal/sandbox/sandhold/use":                       {Verb: "sandbox use"},
	"POST /api/terminal/sandbox/sandhold/use/undo":                  {TODO: "SandHold: undo use"},
	"PUT /api/sdk/sandbox/boxes/{id}/files":                         {Exempt: "SDK sandbox runtime API an app calls through the SDK, not a page"},
	"PUT /api/terminal/sandbox/sandhold/profiles/{name}":            {Verb: "sandbox profiles edit"},
}
