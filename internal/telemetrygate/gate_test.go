package telemetrygate

import (
	"reflect"
	"testing"
)

// TestDecide is one case per table row, plus the cases the ruling names
// (baseline on by default everywhere, higher tiers by consent).
func TestDecide(t *testing.T) {
	base := Facts{Enabled: true, Tier: "baseline"}
	with := func(mut func(*Facts)) Facts {
		f := base
		mut(&f)
		return f
	}
	tests := []struct {
		name string
		f    Facts
		on   bool
		tier string
		rule Rule
	}{
		{"kill switch wins over a recorded consent", with(func(f *Facts) { f.KillSwitch = true; f.ConsentTier = "baseline" }), false, "off", RuleKillSwitch},
		{"loop disabled", with(func(f *Facts) { f.Enabled = false }), false, "off", RuleLoopDisabled},
		{"tier off", with(func(f *Facts) { f.Tier = "off" }), false, "off", RuleTierOff},
		{"unknown tier reads off", with(func(f *Facts) { f.Tier = "loud" }), false, "off", RuleTierOff},
		{"default: on at baseline", base, true, "baseline", RuleOnByDefault},
		{"consent off recorded, tier edited back to baseline: on by default", with(func(f *Facts) { f.ConsentTier = "off" }), true, "baseline", RuleOnByDefault},
		{"baseline consent recorded: on by consent", with(func(f *Facts) { f.ConsentTier = "baseline" }), true, "baseline", RuleOnByConsent},
		{"legacy usage consent matches baseline", with(func(f *Facts) { f.ConsentTier = "usage" }), true, "baseline", RuleOnByConsent},
		{"deep consent recorded: on at deep", with(func(f *Facts) { f.Tier = "deep"; f.ConsentTier = "deep" }), true, "deep", RuleOnByConsent},
		{"enrichment consent recorded: on at enrichment", with(func(f *Facts) { f.Tier = "enrichment"; f.ConsentTier = "enrichment" }), true, "enrichment", RuleOnByConsent},
		{"deep without a recorded consent: off", with(func(f *Facts) { f.Tier = "deep" }), false, "off", RuleAboveDefault},
		{"enrichment without a recorded consent: off", with(func(f *Facts) { f.Tier = "enrichment" }), false, "off", RuleAboveDefault},
		{"deep with a baseline consent: off", with(func(f *Facts) { f.Tier = "deep"; f.ConsentTier = "baseline" }), false, "off", RuleAboveDefault},
		{"error tier is within the default: on", with(func(f *Facts) { f.Tier = "error" }), true, "error", RuleOnByDefault},
		// The server's answers (v1.49.2, node e2e F3): after every local row.
		{"server ceiling off pauses the default", with(func(f *Facts) { f.Server = ServerFacts{Checked: true, Ceiling: "off"} }), false, "off", RulePausedByServer},
		{"server ceiling off pauses a recorded consent", with(func(f *Facts) { f.ConsentTier = "baseline"; f.Server = ServerFacts{Checked: true, Ceiling: "off"} }), false, "off", RulePausedByServer},
		{"unknown server ceiling reads off: paused", with(func(f *Facts) { f.Server = ServerFacts{Checked: true, Ceiling: "loud"} }), false, "off", RulePausedByServer},
		{"server ceiling deep keeps baseline", with(func(f *Facts) { f.Server = ServerFacts{Checked: true, Ceiling: "deep"} }), true, "baseline", RuleOnByDefault},
		{"server ceiling baseline lowers a deep consent", with(func(f *Facts) {
			f.Tier = "deep"
			f.ConsentTier = "deep"
			f.Server = ServerFacts{Checked: true, Ceiling: "baseline"}
		}), true, "baseline", RuleOnByConsent},
		{"server not asked: the local facts decide", with(func(f *Facts) { f.Server = ServerFacts{Ceiling: "off"} }), true, "baseline", RuleOnByDefault},
		{"server stop answer stops", with(func(f *Facts) { f.Server = ServerFacts{Stopped: true} }), false, "off", RuleStoppedByServer},
		{"a local off row wins over the server's answer", with(func(f *Facts) { f.Tier = "off"; f.Server = ServerFacts{Checked: true, Ceiling: "off"} }), false, "off", RuleTierOff},
		{"kill switch wins over the server's answer", with(func(f *Facts) { f.KillSwitch = true; f.Server = ServerFacts{Checked: true, Ceiling: "deep"} }), false, "off", RuleKillSwitch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := Decide(tc.f)
			if d.On != tc.on || d.Tier != tc.tier || d.Rule != tc.rule {
				t.Fatalf("Decide(%+v) = %+v, want on=%v tier=%s rule=%s", tc.f, d, tc.on, tc.tier, tc.rule)
			}
			if d.Rule.Text() == "" {
				t.Fatalf("rule %s has no text", d.Rule)
			}
		})
	}
}

// TestEveryRuleHasText keeps the table and its words in step.
func TestEveryRuleHasText(t *testing.T) {
	for _, r := range rows {
		if r.rule.Text() == "" {
			t.Errorf("rule %s has no text", r.rule)
		}
	}
}

// TestForkBaselineDefaultEverywhere pins the fork delta (Rahul, 2026-12-14
// and 2026-12-15, decision baseline-telemetry-default-everywhere) so an
// upstream sync cannot quietly undo it: with telemetry enabled at the
// baseline tier, no other local fact may turn it off except the kill switch.
// Every other boolean fact, set either way, must leave the decision on by
// default at baseline. Upstream's sign-in facts (SignedIn, SignInUnknown)
// and its notice fact (NoticeRecorded false holding the first batch) fail
// here if a merge brings any of them back; so does any new blocking fact.
func TestForkBaselineDefaultEverywhere(t *testing.T) {
	// The only local facts allowed to stop the default: the kill switch,
	// and the loop switch this test holds on.
	stoppers := map[string]bool{"KillSwitch": true, "Enabled": true}
	removed := map[string]bool{"SignedIn": true, "SignInUnknown": true, "NoticeRecorded": true}
	base := Facts{Enabled: true, Tier: "baseline"}
	if d := Decide(base); !d.On || d.Tier != "baseline" || d.Rule != RuleOnByDefault {
		t.Fatalf("default facts: %+v, want on by default at baseline", d)
	}
	typ := reflect.TypeOf(base)
	for i := 0; i < typ.NumField(); i++ {
		fld := typ.Field(i)
		if removed[fld.Name] {
			t.Errorf("Facts.%s is back: the 2026-12-14 ruling removed it (baseline is on by default signed in or not, and the notice never blocks)", fld.Name)
		}
		if fld.Type.Kind() != reflect.Bool || stoppers[fld.Name] {
			continue
		}
		for _, v := range []bool{false, true} {
			f := base
			reflect.ValueOf(&f).Elem().Field(i).SetBool(v)
			if d := Decide(f); !d.On || d.Tier != "baseline" {
				t.Errorf("Facts.%s = %v turns the baseline default off (%+v): the 2026-12-14 ruling allows only the kill switch, the loop switch, tier off and the server's answers to stop it", fld.Name, v, d)
			}
		}
	}
	for _, r := range rows {
		switch string(r.rule) {
		case "signed_in_needs_consent", "sign_in_unknown", "notice_pending":
			t.Errorf("rule %s is back in the table: the 2026-12-14 ruling removed it", r.rule)
		}
	}
}

// TestClamp: the server ceiling is intersected with the local tier, never
// adopted (TEL-4). One row per shape.
func TestClamp(t *testing.T) {
	tests := []struct{ local, ceiling, want string }{
		{"baseline", "deep", "baseline"}, // ceiling above: unchanged
		{"usage", "deep", "baseline"},    // legacy usage reads baseline
		{"deep", "deep", "deep"},         // equal
		{"enrichment", "enrichment", "enrichment"},
		{"enrichment", "deep", "baseline"}, // the TEL-4 case: never deep
		{"deep", "enrichment", "baseline"}, // nor the other way
		{"deep", "baseline", "baseline"},   // clamped
		{"deep", "usage", "baseline"},      // clamped, legacy ceiling
		{"enrichment", "baseline", "baseline"},
		{"deep", "error", "error"},     // two steps
		{"error", "baseline", "error"}, // never raised
		{"error", "deep", "error"},
		{"deep", "off", "off"},     // server forbids everything
		{"deep", "", "off"},        // empty ceiling fails closed
		{"deep", "garbage", "off"}, // unknown ceiling fails closed
		{"off", "deep", "off"},     // off stays off
		{"garbage", "deep", "off"}, // unknown local reads off
	}
	for _, tc := range tests {
		if got := Clamp(tc.local, tc.ceiling); got != tc.want {
			t.Errorf("Clamp(%q, %q) = %q, want %q", tc.local, tc.ceiling, got, tc.want)
		}
	}
}

// TestAdmits: deep and enrichment are separate branches above baseline.
func TestAdmits(t *testing.T) {
	tests := []struct {
		have, want string
		ok         bool
	}{
		{"deep", "baseline", true},
		{"enrichment", "baseline", true},
		{"deep", "enrichment", false},
		{"enrichment", "deep", false},
		{"baseline", "deep", false},
		{"usage", "baseline", true},
		{"baseline", "error", true},
		{"error", "baseline", false},
		{"off", "off", true},
		{"garbage", "baseline", false},
	}
	for _, tc := range tests {
		if got := Admits(tc.have, tc.want); got != tc.ok {
			t.Errorf("Admits(%q, %q) = %v, want %v", tc.have, tc.want, got, tc.ok)
		}
	}
	for tier, want := range map[string]bool{"deep": true, "enrichment": true, "baseline": false, "usage": false, "error": false, "off": false} {
		if AboveDefault(tier) != want {
			t.Errorf("AboveDefault(%q) = %v", tier, !want)
		}
	}
}

// TestDecideLimited: Limited is set exactly when the server's ceiling lowers
// the tier of an On decision.
func TestDecideLimited(t *testing.T) {
	base := Facts{Enabled: true, Tier: "deep", ConsentTier: "deep"}
	for _, tc := range []struct {
		name    string
		server  ServerFacts
		tier    string
		limited bool
	}{
		{"not asked", ServerFacts{}, "deep", false},
		{"ceiling deep", ServerFacts{Checked: true, Ceiling: "deep"}, "deep", false},
		{"ceiling baseline", ServerFacts{Checked: true, Ceiling: "baseline"}, "baseline", true},
		{"ceiling error", ServerFacts{Checked: true, Ceiling: "error"}, "error", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			f.Server = tc.server
			d := Decide(f)
			if !d.On || d.Tier != tc.tier || d.Limited != tc.limited {
				t.Fatalf("Decide = %+v, want on tier=%s limited=%v", d, tc.tier, tc.limited)
			}
		})
	}
}
