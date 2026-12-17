package main

import (
	"regexp"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/policy"
)

// guardEngine is the enforce-mode guard, built once: an engine reads no state
// from the verdicts it gives.
var (
	guardEngineOnce sync.Once
	guardEngineVal  *policy.Engine
	guardEngineErr  error
)

// guardVerdict is the enforce-mode guard's verdict on one shell command: the
// rule that decided and its decision ("" and 0 when nothing matched). The
// command tree is built first, as the guard's own process builds it, so the
// remote console verbs it registers are known. The engine judges a node an
// organization manages, the strictest node, so the rows that stop a line
// only there (the managed-leave rows) are judged too.
func guardVerdict(t *testing.T, line string) (string, policy.Decision) {
	t.Helper()
	guardEngineOnce.Do(func() {
		newRootCmd()
		guardEngineVal, guardEngineErr = policy.New(policy.Config{Mode: policy.ModeEnforce, Home: "/home/u", ManagedNode: func() bool { return true }})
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
		"observer sdk apps consent app1":                              "R-165",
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

// TestRemoteConsoleWritesAreGuarded pins the remote console's verbs: an
// agent's shell may read through `observer cloud`, but every verb that
// changes the account with the credential stored on this machine is
// R-165's (the person's call), for every verb of the table in every
// spelling of the command line. The verbs register themselves with the
// guard (policy.RegisterRemoteVerbs) from the table, so a verb added later
// is covered; this test is what fails if that wiring breaks. The org
// console's verbs have their own, TestOrgConsoleWritesAreGuarded.
func TestRemoteConsoleWritesAreGuarded(t *testing.T) {
	for line, write := range cloudAccountGuardLines() {
		checkRemoteVerbGuarded(t, line, write)
	}
}

// checkRemoteVerbGuarded checks that every spelling of the command line
// `observer <line>` is R-165's when write, and stopped by no rule otherwise.
func checkRemoteVerbGuarded(t *testing.T, line string, write bool) {
	t.Helper()
	want := ""
	if write {
		want = "R-165"
	}
	for _, cmd := range []string{
		"observer " + line,
		"observer --config /tmp/c.toml " + line,
		"npx -y @superbased/observer " + line,
		"cd /tmp && observer " + line + " --yes",
	} {
		if rule, _ := guardVerdict(t, cmd); rule != want {
			t.Errorf("%s: the guard's rule is %q, want %q", cmd, rule, want)
		}
	}
}
