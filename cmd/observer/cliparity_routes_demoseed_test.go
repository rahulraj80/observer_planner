//go:build !sbo_omit_demo && !sbo_omit_processobs && !sbo_omit_codeintel && !sbo_omit_archive && !sbo_omit_terminals && !sbo_omit_security && !sbo_omit_security_trust

package main

import (
	"strings"
	"testing"
)

// TestCLITwinDemoSeedRoute: `observer demoseed` through POST /api/demo/seed
// (T23d). It refuses without confirm=true and the token, checks its ranges,
// and the seeded turns then show in the kinds stats route.
func TestCLITwinDemoSeedRoute(t *testing.T) {
	f := plannerTwinMux(t)
	for _, tc := range []struct {
		name, body string
		noToken    bool
		status     int
	}{
		{"no token", `{"confirm":true}`, true, 403},
		{"no confirm", `{"days":1}`, false, 400},
		{"too many users", `{"users":31,"confirm":true}`, false, 400},
		{"unknown field", `{"weeks":1,"confirm":true}`, false, 400},
	} {
		if code, _, raw := f.do(t, "POST", "/api/demo/seed", tc.body, tc.noToken); code != tc.status {
			t.Errorf("%s: %d, want %d: %s", tc.name, code, tc.status, raw)
		}
	}
	// days 3, not 1: the seed is weekday-shaped (weekend days carry little
	// or no proxy traffic), and any three consecutive days hold a weekday,
	// so the kinds stats below do not depend on the day the test runs.
	code, obj, raw := f.do(t, "POST", "/api/demo/seed", `{"days":3,"future":0,"users":2,"confirm":true}`, false)
	if code != 200 || obj["users"] != float64(2) || obj["sessions"] == float64(0) {
		t.Fatalf("seed: %d %s", code, raw)
	}
	if code, obj, raw := f.do(t, "GET", "/api/kinds/stats", "", false); code != 200 || obj["total"] == float64(0) || !strings.Contains(raw, `"by_kind"`) {
		t.Fatalf("stats after seed: %d %s", code, raw)
	}
}
