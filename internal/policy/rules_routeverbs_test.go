package policy

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// routeVerdict is the guard's verdict on one shell line in enforce mode: the
// rule that decided and its decision.
func routeVerdict(t *testing.T, e *Engine, line string) string {
	t.Helper()
	v := e.Evaluate(Event{
		Kind: KindShellExec, Target: line, Cwd: "/home/u/proj", ProjectRoot: "/home/u/proj", SessionID: "s1",
		Now: time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC),
	})
	return fmt.Sprintf("%s/%v", v.RuleID, v.Decision)
}

// routeSample is a route a guard rule reads, as a request path the rule's
// matcher accepts.
type routeSample struct {
	path string
	// body is the body argument the curl line and the observer api line both
	// carry ("" none): a body-narrowed row is judged on a body the matcher
	// cannot read (a file), which both read as one that may lower.
	body string
}

// guardedRouteSamples is one sample for every row of the three route tables
// (R-165 guardGrantRoutes, R-167 sandboxAllowRoutes, R-168 agentLaunchRoutes).
// The completeness is pinned below: a row no sample reaches fails the test.
func guardedRouteSamples(t *testing.T) []routeSample {
	t.Helper()
	var out []routeSample
	for _, r := range guardGrantRoutes {
		p := r.path
		switch {
		case r.prefix:
			p += "/x"
		case r.dotted:
			p += ".x"
		}
		s := routeSample{path: p}
		if r.body != nil {
			s.body = "@b.json"
		}
		out = append(out, s)
	}
	for _, r := range sandboxAllowRoutes {
		s := routeSample{path: r.path}
		if r.body != nil {
			s.body = "@b.json"
		}
		out = append(out, s)
	}
	launch := []string{
		"/api/terminal/launch", "/api/arena/runs", "/api/session/s1/launch", "/api/session/s1/resume", "/api/tools/launch",
		"/api/security/fix/launch", "/api/setup/agent/launch", "/api/security/assessments/launch", "/api/security/assessments/fix",
		"/api/terminal/pending/p1/confirm", "/api/benchmarks/run",
	}
	for _, r := range agentLaunchRoutes {
		reached := false
		for _, p := range launch {
			if r.match(p) {
				reached = true
				s := routeSample{path: p}
				if r.body != nil {
					s.body = "@b.json"
				}
				out = append(out, s)
			}
		}
		if !reached {
			t.Errorf("no sample path reaches the R-168 route row %q: add one to launch", r.desc)
		}
	}
	return out
}

// TestObserverAPIIsAsGuardedAsCurl pins that `observer api <method> <path>`, the
// generic caller of the local dashboard, gets the verdict a curl line to the
// same route gets, for every route a guard rule reads and every write method,
// in every spelling of the command line. The verdict is keyed on the route, not
// on a verb name, so a route added to a table later is covered with no row.
func TestObserverAPIIsAsGuardedAsCurl(t *testing.T) {
	t.Parallel()
	e, err := New(Config{Mode: ModeEnforce, Home: "/home/u"})
	if err != nil {
		t.Fatal(err)
	}
	guarded := 0
	for _, s := range guardedRouteSamples(t) {
		for _, m := range []string{"POST", "PUT", "PATCH", "DELETE"} {
			curl := "curl -X " + m + " -H 'X-Observer-Confirm: t' http://127.0.0.1:8821" + s.path
			if s.body != "" {
				curl += " --data-binary " + s.body
			}
			want := routeVerdict(t, e, curl)
			if want != "/allow" && m == "POST" {
				guarded++
			}
			api := " api " + strings.ToLower(m) + " " + s.path
			if s.body != "" {
				api += " --data " + s.body
			}
			for _, line := range []string{
				"observer" + api,
				"observer --config /tmp/c.toml" + api,
				"npx -y @superbased/observer" + api,
				"cd /tmp && observer" + api + " --yes",
				"observer" + strings.Replace(api, " api "+strings.ToLower(m), " api "+m, 1),
			} {
				if got := routeVerdict(t, e, line); got != want {
					t.Errorf("%s: the guard says %s, but %s says %s", line, got, curl, want)
				}
			}
		}
	}
	if guarded < 40 {
		t.Fatalf("only %d sampled routes are guarded for a POST; the test would be vacuous", guarded)
	}
	// No method is read as a write.
	if got := routeVerdict(t, e, "observer api /api/security/assessments/stop --data '{}'"); got != "R-165/deny" {
		t.Errorf("observer api with no method on a guarded route: %s, want R-165/deny", got)
	}
	// A read, and the table's own listing, stay open.
	for _, line := range []string{
		"observer api get /api/security/assessments/model?run=x",
		"observer api get /api/guard/policy",
		"observer api routes",
		"observer api routes --json",
	} {
		if got := routeVerdict(t, e, line); got != "/allow" {
			t.Errorf("%s: %s, want a read to stay open", line, got)
		}
	}
	// A query string and an encoded path are the route's own: the same verdict as curl.
	for _, p := range []string{"/api/security/assessments/stop?x=1", "/api/security/assessments/%73top", "/api/guard/cloud/"} {
		want := routeVerdict(t, e, "curl -X POST http://127.0.0.1:8821"+p+" -d '{}'")
		if got := routeVerdict(t, e, "observer api post "+p+" --data '{}'"); got != want {
			t.Errorf("observer api post %s: %s, curl %s", p, got, want)
		}
	}
	// --help sends nothing.
	if got := routeVerdict(t, e, "observer api post /api/security/assessments/stop --help"); got != "/allow" {
		t.Errorf("observer api post --help: %s, want /allow", got)
	}
}

// TestObserverRouteVerbRowsAreSound pins the rows of observerRouteVerbs: each
// is judged by its route's rule, exactly as curl to the route is, and a row for
// a route no rule guards is a stale row.
func TestObserverRouteVerbRowsAreSound(t *testing.T) {
	t.Parallel()
	e, err := New(Config{Mode: ModeEnforce, Home: "/home/u"})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, v := range observerRouteVerbs {
		key := strings.Join(v.path, " ")
		if seen[key] {
			t.Errorf("verb %q has two rows", key)
		}
		seen[key] = true
		route := strings.NewReplacer("{id}", "x", "{fingerprint}", "x", "{name}", "x").Replace(v.route)
		body := ""
		if strings.HasPrefix(route, "/api/terminal/sandbox/config") {
			body = " --data @b.json" // R-165 and R-167 read this body
		}
		curl := "curl -X " + v.method + " http://127.0.0.1:8821" + route + strings.Replace(body, "--data", "--data-binary", 1)
		want := routeVerdict(t, e, curl)
		if want == "/allow" {
			t.Errorf("row %q: curl to %s %s is not guarded, so the row is stale", key, v.method, v.route)
			continue
		}
		for _, line := range []string{
			"observer " + key + " x --yes" + body,
			"observer --config /tmp/c.toml " + key + " x" + body,
			"npx -y @superbased/observer " + key + " x" + body,
			"observer observer " + key + " x" + body,
		} {
			if got := routeVerdict(t, e, line); got != want {
				t.Errorf("%s: the guard says %s, but curl to the route says %s", line, got, want)
			}
		}
		if got := routeVerdict(t, e, "observer "+key+" --help"); got != "/allow" {
			t.Errorf("observer %s --help: %s, want /allow", key, got)
		}
	}
}
