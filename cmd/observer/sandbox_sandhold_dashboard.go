//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_dashboard.go is the SandHold row on the dashboard's
// Terminals > Sandboxes tab: where runs can go on the connected node, and the
// node's advisor inside Observer.
//
//   - GET  /api/terminal/sandbox/sandhold reads only local facts (the
//     connection record and the environment), like the row's probe: never
//     the key, never the node.
//   - GET  /api/terminal/sandbox/sandhold/advise asks the node for its three
//     questions, and POST answers them and returns the node's advice. Both
//     run only when the person presses the panel's button, and send the key
//     only to the node that issued it, from this daemon (the browser never
//     sees it: every answer is scrubbed of it before it is written).
//
// All three are owner-local (a paired remote viewer reaches none), and both
// advisor calls need the hosted panel's confirm token (a header another
// site cannot send). Nothing here is logged.

// sandholdAdviseTimeout bounds one call to the node.
const sandholdAdviseTimeout = 20 * time.Second

// sandholdConnectCommand is the exact command the panel shows: with no
// node it connects to SandHold's public node (sandhold.DefaultNode), where
// a new person signs up in the same browser step.
const sandholdConnectCommand = "observer sandbox connect"

// sandholdOfferText is shown before connecting: SandHold's free offer as
// its defaults (the canonical short form, 2026-12-06). Every amount is the
// node's own setting, so the node's live offer is read at connect
// (sandholdNodeOffer) and shown on the card then.
const sandholdOfferText = "Start free with no card: $10 of credit for 14 days on Sealed sandboxes. Pass a $1 card check (refunded at once) for a verified month: up to $80 of use in your first 30 days, Vault included. Press Connect to see this node's own offer."

// sandholdPlanView is where the connected account stands in the
// free offer, as the node last said (at connect, or the panel's
// refresh). Nil for an org without the offer.
type sandholdPlanView struct {
	Summary string `json:"summary"`
	// Grant is the grant the account is on: "starter", "verified" or ""
	// (none, or a node older than the Starter offer).
	Grant       string `json:"grant,omitempty"`
	GrantUntil  string `json:"grant_until,omitempty"`
	InFreeMonth bool   `json:"in_free_month"`
	DaysLeft    int    `json:"days_left"`
	FreeUntil   string `json:"free_until,omitempty"`
	CardGate    bool   `json:"card_gate"`
	SkipsLeft   int    `json:"skips_left"`
	CardSkips   int    `json:"card_skips"`
	CardNeeded  bool   `json:"card_needed"`
	// Card is none, checked, unchecked or failed.
	Card string `json:"card"`
	// CardLine is what the person may do about a card ("" when nothing).
	CardLine string `json:"card_line,omitempty"`
	// FreeLimits names the limits of the account's grant (Starter or the
	// verified month), or an older node's limits on free use ("" when the
	// node sent neither).
	FreeLimits string `json:"free_limits,omitempty"`
	// Expect is what to expect, in the node's words (at the card check,
	// or on a node with billing off; "" when nothing to add).
	Expect     string `json:"expect,omitempty"`
	BillingOff bool   `json:"billing_off,omitempty"`
	AddCardURL string `json:"add_card_url,omitempty"`
	CheckedAt  string `json:"checked_at,omitempty"`
}

func sandholdPlanOf(p *sandhold.Plan) *sandholdPlanView {
	if p == nil {
		return nil
	}
	v := &sandholdPlanView{
		Summary: sandhold.PlainLine(p.Summary), Grant: sandhold.PlainLine(p.Grant), InFreeMonth: p.InFreeMonth, DaysLeft: p.DaysLeft,
		CardGate: p.CardGate, SkipsLeft: p.SkipsLeft, CardSkips: p.CardSkips, CardNeeded: p.CardNeeded,
		Card: sandhold.PlainLine(p.Card), CardLine: sandhold.PlainLine(p.CardLine()),
		FreeLimits: sandhold.PlainLine(p.LimitsLine()),
		Expect:     sandhold.PlainLine(p.ExpectLine()), BillingOff: p.BillingOff, AddCardURL: sandhold.PlainLine(p.AddCardURL),
	}
	if p.GrantUntil != nil {
		v.GrantUntil = p.GrantUntil.UTC().Format(time.RFC3339)
	}
	if p.FreeUntil != nil {
		v.FreeUntil = p.FreeUntil.UTC().Format(time.RFC3339)
	}
	if !p.CheckedAt.IsZero() {
		v.CheckedAt = p.CheckedAt.UTC().Format(time.RFC3339)
	}
	return v
}

// The bounds of a set of answers the daemon forwards.
const (
	sandholdAnswerMax   = 64
	sandholdReachMax    = 32
	sandholdHostNameMax = 253
)

// sandholdOfferView is one isolation the node offered at connect, in its
// words: the tier ("shielded"), its title ("Shielded"), what it means, and
// the networks it can give ("none", "limited", "open").
type sandholdOfferView struct {
	Tier     string   `json:"tier"`
	Title    string   `json:"title"`
	Means    string   `json:"means,omitempty"`
	Networks []string `json:"networks"`
	Default  bool     `json:"default,omitempty"`
}

// sandholdPlaceView is the answer of GET /api/terminal/sandbox/sandhold.
type sandholdPlaceView struct {
	// Connected is true when a run could name a node: a saved sign-in, or
	// SANDHOLD_URL with SANDHOLD_API_KEY in the daemon's environment.
	Connected bool   `json:"connected"`
	Node      string `json:"node,omitempty"`
	User      string `json:"user,omitempty"`
	Org       string `json:"org,omitempty"`
	// ExpiresAt is when the saved key stops working; Expired once past.
	ExpiresAt string `json:"expires_at,omitempty"`
	Expired   bool   `json:"expired,omitempty"`
	// KeyStore says where the key is kept, in words (never the key).
	KeyStore string `json:"key_store,omitempty"`
	// FromEnv: SANDHOLD_API_KEY is set and wins over a saved sign-in.
	FromEnv      bool                `json:"from_env,omitempty"`
	Offers       []sandholdOfferView `json:"offers"`
	TargetsError string              `json:"targets_error,omitempty"`
	// Problem is why the connection record could not be read.
	Problem string `json:"problem,omitempty"`
	// ComponentActive: the SandHold sandboxes component is turned on, so a
	// sandboxed terminal can run on the node (it must also be in the
	// enabled backends).
	ComponentActive bool   `json:"component_active"`
	ConnectCommand  string `json:"connect_command"`
	ConfirmToken    string `json:"confirm_token"`
	// DefaultNode is where the connect command goes with no node named.
	DefaultNode string `json:"default_node"`
	// Offer is the free offer, shown while nothing is connected.
	Offer string `json:"offer,omitempty"`
	// Plan is the connected account's offer state (nil without one).
	Plan *sandholdPlanView `json:"plan,omitempty"`
	// Via is how this machine reaches the node: "key" (a key from the
	// node's browser sign-in, kept in the keystore), "org" (an enrolled
	// member of the Observer org: short-lived tokens, no key kept) or "env"
	// (SANDHOLD_API_KEY in the daemon's environment). Empty when not
	// connected.
	Via string `json:"via,omitempty"`
	// Issuer is the org's token service, for an org connection.
	Issuer string `json:"issuer,omitempty"`
	// OrgConnect: this machine can connect as an enrolled member of the
	// Observer org in one step (the card's "Connect through your org"), to
	// OrgNode.
	OrgConnect bool   `json:"org_connect,omitempty"`
	OrgNode    string `json:"org_node,omitempty"`
	// Connect is the dashboard sign-in in progress, so a reloaded page shows
	// its code again (nil when none runs).
	Connect *sandholdFlowView `json:"connect,omitempty"`
	// Use is where Use SandHold stands (sandbox_sandhold_use.go): what it
	// would change, or what Stop using SandHold would put back. Nil when the
	// config could not be read.
	Use *sandholdUseView `json:"use,omitempty"`
}

// sandholdDashboardRoutes are the row's routes on the dashboard. The
// /api/terminal/sandbox prefix puts them under the terminals.sandbox
// component's guard, and the terminals section's governance.
func sandholdDashboardRoutes(configPath string, caller sandholdCaller) []dashapi.ExtraRoute {
	sec := dashapi.Section("terminals")
	return append([]dashapi.ExtraRoute{
		{Pattern: "GET /api/terminal/sandbox/sandhold", Capability: dashapi.CapabilityLocal, Section: sec, Handler: func(w http.ResponseWriter, r *http.Request) {
			sandholdPlaceHandler(w, r, configPath)
		}},
		{Pattern: "GET /api/terminal/sandbox/sandhold/advise", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdAdviseQuestionsHandler},
		{Pattern: "POST /api/terminal/sandbox/sandhold/advise", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdAdviseHandler},
		{Pattern: "GET /api/terminal/sandbox/sandhold/plan", Capability: dashapi.CapabilityLocal, Section: sec, Handler: sandholdPlanHandler},
	}, append(append(sandholdConnectRoutes(configPath, caller), sandholdUseRoutes(configPath, caller)...), sandholdProfilesRoutes(configPath, caller)...)...)
}

// sandholdComponentActive reports whether the SandHold sandboxes component
// is selected under the config at cfgPath (a variable so tests set it).
var sandholdComponentActive = func(cfgPath string) bool {
	cfg, _, err := config.LoadGovernance(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		return false
	}
	return sandboxDriverSelected(componentSnapshotForConfig(cfg), sandholdComponent)
}

// sandholdPlace is the row's view over local facts only.
func sandholdPlace(observerDir string, now time.Time) sandholdPlaceView {
	v := sandholdPlaceView{Offers: []sandholdOfferView{}, ConnectCommand: sandholdConnectCommand, DefaultNode: sandhold.DefaultNode}
	conn, err := sandholdLoadConnection(observerDir)
	v.FromEnv = sandholdEnvKeySet()
	switch {
	case err != nil:
		v.Problem = "the SandHold connection record could not be read (" + sandhold.PlainLine(err.Error()) + "); connect again"
	case conn != nil:
		v.Connected = true
		// The panel says "signed in as <user> in <org>": a self-serve person
		// by name, "your own account", with no org id.
		v.Node = conn.URL
		v.User, v.Org = conn.Who()
		v.KeyStore = sandhold.PlainLine(conn.KeyStore)
		v.TargetsError = sandhold.PlainLine(conn.TargetsError)
		if !conn.ExpiresAt.IsZero() {
			v.ExpiresAt = conn.ExpiresAt.UTC().Format(time.RFC3339)
			v.Expired = conn.Expired(now)
		}
		v.Plan = sandholdPlanOf(conn.Plan)
		v.Via = "key"
		if conn.OrgToken != nil {
			v.Via, v.Issuer = "org", sandhold.PlainLine(conn.OrgToken.Issuer)
		}
		for _, o := range conn.Offers {
			v.Offers = append(v.Offers, sandholdOfferView{
				Tier: sandhold.PlainLine(o.Tier), Title: sandhold.TierTitle(sandhold.PlainLine(o.Tier)),
				Means: sandhold.PlainLine(o.Means), Networks: o.Networks, Default: o.Default,
			})
		}
	}
	if v.FromEnv {
		if node := sandholdNode(observerDir); node != "" {
			v.Connected, v.Node, v.Via = true, node, "env"
		}
	}
	if !v.Connected && v.Problem == "" {
		v.Offer = sandholdOfferText
	}
	return v
}

func sandholdPlaceHandler(w http.ResponseWriter, r *http.Request, configPath string) {
	tok := hostedConfirmToken(w, r)
	obs, err := hostedObserverDir()
	if err != nil {
		sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()}, "")
		return
	}
	v := sandholdPlace(obs, time.Now())
	v.ComponentActive = sandholdComponentActive(configPath)
	v.ConfirmToken = tok
	if sandholdDashOrgReady != nil {
		v.OrgConnect, v.OrgNode = sandholdDashOrgReady(configPath)
	}
	if f := sandholdFlow.current(); sandholdFlowRunning(f.State) {
		v.Connect = &f
	}
	if u, err := sandholdUsePlanView(configPath, obs); err == nil {
		v.Use = &u
	}
	sandholdDashJSON(w, http.StatusOK, v, "")
}

// sandholdAdviseClient is a client of the connected node with its key, or
// the refusal to write when there is none. The key is returned so every
// answer can be scrubbed of it.
func sandholdAdviseClient(w http.ResponseWriter) (*sandhold.Client, string, bool) {
	obs, err := hostedObserverDir()
	if err != nil {
		sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()}, "")
		return nil, "", false
	}
	c, key, err := sandholdConnectedClient(obs)
	if err != nil {
		sandholdDashJSON(w, http.StatusConflict, map[string]string{
			"error": err.Error(),
			"fix":   "press Connect on Terminals > Sandboxes, or run " + sandholdConnectCommand,
		}, key)
		return nil, "", false
	}
	return c, key, true
}

// errSandholdNotConnected is a machine with no usable connection to a node.
var errSandholdNotConnected = errors.New("this machine is not connected to a SandHold node")

// sandholdConnectedClient is a client of the connected node with the
// connection this machine has: the account's key (saved, or
// SANDHOLD_API_KEY). The key is returned so an answer can be scrubbed of
// it. The dashboard's node calls and `observer sandbox open` share it.
func sandholdConnectedClient(obs string) (*sandhold.Client, string, error) {
	cred, err := sandholdHostedCredential(obs)
	key := cred.Get(sandhold.EnvKey)
	if err != nil || key == "" || cred.Endpoint == "" {
		return nil, key, errSandholdNotConnected
	}
	return sandholdNewClient(cred.Endpoint, key), key, nil
}

// sandholdNewClient builds the advisor's client (a variable so tests point
// it at a fake node).
var sandholdNewClient = sandhold.NewClient

// sandholdGetConfirmed checks the confirm token of a GET that calls the
// node: a page on another site could otherwise make the browser send it
// (an image, a link) and so make this daemon call the node. The token's
// header is one no other site can set.
func sandholdGetConfirmed(w http.ResponseWriter, r *http.Request) bool {
	h := strings.TrimSpace(r.Header.Get(hostedConfirmHeader))
	ck, err := r.Cookie(hostedConfirmCookie)
	if h == "" || err != nil || subtle.ConstantTimeCompare([]byte(h), []byte(strings.TrimSpace(ck.Value))) != 1 {
		sandholdDashJSON(w, http.StatusForbidden, map[string]string{"error": "missing or mismatched confirm token", "fix": "reload the page"}, "")
		return false
	}
	return true
}

// sandholdPlanHandler serves GET /api/terminal/sandbox/sandhold/plan: the
// account's free offer, read from the node now (the panel's
// refresh button) and kept in the connection record.
func sandholdPlanHandler(w http.ResponseWriter, r *http.Request) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	p, err := c.Offer(ctx)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	if p != nil {
		p.CheckedAt = time.Now().UTC()
	}
	// Kept for the panel and status, only for the node the record names.
	if obs, err := hostedObserverDir(); err == nil {
		if conn, err := sandholdLoadConnection(obs); err == nil && conn != nil && sandhold.SameNodeURL(conn.URL, c.URL) {
			conn.Plan = p
			_ = sandholdSaveConnection(obs, *conn)
		}
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "plan": sandholdPlanOf(p)}, key)
}

// sandholdAdviseQuestionsHandler serves GET /api/terminal/sandbox/sandhold/advise.
func sandholdAdviseQuestionsHandler(w http.ResponseWriter, r *http.Request) {
	if !sandholdGetConfirmed(w, r) {
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	qs, err := c.AdviseQuestions(ctx)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "questions": qs}, key)
}

// sandholdAdviseHandler serves POST /api/terminal/sandbox/sandhold/advise:
// {"runs", "trust", "reach": {"packages", "hosts"}}.
func sandholdAdviseHandler(w http.ResponseWriter, r *http.Request) {
	if !hostedConfirmed(w, r) {
		return
	}
	var in sandhold.AdviseRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": "the answers are not the JSON expected"}, "")
		return
	}
	if msg := sandholdAnswersProblem(in); msg != "" {
		sandholdDashJSON(w, http.StatusBadRequest, map[string]string{"error": msg}, "")
		return
	}
	c, key, ok := sandholdAdviseClient(w)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), sandholdAdviseTimeout)
	defer cancel()
	a, err := c.Advise(ctx, in)
	if err != nil {
		sandholdWriteNodeError(w, err, key)
		return
	}
	sandholdDashJSON(w, http.StatusOK, map[string]any{"node": c.URL, "advice": a}, key)
}

// sandholdAnswersProblem checks a set of answers before it goes to the
// node: short, plain words, a bounded reach. The node judges what they
// mean.
func sandholdAnswersProblem(in sandhold.AdviseRequest) string {
	bad := func(s string, max int) bool {
		return len(s) > max || strings.ContainsFunc(s, func(r rune) bool { return r < 0x20 || r == 0x7f })
	}
	switch {
	case bad(in.Runs, sandholdAnswerMax) || bad(in.Trust, sandholdAnswerMax):
		return "an answer is too long or holds a control character"
	case len(in.Reach.Packages) > sandholdReachMax || len(in.Reach.Hosts) > sandholdReachMax:
		return "too many places to reach"
	}
	for _, p := range in.Reach.Packages {
		if p == "" || bad(p, sandholdAnswerMax) {
			return "a package source is empty, too long or holds a control character"
		}
	}
	for _, h := range in.Reach.Hosts {
		if h == "" || bad(h, sandholdHostNameMax) || strings.ContainsAny(h, " /") {
			return "a host name is empty, too long or not a host name"
		}
	}
	return ""
}

// sandholdWriteNodeError writes a failed call: the node's refusal in its
// own words (why and the fix) as 422, anything else as 502.
func sandholdWriteNodeError(w http.ResponseWriter, err error, key string) {
	var ae *sandhold.APIError
	if errors.As(err, &ae) {
		sandholdDashJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": sandhold.PlainLine(ae.Msg), "fix": sandhold.PlainLine(ae.Fix), "node_status": ae.Status, "code": ae.Code}, key)
		return
	}
	sandholdDashJSON(w, http.StatusBadGateway, map[string]string{"error": sandhold.PlainLine(err.Error())}, key)
}

// sandholdDashJSON writes v with every occurrence of key replaced, so a
// node that echoes the key back (or an error that carries it) never puts
// it in the browser.
func sandholdDashJSON(w http.ResponseWriter, status int, v any, key string) {
	// Not HTML-escaped: the command shown reads "<node-url>", and the page
	// renders text, never markup.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		http.Error(w, "the answer could not be encoded", http.StatusInternalServerError)
		return
	}
	b := buf.Bytes()
	if key != "" {
		b = bytes.ReplaceAll(b, []byte(key), []byte("[the key]"))
		// The key as JSON writes it, should it hold a character JSON
		// escapes.
		if q, err := json.Marshal(key); err == nil {
			b = bytes.ReplaceAll(b, bytes.Trim(q, `"`), []byte("[the key]"))
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}
