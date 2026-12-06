package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/db/dbtemplate"
	"github.com/marmutapp/superbased-observer/internal/intelligence/dashboard"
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
		{args: []string{"remote", "sessions", "revoke", "fp1", "--yes"}, status: 403, exit: 1, want: &call{"DELETE", "/api/remote/sessions/fp1", `{}`}},
		{args: []string{"notifications", "set", "a", "b", "--action", "read"}, status: 200, exit: 0, want: &call{"POST", "/api/notifications/state", `{"action":"read","ids":["a","b"]}`}},
		{args: []string{"notifications", "set"}, exit: 2},
		{args: []string{"actions", "show", "x/y"}, status: 200, exit: 0, want: &call{"GET", "/api/action/x%2Fy", ""}},
		{args: []string{"analysis", "headline", "--days", "7"}, status: 200, exit: 0, want: &call{"GET", "/api/analysis/headline?days=7", ""}},
		{args: []string{"api", "get", "/api/status"}, status: 200, exit: 0, want: &call{"GET", "/api/status", ""}},
		{args: []string{"api", "get", "status"}, exit: 2},
		{args: []string{"api", "delete", "/api/sdk/apps/x"}, exit: 2},
		{args: []string{"api", "post", "/api/config/reload"}, status: 500, exit: 1, want: &call{"POST", "/api/config/reload", `{}`}},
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
