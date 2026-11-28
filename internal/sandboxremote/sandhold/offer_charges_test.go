package sandhold

import (
	"encoding/json"
	"strings"
	"testing"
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
	if want := "First month free: 30 days at no charge, up to $80 of use. No card is needed: charges are only simulated for now."; got != want {
		t.Fatalf("dummy charges: %q, want %q", got, want)
	}
	if strings.Contains(got, "card is checked") {
		t.Fatalf("a dummy-charge node's offer names a card check: %q", got)
	}
	o.Charges = ""
	if got := o.Line(); !strings.Contains(got, "after that a card is checked with a $1.00 charge") {
		t.Fatalf("real charges: %q", got)
	}
}
