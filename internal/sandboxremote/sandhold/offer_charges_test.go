package sandhold

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// TestPublicOfferLineDummyCharges: while a node only simulates charges
// (charges "dummy", SandHold 2026-11-28) the offer never says a card is
// checked; a node that charges for real still says so.
func TestPublicOfferLineDummyCharges(t *testing.T) {
	const live = `{"allowanceUsd":80,"billingOff":false,"cardCheckUsd":1,"cardGate":false,"cardSkips":5,"charges":"dummy","expect":"Preview: charges are simulated, so no card is needed and none is charged.","freeDays":30}`
	var o PublicOffer
	if err := json.Unmarshal([]byte(live), &o); err != nil {
		t.Fatal(err)
	}
	got := o.Line()
	if want := "Free for your first 30 days: up to $80 of use. No card is needed: charges are only simulated for now."; got != want {
		t.Fatalf("dummy charges: %q, want %q", got, want)
	}
	if strings.Contains(got, "card is checked") {
		t.Fatalf("a dummy-charge node's offer names a card check: %q", got)
	}
	o.Charges = ""
	if got := o.Line(); !strings.Contains(got, "before it checks a card with a $1 charge") {
		t.Fatalf("real charges: %q", got)
	}
}

// The Starter offer as a node with it sends it (SandHold 2026-12-06): the
// older fields stay, with cardSkips and freeSandboxes at 0.
const starterOfferJSON = `{"allowanceUsd":80,"billingOff":false,"cardCheckUsd":1,"cardGate":true,"cardSkips":0,"freeDays":30,` +
	`"starter":{"kind":"starter","creditUsd":10,"days":14,"tiers":["shared","shielded","sealed"],"network":"allowlist","maxRunMinutes":30,` +
	`"cpu":"1","memory":"2Gi","disk":"10Gi","atOnce":2,"perDay":20,"cpuThrottle":{"abovePercent":80,"afterMinutes":10,"toPercent":25}},` +
	`"verified":{"kind":"verified","creditUsd":80,"days":30,"tiers":["shared","shielded","sealed","vault"],"network":"per_domain",` +
	`"maxRunMinutes":120,"cpu":"2","memory":"4Gi","disk":"20Gi","atOnce":4,"perDay":0}}`

// TestPublicOfferLineStarter: a node with the Starter offer reads as the
// canonical short form, with the node's own numbers.
func TestPublicOfferLineStarter(t *testing.T) {
	var o PublicOffer
	if err := json.Unmarshal([]byte(starterOfferJSON), &o); err != nil {
		t.Fatal(err)
	}
	want := "Start free with no card: $10 of credit for 14 days. Pass a $1 card check (refunded at once) for a verified month: up to $80 of use in your first 30 days, Vault included."
	if got := o.Line(); got != want {
		t.Fatalf("line %q, want %q", got, want)
	}
	o.BillingOff = true
	want = "Billing is off on this node, so no card is taken and nothing is charged. Every account keeps the Starter limits: $10 of use at list price within 14 days, then new sandboxes are refused until the node's operator lifts the limits."
	if got := o.Line(); got != want {
		t.Fatalf("billing off %q, want %q", got, want)
	}
}

// TestPlanStarterLines: an account on Starter is told its grant's limits in
// the copy's order and where to add a card for a verified month; on the
// verified month, its limits and no card line once the card is checked.
func TestPlanStarterLines(t *testing.T) {
	var p Plan
	if err := json.Unmarshal([]byte(starterOfferJSON), &p); err != nil {
		t.Fatal(err)
	}
	until := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	p.Grant, p.GrantUntil, p.Card, p.AddCardURL = GrantStarter, &until, "none", "https://node.example/app/#/billing"
	if got, want := p.LimitsLine(), "Starter: $10 of credit until 20 Dec 2026; Shared, Shielded and Sealed, 2 at a time, up to 1 vCPU and 2 GiB each, "+
		"30 minutes per sandbox, 20 a day, allow-list network. A sandbox that keeps its CPU above 80% for 10 minutes is slowed to 25%."; got != want {
		t.Fatalf("starter limits %q, want %q", got, want)
	}
	if got, want := p.CardLine(), "Add a card for a verified month (checked with a $1 charge, refunded at once): up to $80 of use in your first 30 days, "+
		"Vault included, at https://node.example/app/#/billing."; got != want {
		t.Fatalf("starter card line %q, want %q", got, want)
	}
	for _, banned := range []string{"5 sandboxes", "first month free", "First month free", "free month", "sandboxes left"} {
		if strings.Contains(p.CardLine()+p.LimitsLine(), banned) {
			t.Fatalf("Starter lines say %q", banned)
		}
	}
	p.CardNeeded = true
	if got := p.CardLine(); !strings.HasPrefix(got, "Your Starter credit has ended. Add a card to keep going: https://node.example/app/#/billing") {
		t.Fatalf("starter ended %q", got)
	}
	p.Grant, p.Card, p.CardNeeded = GrantVerified, "checked", false
	if got := p.CardLine(); got != "" {
		t.Fatalf("checked card still has a card line: %q", got)
	}
	if got, want := p.LimitsLine(), "Verified month: $80 of credit until 20 Dec 2026; Shared, Shielded, Sealed and Vault, 4 at a time, up to 2 vCPU and 4 GiB each, "+
		"2 hours per sandbox, you add the domains you need to the allow list."; got != want {
		t.Fatalf("verified limits %q, want %q", got, want)
	}
}

// TestPlanRefusalStarterCodes: the Starter offer's refusals are the plan's.
func TestPlanRefusalStarterCodes(t *testing.T) {
	for _, code := range []string{CodeStarterEnded, CodeVaultNeedsCard} {
		if _, ok := PlanRefusal(&APIError{Status: 402, Code: code}); !ok {
			t.Fatalf("%s is not a plan refusal", code)
		}
	}
}
