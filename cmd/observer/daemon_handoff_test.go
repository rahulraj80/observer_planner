package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/db/dbtemplate"
	"github.com/marmutapp/superbased-observer/internal/intelligence/dashboard"
	"github.com/marmutapp/superbased-observer/internal/policy"
)

// fakeHandoffDaemon is a dashboard of one of four kinds: "same" and "other"
// speak the identity protocol (db_identity_guard.go) for this database or
// another one, "old" predates it (names nothing, refuses nothing), and
// "swapped" names this database on the probe but another one afterwards
// (the address changed hands between the probe and the work).
type fakeHandoffDaemon struct {
	srv      *httptest.Server
	pushes   atomic.Int32
	ends     atomic.Int32
	identity atomic.Int32 // requests that named this database
}

func newFakeHandoffDaemon(t *testing.T, kind, own, other string) *fakeHandoffDaemon {
	t.Helper()
	d := &fakeHandoffDaemon{}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := r.Header.Get(dashapi.DBIdentityRequestHeader)
		if want == own && own != "" {
			d.identity.Add(1)
		}
		served := ""
		switch kind {
		case "same":
			served = own
		case "other":
			served = other
		case "swapped":
			served = own
			if r.Method != http.MethodHead {
				served = other
			}
		}
		if served != "" && want != "" {
			w.Header().Set(dashapi.DBIdentityHeader, served)
			if want != served {
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": dashapi.DBMismatchCode})
				return
			}
		}
		switch r.URL.Path {
		case "/":
			w.WriteHeader(http.StatusOK)
		case "/api/enrolment/manage":
			_ = json.NewEncoder(w).Encode(map[string]any{"confirm_token": "tok"})
		case "/api/enrolment/push-now":
			d.pushes.Add(1)
			_ = json.NewEncoder(w).Encode(dashapi.PushNowReport{RowCount: 54, Message: "Pushed 54 rows"})
		case "/api/admin/restart":
			w.Header().Set(dashapi.LiveRunsHeader, "1")
			if r.Method == http.MethodPost {
				d.ends.Add(1)
				_ = json.NewEncoder(w).Encode(map[string]int{"ended_sandboxed_runs": 1})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"live_sandboxed_runs": []dashapi.LiveSandboxRun{{RunID: "r1", Tool: "claude-code", Backend: "bwrap"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeHandoffDaemon) addr() string { return strings.TrimPrefix(d.srv.URL, "http://") }

// closedHandoffAddr is a loopback address nothing listens on.
func closedHandoffAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// stubRecordEvidence sets the listen-record evidence for the test.
func stubRecordEvidence(t *testing.T, present bool) {
	t.Helper()
	saved := daemonRecordEvidence
	daemonRecordEvidence = func(string) bool { return present }
	t.Cleanup(func() { daemonRecordEvidence = saved })
}

// TestDaemonHandoffPushNow pins L-125 end to end on the CLI side: `org
// push-now` hands the push to a daemon only when it serves this database,
// over listen-record evidence present/absent x the daemon's identity
// (same / other / unknown (older daemon) / none listening / swapped after the
// probe). Every row that does not hand off pushes in this process instead.
func TestDaemonHandoffPushNow(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "throwaway", "observer.db")
	own := dashapi.DBIdentity(dbPath)
	other := dashapi.DBIdentity(filepath.Join(t.TempDir(), "live", "observer.db"))
	cases := []struct {
		name       string
		record     bool
		kind       string // "same", "other", "old", "swapped", "none"
		wantUse    bool
		wantPushed bool
	}{
		{"record absent, same database", false, "same", true, true},
		{"record present, same database", true, "same", true, true},
		{"record absent, other database (the L-125 case on a new daemon)", false, "other", false, false},
		{"record present, other database", true, "other", false, false},
		{"record absent, older daemon names nothing (the L-125 case)", false, "old", false, false},
		{"record present, older daemon names nothing", true, "old", true, true},
		{"record absent, nothing listens", false, "none", false, false},
		{"record present, nothing listens", true, "none", false, false},
		{"record absent, address changed hands after the probe", false, "swapped", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubRecordEvidence(t, tc.record)
			var d *fakeHandoffDaemon
			addr := ""
			if tc.kind == "none" {
				addr = closedHandoffAddr(t)
			} else {
				d = newFakeHandoffDaemon(t, tc.kind, own, other)
				addr = d.addr()
			}
			target := daemonHandoffFor(context.Background(), dbPath, addr)
			if target.Use != tc.wantUse {
				t.Fatalf("Use = %v (%s), want %v", target.Use, target.Reason, tc.wantUse)
			}
			if target.Listening != (tc.kind != "none") {
				t.Fatalf("Listening = %v for kind %q", target.Listening, tc.kind)
			}
			answered := false
			if target.Use {
				answered = daemonPushNow(context.Background(), target.Base, target.DBIdentity).Answered
			}
			pushed := d != nil && d.pushes.Load() > 0
			if pushed != tc.wantPushed || answered != tc.wantPushed {
				t.Fatalf("daemon pushed = %v answered = %v, want %v", pushed, answered, tc.wantPushed)
			}
			if d != nil && tc.kind != "old" && target.Use && d.identity.Load() == 0 {
				t.Fatal("the CLI never named its database to the daemon")
			}
		})
	}
}

// TestDaemonHandoffLiveRuns pins the live-run question and its end through
// the same table: a daemon serving another database is never asked, so its
// runs are neither reported nor ended.
func TestDaemonHandoffLiveRuns(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "throwaway", "observer.db")
	own := dashapi.DBIdentity(dbPath)
	other := dashapi.DBIdentity(filepath.Join(t.TempDir(), "live", "observer.db"))
	cases := []struct {
		name         string
		record       bool
		kind         string
		wantAnswered bool
		wantEnded    bool
	}{
		{"same database: asked and ended", false, "same", true, true},
		{"other database: not asked, not ended", true, "other", false, false},
		{"older daemon, no record: not asked, not ended", false, "old", false, false},
		{"older daemon, record present: asked and ended", true, "old", true, true},
		{"swapped after the probe: refused, not ended", false, "swapped", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stubRecordEvidence(t, tc.record)
			d := newFakeHandoffDaemon(t, tc.kind, own, other)
			c := handoffLiveRunsClient(func(ctx context.Context) daemonTarget {
				return daemonHandoffFor(ctx, dbPath, d.addr())
			})
			rep, err := c.query(context.Background())
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			if rep.Answered != tc.wantAnswered {
				t.Fatalf("answered = %v, want %v", rep.Answered, tc.wantAnswered)
			}
			n, err := c.end(context.Background())
			if tc.wantEnded {
				if err != nil || n != 1 {
					t.Fatalf("end = %d, %v; want 1 ended", n, err)
				}
			} else if err == nil {
				t.Fatalf("end on a daemon of another database reported success (%d)", n)
			}
			if ended := d.ends.Load() > 0; ended != tc.wantEnded {
				t.Fatalf("daemon ended runs = %v, want %v", ended, tc.wantEnded)
			}
		})
	}
}

// webDashboardRoutes is every route the dashboard serves to the web UI, read
// from the real registration: the dashboard's own reg() table plus the
// ExtraRoutes `observer start` mounts (start.go), built the same way.
func webDashboardRoutes(t *testing.T) []string {
	t.Helper()
	database, err := dbtemplate.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "observer.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	s, err := dashboard.New(dashboard.Options{DB: database})
	if err != nil {
		t.Fatal(err)
	}
	routes := s.RegisteredRoutes()
	routes = append(routes, obsRoutePatterns()...)
	for _, set := range [][]string{
		extraPatterns(hostedDashboardRoutes("", nil)),
		extraPatterns(gatesSandboxDashboardRoutes("")),
		extraPatterns(sandholdDashboardRoutes("", nil)),
		extraPatterns(sdkSandboxRoutes("", nil)),
		extraPatterns(telemetryDashboardRoutes(nil)),
	} {
		routes = append(routes, set...)
	}
	sort.Strings(routes)
	return routes
}

// findVerb resolves a verb path ("guard mcp list") in the real command tree
// and reports whether it names exactly that command.
func findVerb(root *cobra.Command, verb string) bool {
	c := root
	for _, part := range strings.Fields(verb) {
		next := dashChild(c, part)
		if next == nil {
			return false
		}
		c = next
	}
	return c != root
}

// TestDashboardWebCLIParity: every dashboard route the web UI uses has a CLI
// verb, a reasoned exemption, or a TODO row (reachable via `observer api`),
// and the TODO list never grows.
func TestDashboardWebCLIParity(t *testing.T) {
	routes := webDashboardRoutes(t)
	if len(routes) < 400 {
		t.Fatalf("only %d routes found; the walk would be vacuous", len(routes))
	}
	root := newRootCmd()
	seen := map[string]bool{}
	todo := 0
	for _, r := range routes {
		seen[r] = true
		p, ok := dashboardWebParity[r]
		if !ok {
			t.Errorf("dashboard route %q has no CLI verb: add a verb (one dashVerbs row in daemon_handoff.go) and a parity row, or a reasoned exemption", r)
			continue
		}
		set := 0
		for _, v := range []string{p.Verb, p.Exempt, p.TODO} {
			if strings.TrimSpace(v) != "" {
				set++
			}
		}
		if set != 1 {
			t.Errorf("row %q must set exactly one of Verb, Exempt, TODO", r)
		}
		if p.Verb == "" && len(p.Also) > 0 {
			t.Errorf("row %q sets Also without Verb", r)
		}
		for _, v := range p.names() {
			if !findVerb(root, v) {
				t.Errorf("row %q names `observer %s`, which is not in the command tree", r, v)
			}
		}
		if p.TODO != "" {
			todo++
		}
	}
	for r := range dashboardWebParity {
		if !seen[r] {
			t.Errorf("row %q names a route the dashboard does not register (stale row)", r)
		}
	}
	if todo > webParityTODOMax {
		t.Errorf("%d TODO rows, more than webParityTODOMax %d: a new route needs a verb, not a TODO", todo, webParityTODOMax)
	}
	if todo < webParityTODOMax {
		t.Errorf("%d TODO rows, fewer than webParityTODOMax %d: lower the ratchet", todo, webParityTODOMax)
	}
}

// TestDashVerbsCallTheirRoute: every named dashboard verb calls a route the
// dashboard registers (so it reads the page's own data source), and its row
// in the parity table points back at it.
func TestDashVerbsCallTheirRoute(t *testing.T) {
	routes := map[string]bool{}
	for _, r := range webDashboardRoutes(t) {
		routes[r] = true
	}
	for _, v := range dashVerbs {
		method, path := v.routePath()
		var pattern string
		switch {
		case routes[method+" "+path]:
			pattern = method + " " + path
		case routes[path]:
			pattern = path
		default:
			// A bare subtree registration ("/api/action/") serves "/api/action/{id}".
			if i := strings.Index(path, "{"); i > 0 && routes[path[:i]] {
				pattern = path[:i]
			}
		}
		if pattern == "" {
			t.Errorf("verb %q calls %s %s, which the dashboard does not register", v.Path, method, path)
			continue
		}
		if row := dashboardWebParity[pattern]; !row.has(v.Path) {
			t.Errorf("verb %q calls %q but that route's parity row names %q", v.Path, pattern, row.names())
		}
	}
}

// extraPatterns lists the patterns of a set of ExtraRoutes.
func extraPatterns(rs []dashapi.ExtraRoute) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Pattern)
	}
	return out
}

// TestDashVerbExitCodesAndRequests pins what a named verb sends and how the
// daemon's answer maps onto the exit code (0 ok, 1 refused, 2 usage).
func TestDashVerbExitCodesAndRequests(t *testing.T) {
	type call struct{ method, path, body string }
	var got []call
	status := 200
	orig := dashCall
	t.Cleanup(func() { dashCall = orig })
	dashCall = func(_ context.Context, _ string, method, path string, body []byte) (dashResponse, error) {
		got = append(got, call{method, path, string(body)})
		return dashResponse{Status: status, Body: []byte(`{"ok":true}`)}, nil
	}
	run := func(args ...string) error {
		root := newRootCmd()
		root.SetArgs(args)
		root.SetOut(&strings.Builder{})
		root.SetErr(&strings.Builder{})
		return root.Execute()
	}
	exitOf := func(err error) int {
		if err == nil {
			return 0
		}
		var ec exitErr
		if errors.As(err, &ec) {
			return int(ec)
		}
		return -1
	}
	cases := []struct {
		args   []string
		status int
		exit   int
		want   *call
	}{
		{args: []string{"remote", "sessions", "revoke", "fp1"}, exit: 2},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 200, exit: 0, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 403, exit: 4, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 401, exit: 4, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 409, exit: 4, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 404, exit: 3, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 400, exit: 1, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 503, exit: 5, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"notifications", "set", "a", "b", "--action", "read"}, status: 200, exit: 0, want: &call{"POST", "/api/notifications/state", `{"action":"read","ids":["a","b"]}`}},
		{args: []string{"notifications", "set"}, exit: 2},
		{args: []string{"actions", "show", "x/y"}, status: 200, exit: 0, want: &call{"GET", "/api/action/x%2Fy", ""}},
		{args: []string{"analysis", "headline", "--days", "7"}, status: 200, exit: 0, want: &call{"GET", "/api/analysis/headline?days=7", ""}},
		{args: []string{"api", "get", "/api/status"}, status: 200, exit: 0, want: &call{"GET", "/api/status", ""}},
		{args: []string{"api", "get", "status"}, exit: 2},
		{args: []string{"api", "delete", "/api/sdk/apps/x"}, exit: 2},
		{args: []string{"api", "post", "/api/config/reload"}, status: 500, exit: 5, want: &call{"POST", "/api/config/reload", `{}`}},
		{args: []string{"api", "get", "/api/nope"}, status: 404, exit: 3, want: &call{"GET", "/api/nope", ""}},
		{args: []string{"api", "put", "/api/guard/policy"}, status: 403, exit: 4, want: &call{"PUT", "/api/guard/policy", `{}`}},
	}
	for _, tc := range cases {
		got = nil
		status = tc.status
		if e := exitOf(run(tc.args...)); e != tc.exit {
			t.Errorf("%v: exit %d, want %d", tc.args, e, tc.exit)
		}
		switch {
		case tc.want == nil && len(got) != 0:
			t.Errorf("%v: sent %v, want nothing sent", tc.args, got)
		case tc.want != nil && (len(got) != 1 || got[0] != *tc.want):
			t.Errorf("%v: sent %v, want %v", tc.args, got, *tc.want)
		}
	}
}

// TestEveryDashVerbSendsItsRoute runs EVERY named dashboard verb once (T10b)
// with placeholder arguments against a stubbed daemon and checks it sends its
// route's method to its route's path (arguments filled in, path-escaped); a
// destructive verb without --yes and a body-replacing save without a body
// both exit 2 and send nothing.
func TestEveryDashVerbSendsItsRoute(t *testing.T) {
	type call struct{ method, path string }
	var got []call
	orig, origHosted := dashCall, hostedActive
	t.Cleanup(func() { dashCall, hostedActive = orig, origHosted })
	hostedActive = func(context.Context, string) bool { return true } // the hosted group's own gate, not the route's
	dashCall = func(_ context.Context, _ string, method, path string, _ []byte) (dashResponse, error) {
		got = append(got, call{method, path})
		return dashResponse{Status: 200, Body: []byte(`{}`)}, nil
	}
	run := func(args ...string) error {
		root := newRootCmd()
		root.SetArgs(args)
		root.SetOut(&strings.Builder{})
		root.SetErr(&strings.Builder{})
		return root.Execute()
	}
	for _, v := range dashVerbs {
		method, route := v.routePath()
		args := strings.Fields(v.Path)
		want := route
		for i, a := range v.Args {
			name := strings.TrimSuffix(a, "...")
			val := fmt.Sprintf("a%d", i)
			args = append(args, val)
			want = strings.ReplaceAll(want, "{"+name+"}", val)
		}
		if method != http.MethodGet {
			if v.NeedsBody {
				got = nil
				if err := run(append(append([]string(nil), args...), "--yes")...); err == nil || len(got) != 0 {
					t.Errorf("%s: a body-replacing save without a body must exit 2 and send nothing (err %v, sent %v)", v.Path, err, got)
				}
			}
			args = append(args, "--data", `{"t10b":1}`)
		}
		if v.Destructive {
			got = nil
			if err := run(args...); err == nil || len(got) != 0 {
				t.Errorf("%s: without --yes must exit 2 and send nothing (err %v, sent %v)", v.Path, err, got)
			}
			args = append(args, "--yes")
		}
		got = nil
		if err := run(args...); err != nil {
			t.Errorf("%s %v: %v", v.Path, args, err)
			continue
		}
		if len(got) != 1 {
			t.Errorf("%s: sent %d requests, want 1", v.Path, len(got))
			continue
		}
		p, _, _ := strings.Cut(got[0].path, "?")
		if got[0].method != method || p != want {
			t.Errorf("%s: sent %s %s, want %s %s", v.Path, got[0].method, p, method, want)
		}
	}
}

// secAssessRunner runs one verb line against a stubbed daemon answering resp
// and returns what it sent, its stdout, its stderr and its exit code.
func secAssessRunner(t *testing.T, resp dashResponse, args ...string) (sent []string, stdout, stderr string, exit int) {
	t.Helper()
	orig := dashCall
	t.Cleanup(func() { dashCall = orig })
	dashCall = func(_ context.Context, _ string, method, path string, body []byte) (dashResponse, error) {
		sent = append(sent, method+" "+path+" "+string(body))
		return resp, nil
	}
	root := newRootCmd()
	var out, errb strings.Builder
	root.SetArgs(args)
	root.SetOut(&out)
	root.SetErr(&errb)
	if err := root.Execute(); err != nil {
		var ec exitErr
		if !errors.As(err, &ec) {
			t.Fatalf("%v: %v", args, err)
		}
		exit = int(ec)
	}
	return sent, out.String(), errb.String(), exit
}

// TestSecurityAssessVerbsGuards pins what the ten assessment verbs refuse
// before they send anything: a change that stops, deletes, withdraws or launches
// without --yes, and a run verb without its run, both exit 2 and send nothing.
func TestSecurityAssessVerbsGuards(t *testing.T) {
	ok := dashResponse{Status: 200, Body: []byte(`{"ok":true}`)}
	for _, line := range []string{
		"security assess cancel r1",
		"security assess delete-data r1",
		"security assess stop r1",
		"security assess fix r1 --item i2 --prompt-sha256 ab",
	} {
		sent, _, stderr, exit := secAssessRunner(t, ok, strings.Fields(line)...)
		if exit != 2 || len(sent) != 0 || !strings.Contains(stderr, "--yes") {
			t.Errorf("%q without --yes: exit %d, sent %v, stderr %q; want exit 2, nothing sent, a --yes hint", line, exit, sent, stderr)
		}
	}
	for _, line := range []string{
		"security assess cancel --yes",
		"security assess delete-data --yes",
		"security assess stop --yes",
		"security assess fix --yes",
		"security assess export",
		"security assess fix-plan",
		"security assess import",
		"security assess model",
		"security assess validate",
		"security assess request",
	} {
		sent, _, _, exit := secAssessRunner(t, ok, strings.Fields(line)...)
		if exit != 2 || len(sent) != 0 {
			t.Errorf("%q without its run: exit %d, sent %v; want exit 2, nothing sent", line, exit, sent)
		}
	}
	// A blank run is not a run.
	if sent, _, _, exit := secAssessRunner(t, ok, "security", "assess", "stop", "  ", "--yes"); exit != 2 || len(sent) != 0 {
		t.Errorf("a blank run: exit %d, sent %v; want exit 2, nothing sent", exit, sent)
	}
	// A run id with path or query characters is escaped into the body, never
	// into the route: these verbs carry the run in a JSON body or one query value.
	sent, _, _, exit := secAssessRunner(t, ok, "security", "assess", "model", "r1&since=x#y")
	if exit != 0 || len(sent) != 1 || sent[0] != "GET /api/security/assessments/model?run=r1%26since%3Dx%23y " {
		t.Errorf("a run id with query characters: exit %d, sent %v", exit, sent)
	}
}

// TestSecurityAssessVerbsExitCodes pins the exit codes and where the answer
// goes: a refusal keeps the daemon's body on stdout and only the status on
// stderr (a finding's words must not reach a log), and a launch the daemon
// holds for a human is exit 6, not a success.
func TestSecurityAssessVerbsExitCodes(t *testing.T) {
	const body = `{"error":"the model holds the secret-finding-words","code":"not_validated"}`
	sent, stdout, stderr, exit := secAssessRunner(t, dashResponse{Status: 409, Body: []byte(body)}, "security", "assess", "import", "r1")
	if exit != 4 || len(sent) != 1 {
		t.Fatalf("a 409: exit %d, sent %v; want exit 4 (refused) after one call", exit, sent)
	}
	if !strings.Contains(stdout, "secret-finding-words") || strings.Contains(stderr, "secret-finding-words") || !strings.Contains(stderr, "HTTP 409") {
		t.Errorf("a 409: stdout %q, stderr %q; want the body on stdout, only the status on stderr", stdout, stderr)
	}
	// A text answer (an http.Error line) is kept byte for byte.
	_, stdout, _, exit = secAssessRunner(t, dashResponse{Status: 404, Body: []byte("unknown run\n")}, "security", "assess", "model", "nope")
	if exit != 3 || stdout != "unknown run\n" {
		t.Errorf("an unknown run: exit %d, stdout %q; want exit 3 (not found) and the text kept", exit, stdout)
	}

	held := dashResponse{Status: 202, Body: []byte(`{"code":"confirm_required","message":"an agent asked for this launch","pending":{"id":"pend-1"}}`)}
	_, stdout, stderr, exit = secAssessRunner(t, held, "security", "assess", "fix", "r1", "--item", "i2", "--prompt-sha256", "ab", "--yes")
	if exit != 6 || !strings.Contains(stdout, "pend-1") || !strings.Contains(stderr, "terminals confirm") || !strings.Contains(stderr, "nothing has started") {
		t.Errorf("a held fix: exit %d, stdout %q, stderr %q; want exit 6, the hold on stdout, how to confirm on stderr", exit, stdout, stderr)
	}
	// A held answer is never written to --output as if it were the download.
	out := filepath.Join(t.TempDir(), "held.json")
	_, _, _, exit = secAssessRunner(t, held, "security", "assess", "export", "r1", "--format", "json", "-o", out)
	if exit != 6 {
		t.Errorf("a held answer under --output: exit %d, want 6", exit)
	}
	if _, err := os.Stat(out); err == nil {
		t.Errorf("a held answer was written to --output")
	}
	// Any other 202 is a success.
	if _, _, _, exit = secAssessRunner(t, dashResponse{Status: 202, Body: []byte(`{"accepted":true}`)}, "security", "assess", "import", "r1"); exit != 0 {
		t.Errorf("a plain 202: exit %d, want 0", exit)
	}
	// A download goes to --output (owner-only) and its size to stderr, not its words.
	out = filepath.Join(t.TempDir(), "report.md")
	_, stdout, stderr, exit = secAssessRunner(t, dashResponse{Status: 200, Body: []byte("# threat model\nsecret-finding-words\n"), Type: "text/plain"}, "security", "assess", "export", "r1", "--format", "md", "-o", out)
	if exit != 0 || stdout != "" || strings.Contains(stderr, "secret-finding-words") {
		t.Errorf("an export to a file: exit %d, stdout %q, stderr %q; want exit 0 and the words only in the file", exit, stdout, stderr)
	}
	if b, err := os.ReadFile(out); err != nil || !strings.Contains(string(b), "secret-finding-words") {
		t.Errorf("the export file: %q, %v", b, err)
	}
	if fi, err := os.Stat(out); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("the export file mode: %v, %v; want 0600", fi, err)
	}
}

// guardEngine is the enforce-mode guard, built once: an engine reads no state
// from the verdicts it gives.
var (
	guardEngineOnce sync.Once
	guardEngineVal  *policy.Engine
	guardEngineErr  error
)

// guardVerdict is the enforce-mode guard's verdict on one shell command: the
// rule that decided and its decision ("" and 0 when nothing matched).
func guardVerdict(t *testing.T, line string) (string, policy.Decision) {
	t.Helper()
	guardEngineOnce.Do(func() {
		guardEngineVal, guardEngineErr = policy.New(policy.Config{Mode: policy.ModeEnforce, Home: "/home/u"})
	})
	if guardEngineErr != nil {
		t.Fatal(guardEngineErr)
	}
	v := guardEngineVal.Evaluate(policy.Event{Kind: policy.KindShellExec, Target: line, Cwd: "/home/u/p", ProjectRoot: "/home/u/p", SessionID: "s1"})
	return v.RuleID, v.Decision
}

// routePlaceholder is a "{name}" segment of a verb's route.
var routePlaceholder = regexp.MustCompile(`\{[^}]*\}`)

// TestEveryDashVerbIsAsGuardedAsItsRoute pins that no dashboard verb is an
// easier way to send a request than curl to the route the verb declares. The
// daemon's routes check no caller of their own for the writes R-165 and R-167
// guard and for the launches R-168 asks about (the guard is the check), and a
// named verb sends the same request through the daemon. So for EVERY dashVerb,
// in every spelling of the command line, the guard's verdict on the verb must
// be the verdict it gives curl to the verb's route. A new verb on a guarded
// route with no row in policy.observerRouteVerbs fails here, and a route
// guard row added later is held against every verb already on the route.
func TestEveryDashVerbIsAsGuardedAsItsRoute(t *testing.T) {
	guarded := 0
	for _, v := range dashVerbs {
		method, route := v.routePath()
		route = routePlaceholder.ReplaceAllString(route, "x")
		curl := `curl -X ` + method + ` -H 'Content-Type: application/json' -H 'X-Observer-Confirm: t' http://127.0.0.1:8821` + route + ` -d '{"run":"x"}'`
		wantRule, wantDecision := guardVerdict(t, curl)
		if wantRule != "" {
			guarded++
		}
		line := v.Path
		for range v.Args {
			line += " x"
		}
		if v.Destructive {
			line += " --yes"
		}
		if method != "GET" {
			line += ` --data '{"run":"x"}'`
		}
		for _, cmd := range []string{
			"observer " + line,
			"observer --config /tmp/c.toml " + line,
			"npx -y @superbased/observer " + line,
			"cd /tmp && observer " + line,
		} {
			rule, decision := guardVerdict(t, cmd)
			if rule != wantRule || decision != wantDecision {
				t.Errorf("%s: the guard answers %s/%v, but curl to %s %s answers %s/%v (add the verb to observerRouteVerbs in internal/policy/rules_routeverbs.go)", cmd, rule, decision, method, v.Route, wantRule, wantDecision)
				break
			}
		}
	}
	if guarded < 30 {
		t.Fatalf("only %d of %d dashboard verbs are on a guarded route; the test would be vacuous", guarded, len(dashVerbs))
	}
	// The verbs this test was written for must be refused or asked, not merely equal.
	for line, want := range map[string]string{
		"observer security assess stop 3fa9c2d17b0e4a56 --yes":        "R-165",
		"observer security assess delete-data 3fa9c2d17b0e4a56 --yes": "R-165",
		"observer security assess cancel 3fa9c2d17b0e4a56 --yes":      "R-165",
		"observer security assess request pentest_local":              "R-165",
		"observer security assess fix 3fa9c2d17b0e4a56 --yes":         "R-168",
		"observer sdk apps approve app1":                              "R-165",
		"observer guard policy set --content x=1 --yes":               "R-165",
		"observer session launch s1":                                  "R-168",
		"observer security fix launch --finding f1 --yes":             "R-168",
		"observer sandbox refusal-allow --id 7 --yes":                 "R-167",
		"observer api post /api/guard/policy --data '{}'":             "R-165",
		"observer api post /api/security/fix/launch":                  "R-168",
	} {
		if rule, _ := guardVerdict(t, line); rule != want {
			t.Errorf("%q: the guard's rule is %q, want %q", line, rule, want)
		}
	}
}

// TestDashExitCodeMapping pins the shared exit-code scheme (dashExitCodesHelp):
// every HTTP status class and every no-answer failure maps to the code shctl
// uses, and a held launch keeps 6.
func TestDashExitCodeMapping(t *testing.T) {
	for status, want := range map[int]int{
		200: 0, 204: 0, 400: 1, 422: 1, 413: 1, 404: 3, 410: 3,
		401: 4, 403: 4, 409: 4, 423: 4, 429: 4, 500: 5, 502: 5, 503: 5, 504: 5,
	} {
		if got := dashExitForStatus(status); got != want {
			t.Errorf("HTTP %d: exit %d, want %d", status, got, want)
		}
	}
	refused := &url.Error{Op: "Post", URL: "http://127.0.0.1:1/api/x", Err: syscall.ECONNREFUSED}
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"connection refused":      {refused, 5},
		"timeout":                 {context.DeadlineExceeded, 5},
		"no daemon":               {&dashCallError{dashExitUpstream, errors.New("no running Observer daemon")}, 5},
		"another database":        {&dashCallError{dashExitRefused, errors.New("another database")}, 4},
		"wrapped no daemon":       {fmt.Errorf("x: %w", &dashCallError{dashExitUpstream, errors.New("y")}), 5},
		"a local failure":         {errors.New("bad config"), 1},
		"wrapped refused connect": {fmt.Errorf("the server did not answer: %w", refused), 5},
	} {
		if got := dashErrExit(tc.err); got != tc.want {
			t.Errorf("%s: exit %d, want %d", name, got, tc.want)
		}
	}
	if dashExitHeld != 6 {
		t.Errorf("dashExitHeld = %d, want 6 (observer launch's held code)", dashExitHeld)
	}
}

// ---- T18 (Rahul 2026-12-07, "anything that we do on console, we should
// also be able to do via the web UI"): a static scan of a web app's
// TypeScript sources that answers whether the app calls a route. It accepts
// the ways the apps spell a call: the whole path as a literal, a template
// with the ids filled in, or a base constant plus the rest. Test files,
// declaration files and dev mocks do not count. (The private repo keeps this
// as internal/webscan.)

// webSources is one web app's non-test sources and the path literals in them.
type webSources struct {
	Root  string
	files map[string]string   // file -> content
	lits  map[string][]string // file -> normalized path literals
	all   map[string]bool     // every normalized path literal
}

// webPathLit captures a quoted or backtick string that starts like a path.
var webPathLit = regexp.MustCompile("[\"'`](/[A-Za-z0-9_][^\"'`\\s]*)")

// webTemplateHole is one ${...} of a template literal.
var webTemplateHole = regexp.MustCompile(`\$\{[^}]*\}`)

// routeHole is one {name} of a Go route pattern.
var routeHole = regexp.MustCompile(`\{[^}]*\}`)

// normWebPath turns a literal into the comparable form: holes as {}, no query.
func normWebPath(s string) string {
	s = webTemplateHole.ReplaceAllString(s, "{}")
	// A hole with a nested template (`${qs ? `?${qs}` : ""}`) ends the
	// capture inside the hole: keep the path before it.
	if i := strings.Index(s, "${"); i >= 0 {
		s = s[:i]
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	return s
}

// loadWebScan reads dir (relative to this package) recursively.
func loadWebScan(dir string) (*webSources, error) {
	w := &webSources{Root: dir, files: map[string]string{}, lits: map[string][]string{}, all: map[string]bool{}}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" || d.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		n := d.Name()
		if !(strings.HasSuffix(n, ".ts") || strings.HasSuffix(n, ".tsx")) ||
			strings.Contains(n, ".test.") || strings.HasPrefix(n, "devmock") || strings.HasSuffix(n, ".d.ts") {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		w.files[rel] = string(b)
		for _, m := range webPathLit.FindAllStringSubmatch(string(b), -1) {
			l := normWebPath(m[1])
			w.lits[rel] = append(w.lits[rel], l)
			w.all[l] = true
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(w.files) < 20 {
		return nil, fmt.Errorf("web scan: only %d source files under %s; the scan would be vacuous", len(w.files), dir)
	}
	return w, nil
}

// webRoutePath strips the method of "METHOD /path" and returns the path with
// every {name} as {}.
func webRoutePath(route string) string {
	p := route
	if _, rest, ok := strings.Cut(route, " "); ok && !strings.HasPrefix(route, "/") {
		p = rest
	}
	return routeHole.ReplaceAllString(p, "{}")
}

// Callers reports the files that call route (empty: none does). strip is a
// base prefix the app leaves out of its literals (the staff console's
// request("GET", "/api/log") is /staff/api/log).
func (w *webSources) Callers(route, strip string) []string {
	n := webRoutePath(route)
	if strip != "" {
		n = strings.TrimPrefix(n, strip)
	}
	var out []string
	subtree := strings.HasSuffix(n, "/")
	for f, lits := range w.lits {
		if w.fileCalls(f, lits, n, subtree) {
			out = append(out, f)
		}
	}
	return out
}

func (w *webSources) fileCalls(f string, lits []string, n string, subtree bool) bool {
	for _, l := range lits {
		l2 := strings.TrimSuffix(l, "/")
		n2 := strings.TrimSuffix(n, "/")
		switch {
		case l2 == n2:
			return true
		case subtree && strings.HasPrefix(l, n):
			// A bare subtree registration ("/api/session/") serves every
			// path under it.
			return true
		case strings.Contains(l2, "{}") && holeMatch(l2, n2):
			return true
		case strings.Count(l2, "/") >= 3 && strings.HasPrefix(n2, l2+"/"):
			// A base constant: the rest of the route's fixed segments must
			// be spelled in the same file, or as a quoted string in another
			// (a client that takes the action word as an argument).
			ok := true
			for _, seg := range strings.Split(strings.TrimPrefix(n2, l2), "/") {
				if seg == "" || seg == "{}" {
					continue
				}
				if !segSpelled(w.files[f], seg) && !w.quotedInImporter(f, seg) {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	return false
}

// holeMatch reports whether the literal lit (holes as {}) spells route n
// (holes as {}): segment by segment, a hole on either side matches anything.
func holeMatch(lit, n string) bool {
	a, b := strings.Split(lit, "/"), strings.Split(n, "/")
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] == b[i] || a[i] == "{}" || b[i] == "{}" {
			continue
		}
		// A segment with a hole inside ("{}.json") matches by its fixed parts.
		if strings.Contains(a[i], "{}") {
			re := regexp.QuoteMeta(a[i])
			re = strings.ReplaceAll(re, `\{\}`, `[^/]*`)
			if regexp.MustCompile("^" + re + "$").MatchString(b[i]) {
				continue
			}
		}
		return false
	}
	return true
}

// segSpelled reports whether src spells seg as a whole path segment or
// string: "/hold" inside "/holds" does not count.
func segSpelled(src, seg string) bool {
	re := regexp.MustCompile("[/\"'`]" + regexp.QuoteMeta(seg) + "([/\"'`?$]|$)")
	return re.MatchString(src)
}

// importRe captures an import specifier.
var importRe = regexp.MustCompile(`(?:from|import)\s*\(?\s*["']([^"']+)["']`)

// quotedInImporter reports whether seg is a quoted string in a file that
// imports f ("@/lib/x" or a relative "./x", resolved against the importer).
func (w *webSources) quotedInImporter(f, seg string) bool {
	mod := strings.TrimSuffix(strings.TrimSuffix(f, ".tsx"), ".ts")
	for g, c := range w.files {
		if g == f || !(strings.Contains(c, `"`+seg+`"`) || strings.Contains(c, "'"+seg+"'")) {
			continue
		}
		for _, m := range importRe.FindAllStringSubmatch(c, -1) {
			spec := strings.TrimSuffix(strings.TrimSuffix(m[1], ".tsx"), ".ts")
			switch {
			case strings.HasPrefix(spec, "@/"):
				spec = spec[2:]
			case strings.HasPrefix(spec, "."):
				spec = path.Join(path.Dir(g), spec)
			default:
				continue
			}
			if spec == mod || spec+"/index" == mod {
				return true
			}
		}
	}
	return false
}

// loadWebSources reads one web app's sources for the scans.
func loadWebSources(t *testing.T, dir string) *webSources {
	t.Helper()
	w, err := loadWebScan(dir)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// cliwebtwin_test.go: the reverse of the T10 parity tests (T18, Rahul
// 2026-12-07: "anything that we do on console, we should also be able to do
// via the web UI"). Every `observer` verb has a web twin, a written
// exemption, or a counted TODO:
//
//   - a route verb (dashverbs.go, or a verb a webparity.go row names) has a
//     twin when the web app CALLS its route: web/src for the dashboard,
//     webcloud/src for the Observer Cloud console. The scan reads the
//     TypeScript sources, so a route only the CLI calls fails here;
//   - any other verb needs a cliWebTwins row: the page that does the same
//     thing (the page file must call the row's route), or an exemption of
//     an allowed kind, or a TODO (cliWebTwinTODOMax only shrinks);
//   - the generic callers (`observer api`, `org-console call` where it exists) are exempt
//     only while every route they can reach has a page or an exemption.

// webAppDirs are the sources the scans read, relative to this package.
const (
	dashWebSrc  = "../../web/src"
	cloudWebSrc = "../../webcloud/src"
)

// cliLeaves walks the command tree and returns every leaf verb path (no
// subcommands), without the deprecated `observer observer` alias tree and
// cobra's own help/completion.
func cliLeaves(root *cobra.Command) []string {
	var out []string
	var walk func(c *cobra.Command, path string)
	walk = func(c *cobra.Command, path string) {
		for _, k := range c.Commands() {
			if k.Name() == "help" || k.Name() == "completion" || k.Deprecated != "" {
				continue
			}
			p := strings.TrimSpace(path + " " + k.Name())
			if len(k.Commands()) == 0 {
				out = append(out, p)
				continue
			}
			walk(k, p)
		}
	}
	walk(root, "")
	sort.Strings(out)
	return out
}

// verbRoutes maps every route verb to the routes the parity tables tie it
// to (a verb may serve several rows, e.g. a page's read and its save).
func verbRoutes() map[string][]string {
	out := map[string][]string{}
	for _, v := range dashVerbs {
		m, p := v.routePath()
		out[v.Path] = append(out[v.Path], m+" "+p)
	}
	for r, row := range dashboardWebParity {
		for _, v := range row.names() {
			out[v] = append(out[v], r)
		}
	}
	for r, row := range cloudPortalWebParity {
		if row.Verb != "" {
			out[row.Verb] = append(out[row.Verb], r)
		}
	}
	return out
}

// webAppFor picks the app that serves route.
func webAppFor(route string, dash, cloud *webSources) *webSources {
	if isCloudConsoleRoute(route) {
		return cloud
	}
	return dash
}

// TestEveryCLIVerbHasAWebTwin: the T18 parity test of the `observer` tree
// (the org console and its web app, web2, are private-only).
func TestEveryCLIVerbHasAWebTwin(t *testing.T) {
	dash := loadWebSources(t, dashWebSrc)
	cloud := loadWebSources(t, cloudWebSrc)
	root := newRootCmd()
	leaves := cliLeaves(root)
	if len(leaves) < 500 {
		t.Fatalf("only %d leaf verbs; the walk would be vacuous", len(leaves))
	}
	routes := verbRoutes()
	isLeaf := map[string]bool{}
	todo := 0
	for _, v := range leaves {
		isLeaf[v] = true
		row, hasRow := cliWebTwins[v]
		if hasRow {
			if msg := row.check(); msg != "" {
				t.Errorf("cliWebTwins[%q]: %s", v, msg)
				continue
			}
			switch {
			case row.TODO != "":
				todo++
			case row.Page != "":
				app := webAppFor(row.Route, dash, cloud)
				if _, err := os.Stat(filepath.Join(app.Root, row.Page)); err != nil {
					t.Errorf("cliWebTwins[%q] names page %s, which does not exist under %s", v, row.Page, app.Root)
				} else if len(app.Callers(row.Route, "")) == 0 {
					t.Errorf("cliWebTwins[%q]: no file of %s calls %s, so page %s cannot", v, app.Root, row.Route, row.Page)
				}
			}
			continue
		}
		rs, isRouteVerb := routes[v]
		if !isRouteVerb {
			t.Errorf("`observer %s` has no web twin: add a cliWebTwins row (cliwebtwins.go) naming the page that does the same thing, or an exemption of an allowed kind", v)
			continue
		}
		called := false
		for _, r := range rs {
			if len(webAppFor(r, dash, cloud).Callers(r, "")) > 0 {
				called = true
				break
			}
		}
		if !called {
			t.Errorf("`observer %s` calls %v, which no web page calls: give the route a page, or add a cliWebTwins row", v, rs)
		}
	}
	for v := range cliWebTwins {
		if !isLeaf[v] && routes[v] == nil {
			t.Errorf("cliWebTwins row %q names no leaf verb of the command tree (stale row)", v)
		}
	}
	if todo != cliWebTwinTODOMax {
		t.Errorf("%d TODO rows, cliWebTwinTODOMax is %d: lower the ratchet when a twin lands, never raise it", todo, cliWebTwinTODOMax)
	}
}

// TestGenericCallersReachOnlyTwinnedRoutes: `observer api <method> <path>`
// is exempt as a generic caller only while every dashboard route it can
// reach that a verb names has a page; a route with no verb is a T10
// exemption (the SPA shell, an event stream, an ingest endpoint), so the
// browser or a program is its only caller by design.
func TestGenericCallersReachOnlyTwinnedRoutes(t *testing.T) {
	dash := loadWebSources(t, dashWebSrc)
	cloud := loadWebSources(t, cloudWebSrc)
	for r, row := range dashboardWebParity {
		if row.Verb == "" {
			if row.Exempt == "" {
				t.Errorf("dashboard route %q has neither a verb nor an exemption", r)
			}
			continue
		}
		if len(webAppFor(r, dash, cloud).Callers(r, "")) > 0 {
			continue
		}
		if routeTwinNoted(row.names()) {
			continue
		}
		t.Errorf("`observer api` reaches %s (verbs %v), which no web page calls: the generic-caller exemption needs a page for it", r, row.names())
	}
}

// routeTwinNoted reports whether one of a route's verbs has a cliWebTwins
// row (its page, its exemption or its TODO speaks for the route).
func routeTwinNoted(verbs []string) bool {
	for _, v := range verbs {
		if _, ok := cliWebTwins[v]; ok {
			return true
		}
	}
	return false
}

func hasString(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// TestCLIWebTwinRowsAreSound: each row sets exactly one of Page, Exempt,
// TODO; an exemption names an allowed kind; a page row names its route.
func TestCLIWebTwinRowsAreSound(t *testing.T) {
	for v, row := range cliWebTwins {
		if msg := row.check(); msg != "" {
			t.Errorf("cliWebTwins[%q]: %s", v, msg)
		}
	}
}

// isCloudConsoleRoute reports whether route is the Observer Cloud console's
// (webcloud): /portal, /connect or its root. cloudConsoleRoute says the same
// in cloudparity_test.go, which an sbo_omit_cloud_intelligence build leaves out.
func isCloudConsoleRoute(route string) bool {
	p := route
	if _, rest, ok := strings.Cut(route, " "); ok {
		p = rest
	}
	return strings.HasPrefix(p, "/portal") || strings.HasPrefix(p, "/connect") || p == "/{$}"
}
