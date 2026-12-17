//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/keystore"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_register.go is the one-step SandHold sign-up (Rahul,
// 2026-12-14: "seamless means exactly that"; SandHold contract C1): this
// machine registers with the node by a signed request instead of the
// browser sign-in, and the node gives it an API key at once (for a new
// machine, a new personal account on the Starter grant; for a machine it
// knows, a new key for the same account). Three callers share it, each
// through sandholdRegisterKeep, which keeps the grant the way the browser
// sign-in's is kept (sandholdKeepGrant: keystore, connection record, the
// old key revoked):
//
//   - Use SandHold, when this machine is not connected (the card's button,
//     `observer sandbox use sandhold`, sandbox_sandhold_use_oneclick.go);
//   - Connect with no node named (the card's Connect, `observer sandbox
//     connect` with no saved connection);
//   - the silent renewal of a kept key that expired or is about to, or that
//     a node refused with 401 (sandholdRenewKey, from the one seam a launch
//     resolves its credential at, sandholdHostedCredential, and from the
//     box client's 401).
//
// Device key custody: one Ed25519 key per node, made the first time this
// machine registers there, kept in the keystore under the API key's service
// (the OS keychain, or its owner-only file fallback) as its own record. It
// never leaves this machine: only its public half and signatures go, and
// only to its own node; it is never logged (sandhold.DeviceKey prints its
// public id only), and Disconnect removes it. The connection record carries
// its public id only, so the probe can tell a renewable key without opening
// the keychain (invariant I6).

// sandholdRenewBefore is how long before a kept key's expiry the renewal
// starts.
const sandholdRenewBefore = 24 * time.Hour

// sandholdRegisterTimeout bounds one register (the GET and the POST).
const sandholdRegisterTimeout = 30 * time.Second

// ---- device key custody -----------------------------------------------------

// sandholdLoadDevice reads the device key for node: nil and no error when
// this machine holds none. The default node's key is looked for under each
// of its names (sandhold.NodeNames), so a key made when the node was called
// by its old name keeps the same account; the record is not rewritten (its
// URL stays the name it was made under, and it is saved back there).
func sandholdLoadDevice(observerDir, node string) (*sandhold.DeviceRecord, error) {
	ks := sandholdKeystoreOpen(observerDir)
	for _, name := range sandhold.NodeNames(node) {
		raw, err := ks.Get(sandhold.DeviceRecordName(name))
		if errors.Is(err, keystore.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("the SandHold device key could not be read from the keystore: %w", err)
		}
		r, err := sandhold.DecodeDevice([]byte(raw))
		if err != nil {
			return nil, err
		}
		if !sandhold.SameNodeURL(r.URL, node) {
			return nil, errors.New("the saved SandHold device key is for another node")
		}
		return &r, nil
	}
	return nil, nil
}

// sandholdSaveDevice keeps a device key.
func sandholdSaveDevice(observerDir string, r sandhold.DeviceRecord) error {
	b, err := sandhold.EncodeDevice(r)
	if err != nil {
		return err
	}
	if err := sandholdKeystoreOpen(observerDir).Set(sandhold.DeviceRecordName(r.URL), string(b)); err != nil {
		return fmt.Errorf("the SandHold device key could not be stored: %w", err)
	}
	return nil
}

// sandholdForgetDevice removes the device key for node under each of its
// names (none is not an error).
func sandholdForgetDevice(observerDir, node string) error {
	if node == "" {
		return nil
	}
	for _, name := range sandhold.NodeNames(node) {
		if err := sandholdForgetDeviceRecord(observerDir, name); err != nil {
			return err
		}
	}
	return nil
}

// sandholdForgetDeviceRecord removes the one device record kept under name.
func sandholdForgetDeviceRecord(observerDir, name string) error {
	if err := sandholdKeystoreOpen(observerDir).Delete(sandhold.DeviceRecordName(name)); err != nil && !errors.Is(err, keystore.ErrNotFound) {
		return fmt.Errorf("the SandHold device key could not be removed from the keystore: %w", err)
	}
	return nil
}

// ---- the register ------------------------------------------------------------

// errSandholdNoDevice: a renewal found no device key for the node.
var errSandholdNoDevice = errors.New("this machine holds no device key for that node")

// sandholdTermsChanged is a register the node refused because SandHold's
// Terms or DPA changed since the person was shown them (and a fresh read
// found other versions): the person must look again.
type sandholdTermsChanged struct {
	info *sandhold.RegisterInfo
}

func (e *sandholdTermsChanged) Error() string {
	return "SandHold's Terms or DPA changed since they were shown"
}

// sandholdRegisterKeep registers this machine with node and keeps the key it
// gets. accept is what the person accepted (the versions shown); nil is a
// renewal, which needs a device key already and sends the versions accepted
// when it was made. A new device key is kept before the request goes, so
// the key the node records is never one this machine lost.
func sandholdRegisterKeep(ctx context.Context, deps sandholdDeps, node string, accept *sandhold.Accept, note func(string)) (sandholdKept, sandhold.Registration, error) {
	if deps.now == nil {
		deps.now = time.Now
	}
	ctx, cancel := context.WithTimeout(ctx, sandholdRegisterTimeout)
	defer cancel()
	dev, err := sandholdLoadDevice(deps.observerDir, node)
	if err != nil && accept == nil {
		return sandholdKept{}, sandhold.Registration{}, err
	}
	made := false
	switch {
	case dev == nil && accept == nil:
		return sandholdKept{}, sandhold.Registration{}, errSandholdNoDevice
	case dev == nil:
		// None yet (or one that does not parse, replaced): make it.
		k, kerr := sandhold.NewDeviceKey(deps.random)
		if kerr != nil {
			return sandholdKept{}, sandhold.Registration{}, kerr
		}
		dev = &sandhold.DeviceRecord{URL: node, Key: k, Accepted: *accept, Created: deps.now().UTC()}
		if serr := sandholdSaveDevice(deps.observerDir, *dev); serr != nil {
			return sandholdKept{}, sandhold.Registration{}, serr
		}
		made = true
	}
	acc := dev.Accepted
	if accept != nil {
		acc = *accept
	}
	c := sandhold.NewClient(node, "")
	clientID := sandholdClientID(deps.hostname)
	reg, err := c.Register(ctx, dev.Key, clientID, acc, deps.now(), deps.random)
	var re *sandhold.RegisterError
	if errors.As(err, &re) && re.Code == sandhold.RegisterTermsChanged && accept != nil {
		// Read the versions again, once: the same ones as shown (the node
		// was mid-change) are sent again; others are the person's to see.
		info, ierr := c.RegisterInfo(ctx)
		if ierr == nil && info.Accept() == acc {
			reg, err = c.Register(ctx, dev.Key, clientID, acc, deps.now(), deps.random)
		} else if ierr == nil {
			err = &sandholdTermsChanged{info: info}
		}
	}
	if err != nil {
		if made {
			// Nothing was made at the node with it: do not keep it (only
			// the record just made; a key under another name stays).
			_ = sandholdForgetDeviceRecord(deps.observerDir, dev.URL)
		}
		return sandholdKept{}, sandhold.Registration{}, err
	}
	if accept != nil && dev.Accepted != *accept {
		dev.Accepted = *accept
		if serr := sandholdSaveDevice(deps.observerDir, *dev); serr != nil && note != nil {
			note("Note: the versions of SandHold's Terms you accepted could not be saved with the device key (" + sandhold.PlainLine(serr.Error()) + ").")
		}
	}
	k, err := sandholdKeepGrant(ctx, deps, node, reg.Grant, dev.Key.ID(), note)
	return k, reg, err
}

// ---- silent renewal -----------------------------------------------------------

// sandholdRenewMu makes one renewal at a time in this process: two launches
// that find the key expired get the one new key.
var sandholdRenewMu sync.Mutex

// sandholdRenewDeps are the seams a renewal runs with (a variable so tests
// give a temporary keystore).
var sandholdRenewDeps = func(observerDir string) sandholdDeps {
	return sandholdDeps{observerDir: observerDir, now: time.Now, hostname: os.Hostname, lookupEnv: os.LookupEnv}
}

// sandholdRenewKey gets a new key for node by the device register, when this
// machine holds a device key for it, and keeps it. old is the key the caller
// was using ("" for none): when the kept key is already another one (a
// renewal that ran meanwhile), that one is returned and the node is not
// asked.
func sandholdRenewKey(ctx context.Context, observerDir, node, old string) (string, error) {
	sandholdRenewMu.Lock()
	defer sandholdRenewMu.Unlock()
	if saved, err := sandholdLoadCredential(observerDir); err == nil && saved != nil && sandhold.SameNodeURL(saved.URL, node) && old != "" && saved.Key != old {
		return saved.Key, nil
	}
	_, reg, err := sandholdRegisterKeep(ctx, sandholdRenewDeps(observerDir), node, nil, nil)
	if err != nil {
		return "", err
	}
	return reg.Key, nil
}

// sandholdRenewRow is one row of when a launch renews the kept key: the
// first row whose test holds decides.
type sandholdRenewRow struct {
	is    func(conn *sandhold.Connection, now time.Time) bool
	renew bool
}

// sandholdRenewRows is the table, walked top down.
var sandholdRenewRows = []sandholdRenewRow{
	{is: func(c *sandhold.Connection, _ time.Time) bool { return !c.Renewable() }, renew: false},
	{is: func(c *sandhold.Connection, _ time.Time) bool { return c.ExpiresAt.IsZero() }, renew: false},
	{is: func(c *sandhold.Connection, now time.Time) bool {
		return now.After(c.ExpiresAt.Add(-sandholdRenewBefore))
	}, renew: true},
	{is: func(*sandhold.Connection, time.Time) bool { return true }, renew: false},
}

// sandholdShouldRenew walks sandholdRenewRows.
func sandholdShouldRenew(conn *sandhold.Connection, now time.Time) bool {
	if conn == nil {
		return false
	}
	for _, row := range sandholdRenewRows {
		if row.is(conn, now) {
			return row.renew
		}
	}
	return false
}

// sandholdRenewIfDue renews the kept key before a launch reads it, when it
// has expired or expires within sandholdRenewBefore and this machine can
// renew it. A renewal that fails is an error only when the key has already
// expired (a key still working is used as it is).
func sandholdRenewIfDue(observerDir string) error {
	conn, err := sandholdLoadConnection(observerDir)
	if err != nil || conn == nil {
		return nil
	}
	now := time.Now()
	if !sandholdShouldRenew(conn, now) {
		return nil
	}
	if envURL := sandholdEnv(sandhold.EnvURL); envURL != "" {
		if u, uerr := sandhold.NodeURL(envURL); uerr != nil || !sandhold.SameNodeURL(u, conn.URL) {
			return nil
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), sandholdRegisterTimeout)
	defer cancel()
	if _, err := sandholdRenewKey(ctx, observerDir, conn.URL, ""); err != nil && conn.Expired(now) {
		return fmt.Errorf("the key for %s expired and a new one could not be had (%s); connect again: observer sandbox connect", conn.URL, sandhold.PlainLine(err.Error()))
	}
	return nil
}

// ---- what the person is shown before the click ----------------------------

// sandholdAccountView is what Use SandHold (or Connect with no node named)
// does about an account, shown before the click.
type sandholdAccountView struct {
	// Needed: this machine is not connected, so the click connects it.
	Needed bool   `json:"needed"`
	Node   string `json:"node,omitempty"`
	// Defaulted: no node was named, so this is SandHold's public node.
	Defaulted bool `json:"defaulted,omitempty"`
	// OneStep: the node takes the one-step sign-up (no browser); Browser:
	// it predates it, so its sign-in page opens instead.
	OneStep bool `json:"one_step"`
	Browser bool `json:"browser,omitempty"`
	// Known: this machine registered there before, so the click connects
	// it again to the same account.
	Known bool `json:"known,omitempty"`
	// Open is false when the node takes no new accounts (Reason says why).
	Open   bool   `json:"open"`
	Reason string `json:"reason,omitempty"`
	// Terms and DPA are what the click accepts (absolute addresses), and
	// Privacy the node's privacy notice.
	Terms   sandhold.LegalDoc `json:"terms"`
	DPA     sandhold.LegalDoc `json:"dpa"`
	Privacy sandhold.LegalDoc `json:"privacy"`
	// Offer is the node's offer to a new account, in a line.
	Offer string `json:"offer,omitempty"`
	// Lines are the sentences shown, in order.
	Lines []string `json:"lines"`
	// Problem is why the node could not be read ("" when it could).
	Problem string `json:"problem,omitempty"`
	// Org: this machine is enrolled and its org delivered a SandHold node,
	// so the click connects through the org (the org's short-lived
	// tokens): no account is made, no Terms are accepted, no key is kept.
	// OrgNodeName is the org admin's label for Node.
	Org         bool   `json:"org,omitempty"`
	OrgNodeName string `json:"org_node_name,omitempty"`
}

// sandholdInfoCache keeps a node's register facts for a short while, so the
// card asking again does not call the node each time.
var sandholdInfoCache = struct {
	sync.Mutex
	m map[string]sandholdInfoEntry
}{m: map[string]sandholdInfoEntry{}}

type sandholdInfoEntry struct {
	info *sandhold.RegisterInfo
	err  error
	at   time.Time
}

// sandholdInfoTTL is how long a node's register facts are reused.
const sandholdInfoTTL = 2 * time.Minute

// sandholdRegisterInfo reads node's register facts (cached briefly; fresh
// forces a read).
func sandholdRegisterInfo(ctx context.Context, node string, fresh bool) (*sandhold.RegisterInfo, error) {
	now := time.Now()
	sandholdInfoCache.Lock()
	e, ok := sandholdInfoCache.m[node]
	sandholdInfoCache.Unlock()
	if ok && !fresh && now.Sub(e.at) < sandholdInfoTTL {
		return e.info, e.err
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := sandhold.NewClient(node, "").RegisterInfo(cctx)
	if err == nil || errors.Is(err, sandhold.ErrNoDeviceRegister) {
		sandholdInfoCache.Lock()
		sandholdInfoCache.m[node] = sandholdInfoEntry{info: info, err: err, at: now}
		sandholdInfoCache.Unlock()
	}
	return info, err
}

// sandholdConnected reports whether this machine reaches a node already: a
// connection record, or a key in the environment with its node.
func sandholdConnected(deps sandholdDeps) bool {
	if conn, err := sandholdLoadConnection(deps.observerDir); err == nil && conn != nil {
		return true
	}
	if deps.lookupEnv == nil {
		return false
	}
	k, _ := deps.lookupEnv(sandhold.EnvKey)
	u, _ := deps.lookupEnv(sandhold.EnvURL)
	return strings.TrimSpace(k) != "" && strings.TrimSpace(u) != ""
}

// sandholdAccount says what the click does about an account: nothing when
// this machine is connected, else the node it registers with and what that
// accepts (it reads the node's register facts).
func sandholdAccount(ctx context.Context, deps sandholdDeps, fresh bool) sandholdAccountView {
	if sandholdConnected(deps) {
		return sandholdAccountView{Lines: []string{}}
	}
	v := sandholdAccountView{Needed: true}
	if p, ok := deps.org.delivered(); ok {
		v.Org, v.Node, v.OrgNodeName = true, p.Node, sandhold.PlainLine(p.NodeName)
		v.Lines = sandholdAccountLines(v)
		return v
	}
	node, defaulted, err := sandholdConnectNode(deps, "")
	if err != nil {
		v.Problem = sandhold.PlainLine(err.Error())
		v.Lines = []string{"The SandHold node address is not usable: " + v.Problem}
		return v
	}
	v.Node, v.Defaulted = node, defaulted
	if dev, derr := sandholdLoadDevice(deps.observerDir, node); derr == nil && dev != nil {
		v.Known = true
	}
	info, err := sandholdRegisterInfo(ctx, node, fresh)
	switch {
	case errors.Is(err, sandhold.ErrNoDeviceRegister):
		v.Browser = true
	case err != nil:
		v.Problem = sandhold.PlainLine(err.Error())
	default:
		v.OneStep, v.Open, v.Reason = true, info.Open, info.Reason
		v.Terms, v.DPA, v.Privacy = sandholdLegalAt(node, info.Terms, "/legal/terms"), sandholdLegalAt(node, info.DPA, "/legal/dpa"), sandholdLegalAt(node, info.Privacy, "/legal/privacy")
		if l := info.Offer.Line(); l != "" {
			v.Offer = sandhold.PlainLine(l)
		}
	}
	v.Lines = sandholdAccountLines(v)
	return v
}

// sandholdLegalAt is a legal text's address made absolute under node
// (C1 sends absolute addresses; an older answer may send a path, and none
// means the node's usual page).
func sandholdLegalAt(node string, d sandhold.LegalDoc, fallback string) sandhold.LegalDoc {
	switch {
	case strings.HasPrefix(d.URL, "https://"), strings.HasPrefix(d.URL, "http://"):
	case strings.HasPrefix(d.URL, "/"):
		d.URL = node + d.URL
	default:
		d.URL = node + fallback
	}
	return d
}

// sandholdAccountLines are the sentences shown before the click, in plain
// words, from the view (pure).
func sandholdAccountLines(v sandholdAccountView) []string {
	if !v.Needed {
		return []string{}
	}
	var out []string
	switch {
	case v.Org:
		where := v.Node
		if v.OrgNodeName != "" {
			where = v.OrgNodeName + " (" + v.Node + ")"
		}
		return []string{"Connects this machine through your org to " + where + ": each call carries a short-lived token from your org. No SandHold account is made and no key is kept."}
	case v.Problem != "" && !v.Browser:
		return []string{"SandHold at " + v.Node + " could not be reached (" + v.Problem + "), so this machine cannot be connected now. Try again in a moment."}
	case v.Browser:
		return []string{"This SandHold node (" + v.Node + ") has no one-step sign-up yet: after this, its sign-in page opens, where you create an account or sign in."}
	case v.Known:
		out = append(out, "Connects this machine again to its SandHold account on "+v.Node+".")
	case !v.Open:
		reason := v.Reason
		if reason == "" {
			reason = "it is not taking new accounts right now"
		}
		return []string{"SandHold at " + v.Node + " cannot make an account for this machine: " + reason}
	default:
		out = append(out, "Creates a SandHold account for this machine on "+v.Node+".")
		if v.Offer != "" {
			out = append(out, v.Offer)
		}
	}
	out = append(out, "Pressing it accepts SandHold's Terms ("+v.Terms.URL+") and DPA ("+v.DPA.URL+").")
	return out
}

// sandholdAccountCanRegister reports a view the click can register under.
func sandholdAccountCanRegister(v sandholdAccountView) bool {
	return v.Needed && v.OneStep && (v.Open || v.Known) && v.Terms.Version != "" && v.DPA.Version != ""
}

// sandholdAccountRoute is GET /api/terminal/sandbox/sandhold/account: what
// Use SandHold or Connect would do about an account, read from the node
// (the place view itself reads only local facts). Owner-local, with the
// confirm token; a read.
func sandholdAccountRoute(configPath string) dashapi.ExtraRoute {
	return dashapi.ExtraRoute{
		Pattern: "GET /api/terminal/sandbox/sandhold/account", Capability: dashapi.CapabilityLocal, Section: dashapi.Section("terminals"),
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if !sandholdGetConfirmed(w, r) {
				return
			}
			deps, err := sandholdDashDeps(configPath)
			if err != nil {
				sandholdDashJSON(w, http.StatusInternalServerError, map[string]string{"error": sandhold.PlainLine(err.Error())})
				return
			}
			sandholdDashJSON(w, http.StatusOK, sandholdAccount(r.Context(), deps, r.URL.Query().Get("fresh") == "1"))
		},
	}
}

// sandholdRegisterRefusal is a register's failure as the card and the
// command line say it: the sentence, the fix and a code.
func sandholdRegisterRefusal(err error) (msg, fix, code string, status int) {
	var re *sandhold.RegisterError
	var tc *sandholdTermsChanged
	switch {
	case errors.As(err, &tc):
		return "SandHold's Terms or DPA changed since they were shown.", "Look at them again and press the button once more.", sandhold.RegisterTermsChanged, http.StatusConflict
	case errors.As(err, &re):
		status = http.StatusUnprocessableEntity
		if re.Code == sandhold.RegisterSignupLimit || re.Code == sandhold.RegisterSlowDown {
			status = http.StatusTooManyRequests
		}
		msg = re.Msg
		// The node's own words, which say why (how many accounts, which
		// clock), follow Observer's sentence.
		if d := strings.TrimRight(re.Detail, "."); d != "" {
			msg += " The node says: " + d + "."
		}
		return msg, re.Fix, re.Code, status
	case errors.Is(err, sandhold.ErrUnreachable):
		return "SandHold could not be reached: " + sandhold.PlainLine(err.Error()), "Check this machine's network, then try again.", "unreachable", http.StatusBadGateway
	default:
		return sandhold.PlainLine(err.Error()), "Try again.", "failed", http.StatusUnprocessableEntity
	}
}
