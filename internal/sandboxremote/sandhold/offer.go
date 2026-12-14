package sandhold

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// offer.go is SandHold's free offer for one person (SandHold, 2026-12-06):
// a new account starts on Starter with no card ($10 of credit for 14 days
// on Sealed sandboxes by default), and a card checked with a small charge
// that is refunded at once gives it a verified month (up to $80 of use in
// its first 30 days, Vault included). Every amount is the node's own setting, so the lines
// here are built from what the node sends (Starter and Verified), never
// written in. Observer shows the offer before connecting (GET
// /app/api/signup, no key) and where the account stands after (GET
// /v1/offer, any key of the account). A node older than this offer sends
// neither and is described from its older fields.

// DefaultNode is the public SandHold node `observer sandbox connect` uses
// when no node is named. EnvDefaultURL overrides it. Its older addresses are
// DefaultNodeAliases (nodenames.go).
const DefaultNode = "https://sandhold.superbased.app:48000"

// EnvDefaultURL names another default node (a node of your own, a test
// node).
const EnvDefaultURL = "SANDHOLD_DEFAULT_URL"

// The refusal codes of the offer's create gate.
const (
	// CodeStarterEnded: the Starter credit ended (its days passed or its
	// credit is used) and no card is on file; the fix names the page that
	// adds one.
	CodeStarterEnded = "starter_ended"
	// CodeVaultNeedsCard: Vault was asked for without a checked card.
	CodeVaultNeedsCard = "vault_needs_card"
	// CodeCardRequired: a node older than the Starter offer refused a
	// sandbox until a card is added. Newer nodes do not send it.
	CodeCardRequired = "card_required"
	// CodeFreeMonthEnded: an older node's free days are over and no card
	// is on file.
	CodeFreeMonthEnded = "free_month_ended"
	// CodeCreditUsedUp: the free credit is used up and no card is on file.
	CodeCreditUsedUp = "credit_used_up"
	// CodeBalanceEmpty: the prepaid balance is used up and auto top-up is
	// off (SandHold, 2026-11-13).
	CodeBalanceEmpty = "balance_empty"
	// CodeTopUpFailed: the card was declined on an auto top-up.
	CodeTopUpFailed = "top_up_failed"
	// CodeFreeSandboxesUsed: on an older node with billing off, the
	// account started all its free sandboxes.
	CodeFreeSandboxesUsed = "free_sandboxes_used"
)

// PlanRefusal reports whether a refusal is the account's plan (the Starter
// credit ended, Vault needs a checked card, a card is needed, the credit or
// balance is used up, a top-up was declined, the free sandboxes are used),
// which only the person (or the node's operator) can fix.
func PlanRefusal(err error) (*APIError, bool) {
	var ae *APIError
	if !errors.As(err, &ae) {
		return nil, false
	}
	switch ae.Code {
	case CodeStarterEnded, CodeVaultNeedsCard, CodeCardRequired, CodeFreeMonthEnded, CodeCreditUsedUp, CodeBalanceEmpty, CodeTopUpFailed, CodeFreeSandboxesUsed:
		return ae, true
	}
	return nil, false
}

// FreeLimits are the limits a node puts on free use: each sandbox's run
// time and size, how many at once, a day and (billing off) in all.
type FreeLimits struct {
	Kind          string `json:"kind"`
	MaxRunMinutes int    `json:"maxRunMinutes"`
	CPU           string `json:"cpu"`
	Memory        string `json:"memory"`
	Disk          string `json:"disk"`
	Network       string `json:"network"`
	AtOnce        int    `json:"atOnce"`
	PerDay        int    `json:"perDay"`
	Total         int    `json:"total,omitempty"`
}

// FreeGrant is one of the node's free grants: Starter (no card) or the
// verified month (after a card check). Every field is the node's setting.
type FreeGrant struct {
	// Kind is "starter" or "verified".
	Kind      string  `json:"kind"`
	CreditUSD float64 `json:"creditUsd"`
	Days      int     `json:"days"`
	// Tiers are the isolation tiers it may use ("shared", "shielded",
	// "sealed", "vault").
	Tiers []string `json:"tiers,omitempty"`
	// Network is "allowlist" (package sources and model APIs) or
	// "per_domain" (the person adds domains to the allow list).
	Network       string `json:"network,omitempty"`
	MaxRunMinutes int    `json:"maxRunMinutes,omitempty"`
	CPU           string `json:"cpu,omitempty"`
	Memory        string `json:"memory,omitempty"`
	Disk          string `json:"disk,omitempty"`
	AtOnce        int    `json:"atOnce,omitempty"`
	PerDay        int    `json:"perDay,omitempty"`
	// CPUThrottle slows a sandbox that stays busy (Starter only).
	CPUThrottle *CPUThrottle `json:"cpuThrottle,omitempty"`
}

// CPUThrottle: a sandbox whose CPU stays above AbovePercent for
// AfterMinutes is slowed to ToPercent.
type CPUThrottle struct {
	AbovePercent int `json:"abovePercent"`
	AfterMinutes int `json:"afterMinutes"`
	ToPercent    int `json:"toPercent"`
}

// The grant an account is on (Plan.Grant).
const (
	GrantStarter  = "starter"
	GrantVerified = "verified"
)

// plainGrant makes a grant's words from the node plain lines.
func plainGrant(g *FreeGrant) {
	if g == nil {
		return
	}
	g.Kind, g.Network = PlainLine(g.Kind), PlainLine(g.Network)
	g.CPU, g.Memory, g.Disk = PlainLine(g.CPU), PlainLine(g.Memory), PlainLine(g.Disk)
	for i, t := range g.Tiers {
		g.Tiers[i] = PlainLine(t)
	}
}

// HasTier reports whether the grant may use tier.
func (g *FreeGrant) HasTier(tier string) bool {
	if g == nil {
		return false
	}
	for _, t := range g.Tiers {
		if strings.EqualFold(t, tier) {
			return true
		}
	}
	return false
}

// usdText is a dollar amount as copy writes it: "$10", "$1.50".
func usdText(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("$%d", int64(v))
	}
	return fmt.Sprintf("$%.2f", v)
}

// sizeText is "1 vCPU and 2 GiB" from a grant's cpu and memory.
func sizeText(cpu, memory string) string {
	var parts []string
	if cpu != "" {
		parts = append(parts, cpu+" vCPU")
	}
	if memory != "" {
		parts = append(parts, strings.Replace(memory, "Gi", " GiB", 1))
	}
	return strings.Join(parts, " and ")
}

// tierList is "Sealed", or "Shared, Shielded and Sealed".
func tierList(tiers []string) string {
	names := make([]string, 0, len(tiers))
	for _, t := range tiers {
		names = append(names, TierTitle(t))
	}
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// Line is the grant's limits in the copy's order: credit, days, tiers, at
// once, size, per-sandbox time, per day, network, then the CPU slow-down.
// until, when set, replaces "for N days" with the date it ends.
// no-bare-usd:allow (SandHold's plan terms, not a developer's coding spend)
func (g *FreeGrant) Line(until *time.Time) string {
	if g == nil {
		return ""
	}
	name := "Starter"
	if g.Kind == GrantVerified {
		name = "Verified month"
	}
	s := name + ": "
	switch {
	case g.CreditUSD > 0 && until != nil:
		s += fmt.Sprintf("%s of credit until %s", usdText(g.CreditUSD), until.UTC().Format("2 Jan 2006"))
	case g.CreditUSD > 0 && g.Days > 0:
		s += fmt.Sprintf("%s of credit for %d days", usdText(g.CreditUSD), g.Days)
	case g.CreditUSD > 0:
		s += usdText(g.CreditUSD) + " of credit"
	}
	var parts []string
	if t := tierList(g.Tiers); t != "" {
		parts = append(parts, t)
	}
	if g.AtOnce > 0 {
		parts = append(parts, fmt.Sprintf("%d at a time", g.AtOnce))
	}
	if z := sizeText(g.CPU, g.Memory); z != "" {
		parts = append(parts, "up to "+z+" each")
	}
	if g.MaxRunMinutes > 0 {
		parts = append(parts, runTimeText(g.MaxRunMinutes)+" per sandbox")
	}
	if g.PerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d a day", g.PerDay))
	}
	switch g.Network {
	case "allowlist":
		parts = append(parts, "allow-list network")
	case "per_domain":
		parts = append(parts, "you add the domains you need to the allow list")
	}
	if len(parts) > 0 {
		if strings.HasSuffix(s, ": ") {
			s += strings.Join(parts, ", ")
		} else {
			s += "; " + strings.Join(parts, ", ")
		}
	}
	s = strings.TrimSuffix(s, ": ") + "."
	if c := g.CPUThrottle; c != nil && c.AbovePercent > 0 && c.AfterMinutes > 0 {
		s += fmt.Sprintf(" A sandbox that keeps its CPU above %d%% for %d minutes is slowed to %d%%.", c.AbovePercent, c.AfterMinutes, c.ToPercent)
	}
	return s
}

// runTimeText is "30 minutes" or "2 hours".
func runTimeText(min int) string {
	if min >= 60 && min%60 == 0 {
		if min == 60 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", min/60)
	}
	return fmt.Sprintf("%d minutes", min)
}

// starterSentence is the short form's first sentence ("Start free with no
// card: $10 of credit for 14 days on Sealed sandboxes.").
func starterSentence(g *FreeGrant) string {
	if g == nil || g.CreditUSD <= 0 {
		return ""
	}
	on := ""
	if len(g.Tiers) > 0 {
		on = " on " + tierList(g.Tiers) + " sandboxes"
	}
	if g.Days > 0 {
		return fmt.Sprintf("Start free with no card: %s of credit for %d days%s.", usdText(g.CreditUSD), g.Days, on)
	}
	return fmt.Sprintf("Start free with no card: %s of credit%s.", usdText(g.CreditUSD), on)
}

// verifiedTerms is "up to $80 of use in your first 30 days, Vault
// included".
func verifiedTerms(g *FreeGrant) string {
	if g == nil || g.CreditUSD <= 0 {
		return ""
	}
	s := "up to " + usdText(g.CreditUSD) + " of use"
	if g.Days > 0 {
		s += fmt.Sprintf(" in your first %d days", g.Days)
	}
	if g.HasTier("vault") {
		s += ", Vault included"
	}
	return s
}

// PublicOffer is the offer as a node sets it, before an account exists.
// Starter and Verified are the free grants (absent from a node older than
// them); a node with billing off keeps every account on the Starter limits.
// Expect is the node's own words on what to expect.
type PublicOffer struct {
	Starter       *FreeGrant  `json:"starter,omitempty"`
	Verified      *FreeGrant  `json:"verified,omitempty"`
	FreeDays      int         `json:"freeDays"`
	AllowanceUSD  float64     `json:"allowanceUsd"`
	CardSkips     int         `json:"cardSkips"`
	CardCheckUSD  float64     `json:"cardCheckUsd"`
	BillingOff    bool        `json:"billingOff"`
	FreeSandboxes int         `json:"freeSandboxes,omitempty"`
	FreeLimits    *FreeLimits `json:"freeLimits,omitempty"`
	TopUpUSD      float64     `json:"topUpUsd,omitempty"`
	TopUpBelowUSD float64     `json:"topUpBelowUsd,omitempty"`
	Expect        string      `json:"expect,omitempty"`
	// Charges is ChargesDummy while the node only simulates charges (no
	// card asked for, none charged); "" when it charges for real.
	Charges string `json:"charges,omitempty"`
}

// ChargesDummy is a node's charges field while it only simulates charges
// (SandHold 2026-11-28: individuals start with no card).
const ChargesDummy = "dummy"

// Line is the offer in a line or two ("" when the node offers nothing
// free).
// no-bare-usd:allow (SandHold's plan terms, not a developer's coding spend)
func (o *PublicOffer) Line() string {
	if o == nil {
		return ""
	}
	if o.Starter != nil && o.Starter.CreditUSD > 0 {
		return o.grantLine()
	}
	if o.BillingOff {
		if o.FreeSandboxes <= 0 {
			return ""
		}
		s := fmt.Sprintf("Billing is off on this node: %d free sandboxes in all, no card taken.", o.FreeSandboxes)
		if l := o.FreeLimits; l != nil && l.MaxRunMinutes > 0 {
			s = fmt.Sprintf("Billing is off on this node: %d free sandboxes in all (each up to %d min, %s vCPU, %s memory, %d at a time), no card taken.",
				o.FreeSandboxes, l.MaxRunMinutes, l.CPU, strings.Replace(l.Memory, "Gi", " GiB", 1), l.AtOnce)
		}
		return s
	}
	if o.FreeDays <= 0 {
		return ""
	}
	// A node older than the Starter offer: its free days and allowance.
	s := fmt.Sprintf("Free for your first %d days: up to %s of use.", o.FreeDays, usdText(o.AllowanceUSD))
	switch {
	case o.Charges == ChargesDummy:
		// No card is asked for and nothing is charged: the node's own
		// words (Expect) say what it records instead.
		s += " No card is needed: charges are only simulated for now."
	case o.CardSkips > 0:
		s += fmt.Sprintf(" This node lets you start %d sandboxes before it checks a card with a %s charge, refunded at once.", o.CardSkips, usdText(o.CardCheckUSD))
	default:
		s += fmt.Sprintf(" A card is checked with a %s charge, refunded at once.", usdText(o.CardCheckUSD))
	}
	return s
}

// grantLine is the offer from the node's Starter and Verified grants: the
// canonical short form with the node's own numbers, or on a node with
// billing off the Starter limits every account keeps.
func (o *PublicOffer) grantLine() string {
	st := o.Starter
	if o.BillingOff {
		s := "Billing is off on this node, so no card is taken and nothing is charged. Every account keeps the Starter limits: " +
			usdText(st.CreditUSD) + " of use at list price"
		if st.Days > 0 {
			s += fmt.Sprintf(" within %d days", st.Days)
		}
		return s + ", then new sandboxes are refused until the node's operator lifts the limits."
	}
	s := starterSentence(st)
	if v := verifiedTerms(o.Verified); v != "" {
		check := "a card check"
		if o.CardCheckUSD > 0 {
			check = "a " + usdText(o.CardCheckUSD) + " card check"
		}
		s += " Pass " + check + " (refunded at once) for a verified month: " + v + "."
	}
	if o.Charges == ChargesDummy {
		s += " Charges are only simulated for now: no card is charged."
	}
	return s
}

// SignupInfo is GET /app/api/signup: whether the node takes sign-ups and
// its offer.
type SignupInfo struct {
	SelfServe      bool         `json:"selfServe"`
	SignupClosed   bool         `json:"signupClosed"`
	InviteAccepted bool         `json:"inviteAccepted"`
	ClosedReason   string       `json:"closedReason"`
	Offer          *PublicOffer `json:"offer"`
	// Signin is how people sign up and in on the node (SandHold C2); nil
	// from an older node, where a passkey is the only way.
	Signin *SigninMethods `json:"signin,omitempty"`
}

// SigninMethods are the node's ways to sign up and in (SandHold C2): email,
// password and a code from an authenticator app by default, a passkey only
// as an optional extra.
type SigninMethods struct {
	Password    bool `json:"password"`
	Passkey     bool `json:"passkey"`
	PasswordMin int  `json:"passwordMin,omitempty"`
	PasswordMax int  `json:"passwordMax,omitempty"`
}

// CreateAccountWords says how the node's page makes an account: with an
// email, a password and an authenticator code, or (an older node, or one
// with passkeys only) with a passkey.
func (i *SignupInfo) CreateAccountWords() string {
	if i != nil && (i.Signin == nil || !i.Signin.Password && i.Signin.Passkey) {
		return "with a passkey"
	}
	return "with an email, a password and a code from an authenticator app"
}

// Signup reads the node's sign-up page facts (no key). A node without
// self-serve sign-up answers 404: nil and no error.
func (c *Client) Signup(ctx context.Context) (*SignupInfo, error) {
	var out SignupInfo
	err := c.Do(ctx, http.MethodGet, "/app/api/signup", nil, &out)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	out.ClosedReason = PlainLine(out.ClosedReason)
	if out.Offer != nil {
		out.Offer.Expect = PlainLine(out.Offer.Expect)
		plainGrant(out.Offer.Starter)
		plainGrant(out.Offer.Verified)
	}
	return &out, nil
}

// Plan is where a self-serve account stands in the offer (GET /v1/offer).
// Grant, GrantUntil, Starter and Verified come from a node with the Starter
// offer; an older node sends only the fields after them.
type Plan struct {
	// Grant is the grant the account is on: GrantStarter, GrantVerified,
	// or "" (none: paying, or an older node).
	Grant            string     `json:"grant,omitempty"`
	GrantUntil       *time.Time `json:"grantUntil,omitempty"`
	Starter          *FreeGrant `json:"starter,omitempty"`
	Verified         *FreeGrant `json:"verified,omitempty"`
	FreeDays         int        `json:"freeDays"`
	FreeUntil        *time.Time `json:"freeUntil,omitempty"`
	InFreeMonth      bool       `json:"inFreeMonth"`
	DaysLeft         int        `json:"daysLeft"`
	AllowanceUSD     float64    `json:"allowanceUsd"`
	AllowanceUsedUSD float64    `json:"allowanceUsedUsd"`
	CardGate         bool       `json:"cardGate"`
	CardSkips        int        `json:"cardSkips"`
	SandboxesCreated int        `json:"sandboxesCreated"`
	SkipsLeft        int        `json:"skipsLeft"`
	CardNeeded       bool       `json:"cardNeeded"`
	// Card is none, checked, unchecked or failed.
	Card           string  `json:"card"`
	CardCheckUSD   float64 `json:"cardCheckUsd"`
	CardCheckError string  `json:"cardCheckError,omitempty"`
	AddCardURL     string  `json:"addCardUrl"`
	Summary        string  `json:"summary"`
	// Expect is the node's words on what to expect (at the card check,
	// or on a node with billing off).
	Expect            string      `json:"expect,omitempty"`
	BillingOff        bool        `json:"billingOff"`
	FreeSandboxes     int         `json:"freeSandboxes,omitempty"`
	FreeSandboxesLeft int         `json:"freeSandboxesLeft,omitempty"`
	FreeUse           bool        `json:"freeUse,omitempty"`
	FreeLimits        *FreeLimits `json:"freeLimits,omitempty"`
	AutoTopUp         *AutoTopUp  `json:"autoTopUp,omitempty"`
	BalanceUSD        float64     `json:"balanceUsd"`
	// Charges is ChargesDummy while the node only simulates charges.
	Charges string `json:"charges,omitempty"`
	// CheckedAt is when Observer read it (not the node's).
	CheckedAt time.Time `json:"checkedAt,omitzero"`
}

// AutoTopUp is the account's auto top-up: the card is charged AmountUSD
// whenever the balance falls below BelowUSD, while Enabled.
type AutoTopUp struct {
	Enabled   bool    `json:"enabled"`
	AmountUSD float64 `json:"amountUsd"`
	BelowUSD  float64 `json:"belowUsd"`
	MinUSD    float64 `json:"minUsd,omitempty"`
	MaxUSD    float64 `json:"maxUsd,omitempty"`
}

// Offer reads the account's plan; nil and no error for an org without
// one (404 no_offer, or a node older than the offer).
func (c *Client) Offer(ctx context.Context) (*Plan, error) {
	var p Plan
	err := c.Do(ctx, http.MethodGet, "/v1/offer", nil, &p)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	p.Card, p.CardCheckError, p.Summary = PlainLine(p.Card), PlainLine(p.CardCheckError), PlainLine(p.Summary)
	p.AddCardURL, p.Expect = PlainLine(p.AddCardURL), PlainLine(p.Expect)
	p.Grant = PlainLine(p.Grant)
	plainGrant(p.Starter)
	plainGrant(p.Verified)
	if !strings.HasPrefix(p.AddCardURL, c.URL+"/") {
		// Only the node's own page is ever shown as where to add a card.
		p.AddCardURL = c.URL + "/app/#/billing"
	}
	return &p, nil
}

// starterModel reports whether the node sent the Starter offer.
func (p *Plan) starterModel() bool {
	return p.Grant != "" || p.Starter != nil || p.Verified != nil
}

// CardLine says what the person may do about a card, or "" when nothing
// is needed (a checked card, billing off, or a node without the card
// gate).
// no-bare-usd:allow (SandHold's plan terms, not a developer's coding spend)
func (p *Plan) CardLine() string {
	if p == nil || p.BillingOff || p.Card == "checked" || (!p.CardGate && !p.starterModel()) {
		return ""
	}
	check := fmt.Sprintf("checked with a %s charge, refunded at once", usdText(p.CardCheckUSD))
	switch {
	case p.CardNeeded && p.Card == "failed":
		return fmt.Sprintf("The last card's check failed (%s). Add another card to start more sandboxes: %s (%s).", p.CardCheckError, p.AddCardURL, check)
	case p.CardNeeded && p.starterModel():
		return fmt.Sprintf("Your Starter credit has ended. Add a card to keep going: %s (%s).", p.AddCardURL, check)
	case p.CardNeeded:
		return fmt.Sprintf("Add a card to start more sandboxes: %s (%s).", p.AddCardURL, check)
	case p.starterModel():
		if p.Grant == GrantVerified {
			return ""
		}
		if v := verifiedTerms(p.Verified); v != "" {
			return fmt.Sprintf("Add a card for a verified month (%s): %s, at %s.", check, v, p.AddCardURL)
		}
		return fmt.Sprintf("Add a card any time at %s (%s).", p.AddCardURL, check)
	}
	// A node older than the Starter offer: sandboxes left before a card.
	left := fmt.Sprintf("%d of %d sandboxes left", p.SkipsLeft, p.CardSkips)
	if strings.Contains(p.Summary, left) {
		// The node's summary already named the sandboxes left; repeat only
		// what it did not (where to add a card, and the check's terms).
		return fmt.Sprintf("Add a card any time at %s (%s).", p.AddCardURL, check)
	}
	return fmt.Sprintf("%s before a card is needed; add one any time at %s (%s).", left, p.AddCardURL, check)
}

// LimitsLine names the limits of the grant the account is on (Starter or
// the verified month), else the limits an older node put on free use
// (freeLimits); "" when the node sent neither. It is the same line the
// dashboard's SandHold plan box shows.
func (p *Plan) LimitsLine() string {
	if p == nil {
		return ""
	}
	switch {
	case p.Grant == GrantStarter && p.Starter != nil:
		return p.Starter.Line(p.GrantUntil)
	case p.Grant == GrantVerified && p.Verified != nil:
		return p.Verified.Line(p.GrantUntil)
	case p.Grant == "" && p.BillingOff && p.Starter != nil:
		return p.Starter.Line(nil)
	}
	if p.FreeLimits == nil || p.FreeLimits.MaxRunMinutes <= 0 {
		return ""
	}
	l := p.FreeLimits
	parts := []string{fmt.Sprintf("each sandbox up to %d min", l.MaxRunMinutes)}
	if l.CPU != "" {
		parts = append(parts, l.CPU+" vCPU")
	}
	if l.Memory != "" {
		parts = append(parts, strings.Replace(l.Memory, "Gi", " GiB", 1)+" memory")
	}
	if l.Disk != "" {
		parts = append(parts, strings.Replace(l.Disk, "Gi", " GiB", 1)+" disk")
	}
	if l.AtOnce > 0 {
		parts = append(parts, fmt.Sprintf("%d at a time", l.AtOnce))
	}
	if l.PerDay > 0 {
		parts = append(parts, fmt.Sprintf("%d a day", l.PerDay))
	}
	if l.Total > 0 {
		parts = append(parts, fmt.Sprintf("%d in all", l.Total))
	}
	return "Free use: " + strings.Join(parts, ", ") + "."
}

// ExpectLine is what to expect, in the node's words ("" when it says
// nothing, or a checked card on a node with billing on: then it was said
// already).
func (p *Plan) ExpectLine() string {
	if p == nil || (!p.BillingOff && p.Card == "checked") {
		return ""
	}
	return p.Expect
}
