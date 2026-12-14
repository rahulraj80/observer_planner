package sandhold

import (
	"context"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

// contract_offer_test.go replays SandHold's free offer vectors (the
// Starter with no card and the verified month after the card check,
// 2026-12-06): the offer before an account exists (signup-offer), where an
// account stands (offer, offer-none), and the refusals once the Starter is
// over (sandbox-create-starter-ended) or Vault is asked for without a card
// (sandbox-create-vault-needs-card).

// TestContractSignupOffer: the node's offer reads as the canonical line.
func TestContractSignupOffer(t *testing.T) {
	info, err := contractNode(t, loadVector(t, "signup-offer")).Signup(context.Background())
	if err != nil || info == nil || !info.SelfServe || !info.SignupClosed || !info.InviteAccepted || info.Offer == nil {
		t.Fatalf("signup %+v %v", info, err)
	}
	want := "Start free with no card: $10 of credit for 14 days on Sealed sandboxes. Pass a $1 card check (refunded at once) for a verified month: up to $80 of use in your first 30 days, Vault included."
	if got := info.Offer.Line(); got != want {
		t.Errorf("line %q, want %q", got, want)
	}
	// C2: email, password and an authenticator code; a passkey optional.
	if si := info.Signin; si == nil || !si.Password || !si.Passkey || si.PasswordMin != 10 || si.PasswordMax != 128 {
		t.Errorf("signin %+v", info.Signin)
	}
	if got := info.CreateAccountWords(); got != "with an email, a password and a code from an authenticator app" {
		t.Errorf("create account words %q", got)
	}
	o := info.Offer
	if o.BillingOff || o.TopUpUSD != 20 || o.TopUpBelowUSD != 5 || o.FreeLimits == nil || o.FreeLimits.MaxRunMinutes != 30 || o.FreeLimits.AtOnce != 2 || o.FreeLimits.PerDay != 20 ||
		o.Starter == nil || o.Verified == nil || o.CardSkips != 0 ||
		!strings.HasPrefix(o.Expect, "The $1.00 card check is refunded at once.") || !strings.Contains(o.Expect, "charged $20 each time your balance falls below $5") {
		t.Errorf("offer %+v %+v", o, o.FreeLimits)
	}
}

// TestContractSignupOfferBillingOff: a node with billing off keeps every
// account on the Starter limits, takes no card, and says so.
func TestContractSignupOfferBillingOff(t *testing.T) {
	info, err := contractNode(t, loadVector(t, "signup-offer-billing-off")).Signup(context.Background())
	if err != nil || info == nil || info.Offer == nil {
		t.Fatalf("signup %+v %v", info, err)
	}
	o := info.Offer
	if !o.BillingOff || o.Starter == nil || o.FreeSandboxes != 0 || o.FreeDays != 14 || o.FreeLimits == nil || o.FreeLimits.Kind != "starter" {
		t.Fatalf("offer %+v %+v", o, o.FreeLimits)
	}
	want := "Billing is off on this node, so no card is taken and nothing is charged. Every account keeps the Starter limits: $10 of use at list price within 14 days, then new sandboxes are refused until the node's operator lifts the limits."
	if got := o.Line(); got != want {
		t.Errorf("line %q, want %q", got, want)
	}
	if !strings.HasPrefix(o.Expect, "Billing is off on this node, so no card is taken") {
		t.Errorf("expect %q", o.Expect)
	}
}

// TestContractOfferBillingOff: the plan on a node with billing off: no card
// line, and the expect line says what the Starter is.
func TestContractOfferBillingOff(t *testing.T) {
	p, err := contractNode(t, loadVector(t, "offer-billing-off")).Offer(context.Background())
	if err != nil || p == nil {
		t.Fatalf("offer %+v %v", p, err)
	}
	if !p.BillingOff || p.Grant != "starter" || !p.FreeUse || p.CardLine() != "" {
		t.Errorf("plan %+v", p)
	}
	if l := p.ExpectLine(); !strings.Contains(l, "Every account keeps the Starter limits") {
		t.Errorf("expect line %q", l)
	}
}

// TestContractPrepaidRefusals: the balance and Starter refusals are plan
// refusals with the node's words.
func TestContractPrepaidRefusals(t *testing.T) {
	for name, code := range map[string]string{"sandbox-create-balance-empty": CodeBalanceEmpty, "sandbox-create-starter-ended-billing-off": CodeStarterEnded} {
		v := loadVector(t, name)
		_, err := contractBox(t, v).Create(context.Background(), sandboxremote.BoxSpec{TimeoutSeconds: 600, Tier: vocab.TierInternet})
		ae, ok := PlanRefusal(err)
		if !ok || ae.Code != code || ae.Msg == "" || ae.Fix == "" {
			t.Errorf("%s: err %v (%#v)", name, err, ae)
		}
	}
}

// TestContractOffer: the account's plan, and the card page is always the
// node's own.
func TestContractOffer(t *testing.T) {
	c := contractNode(t, loadVector(t, "offer"))
	p, err := c.Offer(context.Background())
	if err != nil || p == nil {
		t.Fatalf("offer %+v %v", p, err)
	}
	if !p.InFreeMonth || p.Grant != "starter" || p.DaysLeft != 12 || p.SkipsLeft != 0 || p.Card != "none" || !p.CardGate || p.FreeUntil == nil || p.Summary == "" {
		t.Errorf("plan %+v", p)
	}
	// The vector's node is node.example; the client is another address,
	// so the page shown is the client's own node.
	if p.AddCardURL != c.URL+"/app/#/billing" {
		t.Errorf("add-card page %q", p.AddCardURL)
	}
	if l := p.CardLine(); !strings.HasPrefix(l, "Add a card for a verified month (checked with a $1 charge, refunded at once): up to $80 of use in your first 30 days, Vault included, at "+c.URL) {
		t.Errorf("card line %q", l)
	}
	if l := p.LimitsLine(); l != "Starter: $10 of credit until 11 Dec 2026; Sealed, 2 at a time, up to 1 vCPU and 2 GiB each, 30 minutes per sandbox, 20 a day, allow-list network. A sandbox that keeps its CPU above 80% for 10 minutes is slowed to 25%." &&
		!strings.HasPrefix(l, "Starter: $10 of credit until ") {
		t.Errorf("limits line %q", l)
	}
	if p.BillingOff || p.BalanceUSD != 10 || p.AutoTopUp == nil || !p.AutoTopUp.Enabled || p.AutoTopUp.AmountUSD != 20 || p.AutoTopUp.BelowUSD != 5 ||
		!strings.HasPrefix(p.ExpectLine(), "The $1.00 card check is refunded at once.") {
		t.Errorf("prepaid %+v %+v", p, p.AutoTopUp)
	}
	p.CardNeeded = true
	if l := p.CardLine(); !strings.HasPrefix(l, "Your Starter credit has ended. Add a card to keep going: "+c.URL) {
		t.Errorf("card line %q", l)
	}
	p.Card = "checked"
	if l := p.CardLine(); l != "" {
		t.Errorf("checked card line %q", l)
	}
	if l := p.ExpectLine(); l != "" {
		t.Errorf("checked card expect line %q", l)
	}
}

// TestContractOfferNone: an org without the offer is nil, not an error.
func TestContractOfferNone(t *testing.T) {
	p, err := contractNode(t, loadVector(t, "offer-none")).Offer(context.Background())
	if err != nil || p != nil {
		t.Fatalf("offer %+v %v", p, err)
	}
}

// TestContractStarterEnded: the refusal once the Starter is over reaches
// the caller with its code and the node's words, and is a plan refusal.
func TestContractStarterEnded(t *testing.T) {
	v := loadVector(t, "sandbox-create-starter-ended")
	b := contractBox(t, v)
	_, err := b.Create(context.Background(), sandboxremote.BoxSpec{TimeoutSeconds: 600, Tier: vocab.TierInternet})
	ae, ok := PlanRefusal(err)
	if !ok || ae.Code != CodeStarterEnded || ae.Status != 402 || !strings.Contains(ae.Msg, "Starter grant is over") || !strings.Contains(ae.Fix, "/app/#/billing") {
		t.Fatalf("err %v (%#v)", err, ae)
	}
	if !strings.Contains(err.Error(), "the node refused the sandbox") {
		t.Errorf("err %v", err)
	}
}

// TestContractVaultNeedsCard: Vault asked for on the Starter is a plan
// refusal whose fix is the card check.
func TestContractVaultNeedsCard(t *testing.T) {
	v := loadVector(t, "sandbox-create-vault-needs-card")
	_, err := contractBox(t, v).Create(context.Background(), sandboxremote.BoxSpec{TimeoutSeconds: 600, Tier: vocab.TierInternet, Isolation: vocab.ClassHWVM})
	ae, ok := PlanRefusal(err)
	if !ok || ae.Code != CodeVaultNeedsCard || ae.Status != 403 || !strings.Contains(ae.Fix, "card") {
		t.Fatalf("err %v (%#v)", err, ae)
	}
}
