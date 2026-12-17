//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_use_oneclick.go is Use SandHold as one click (Rahul,
// 2026-12-14: a fresh install onto the default SandHold node with one
// click, no node address, no browser tab, no passkey, no command line):
// when this machine is not connected, the click first registers it with the
// node by the one-step sign-up (sandbox_sandhold_register.go), the account
// the person was shown before the click, and then makes the four settings
// (sandbox_sandhold_use.go). A refusal of the sign-up changes nothing. A
// node older than the one-step sign-up makes the settings and leaves its
// browser sign-in as the next step, said so. Both the card's button and
// `observer sandbox use sandhold` run this.

// sandholdUseAccountReq is the account half of a click: the node and the
// legal versions the person was shown (empty versions: the node had no
// one-step sign-up, so its browser sign-in follows).
type sandholdUseAccountReq struct {
	Node  string `json:"node"`
	Terms string `json:"terms"`
	DPA   string `json:"dpa"`
	// Org: the person was shown the org path (sandholdAccountView.Org), so
	// the click connects through the org, with no account and no Terms.
	Org bool `json:"org,omitempty"`
}

// sandholdUseStep is how a click connects this machine.
type sandholdUseStep string

const (
	sandholdUseStepNone     sandholdUseStep = "none"     // connected already, or no account half
	sandholdUseStepOrg      sandholdUseStep = "org"      // through the org, its delivered settings
	sandholdUseStepRegister sandholdUseStep = "register" // the one-step device sign-up
	sandholdUseStepBrowser  sandholdUseStep = "browser"  // the node's browser sign-in next
	sandholdUseStepStale    sandholdUseStep = "stale"    // the path shown is not the path now
)

// sandholdUseFacts are what decide a click's step.
type sandholdUseFacts struct {
	Connected bool // this machine already holds a connection
	Asked     bool // the click carries the account half
	Org       bool // the org path applies now (enrolled, settings delivered)
	AskedOrg  bool // the person was shown the org path
	Terms     bool // the click carries the Terms and DPA versions shown
}

// sandholdUseSteps is the ONE decision of how a click connects, walked top
// down: on an enrolled machine whose org delivered its SandHold settings
// the click connects through the org (no device account); otherwise the
// one-step device sign-up, else the node's browser sign-in. A path that
// changed since the list was shown is stale and changes nothing.
var sandholdUseSteps = []struct {
	name string
	when func(sandholdUseFacts) bool
	step sandholdUseStep
}{
	{"already connected", func(f sandholdUseFacts) bool { return f.Connected }, sandholdUseStepNone},
	{"no account half", func(f sandholdUseFacts) bool { return !f.Asked }, sandholdUseStepNone},
	{"org path shown and in force", func(f sandholdUseFacts) bool { return f.Org && f.AskedOrg }, sandholdUseStepOrg},
	{"org path came or went since shown", func(f sandholdUseFacts) bool { return f.Org != f.AskedOrg }, sandholdUseStepStale},
	{"Terms and DPA shown", func(f sandholdUseFacts) bool { return f.Terms }, sandholdUseStepRegister},
	{"no one-step sign-up", func(sandholdUseFacts) bool { return true }, sandholdUseStepBrowser},
}

// sandholdUseStepFor is the first row of sandholdUseSteps that holds.
func sandholdUseStepFor(f sandholdUseFacts) sandholdUseStep {
	for _, r := range sandholdUseSteps {
		if r.when(f) {
			return r.step
		}
	}
	return sandholdUseStepNone
}

// sandholdUseOrgError is a failed connect through the org: nothing was
// changed.
type sandholdUseOrgError struct{ err error }

func (e *sandholdUseOrgError) Error() string { return e.err.Error() }
func (e *sandholdUseOrgError) Unwrap() error { return e.err }

// sandholdUseResult is what a click did.
type sandholdUseResult struct {
	View    sandholdUseView
	Changed []sandholdUseChange
	// Kept is the connection the one-step sign-up made (nil when none).
	Kept *sandholdKept
	// Created: the node made a new account for this machine.
	Created bool
	// Browser: the node has no one-step sign-up, so its browser sign-in is
	// the next step, at Node.
	Browser   bool
	Node      string
	Defaulted bool
	Notes     []string
	// Org: the click connected through the org (no account, no key kept).
	Org bool
}

// errSandholdUseNodeChanged: the node the account would be made on is not
// the one the person was shown.
var errSandholdUseNodeChanged = errors.New("the SandHold node changed since the list was shown; look at it again")

// sandholdUseOneClick runs Use SandHold's click: the account (when acct is
// given and this machine is not connected), then the settings. The settings'
// fingerprint and the node are checked before anything is sent, so a stale
// list changes nothing and makes no account.
func sandholdUseOneClick(ctx context.Context, configPath, observerDir string, deps sandholdDeps, fingerprint string, acct *sandholdUseAccountReq, io sandholdUseIO) (sandholdUseResult, error) {
	var res sandholdUseResult
	st, err := sandholdUseLoad(ctx, configPath, io)
	if err != nil {
		return res, err
	}
	changes := sandholdUseChanges(st)
	if len(changes) > 0 {
		if fingerprint != sandholdUseFingerprint("use", changes) {
			return res, errSandholdUseStale
		}
		// What the apply would refuse is refused before anything is sent,
		// so a refused change makes no account.
		if err := sandholdUseRefusal(ctx, st, io); err != nil {
			return res, err
		}
	}
	f := sandholdUseFacts{Connected: sandholdConnected(deps), Asked: acct != nil}
	var org sandholdOrgPath
	if f.Asked && !f.Connected {
		org, f.Org = deps.org.delivered()
		f.AskedOrg, f.Terms = acct.Org, acct.Terms != "" && acct.DPA != ""
	}
	switch sandholdUseStepFor(f) {
	case sandholdUseStepStale:
		return res, errSandholdUseNodeChanged
	case sandholdUseStepOrg:
		if acct.Node != org.Node {
			return res, errSandholdUseNodeChanged
		}
		k, err := sandholdUseConnectOrg(ctx, deps, org.Node)
		if err != nil {
			return res, err
		}
		res.Node, res.Org, res.Kept = org.Node, true, &k
	case sandholdUseStepRegister, sandholdUseStepBrowser:
		node, defaulted, nerr := sandholdConnectNode(deps, "")
		if nerr != nil {
			return res, nerr
		}
		if acct.Node != node {
			return res, errSandholdUseNodeChanged
		}
		res.Node, res.Defaulted = node, defaulted
		if sandholdUseStepFor(f) == sandholdUseStepBrowser {
			res.Browser = true
			break
		}
		k, reg, rerr := sandholdRegisterKeep(ctx, deps, node, &sandhold.Accept{Terms: acct.Terms, DPA: acct.DPA}, func(n string) { res.Notes = append(res.Notes, n) })
		switch {
		case errors.Is(rerr, sandhold.ErrNoDeviceRegister):
			res.Browser = true
		case rerr != nil:
			return res, rerr
		default:
			res.Kept, res.Created = &k, reg.Created
		}
	}
	if len(changes) == 0 {
		v, verr := sandholdUsePlanView(ctx, configPath, observerDir, io)
		res.View = v
		if res.Kept == nil && !res.Browser {
			return res, errors.Join(errSandholdUseNothing, verr)
		}
		return res, verr
	}
	v, changed, err := sandholdUseApply(ctx, configPath, observerDir, fingerprint, io)
	res.View, res.Changed = v, changed
	if err != nil && res.Kept != nil {
		return res, fmt.Errorf("this machine is connected to %s, but the settings could not be changed: %w", res.Node, err)
	}
	return res, err
}

// sandholdUseConnectOrg connects through the org (the card's "Connect
// through your org", no browser, nothing kept but the connection record) and
// returns the connection it kept.
func sandholdUseConnectOrg(ctx context.Context, deps sandholdDeps, node string) (sandholdKept, error) {
	var out strings.Builder
	if err := deps.org.connect(ctx, &out, deps, node); err != nil {
		return sandholdKept{}, &sandholdUseOrgError{err: err}
	}
	conn, err := sandholdLoadConnection(deps.observerDir)
	if err != nil || conn == nil {
		return sandholdKept{}, &sandholdUseOrgError{err: errors.Join(errors.New("the org connection was made but its record could not be read"), err)}
	}
	return sandholdKept{conn: *conn}, nil
}

// connectedLine is the sentence after a click that connected this machine.
func (r sandholdUseResult) connectedLine() string {
	if r.Kept == nil {
		return ""
	}
	if r.Org {
		msg := "Connected through your org to " + r.Kept.conn.URL
		if who, in := r.Kept.conn.Who(); who != "" {
			msg += " as " + who
			if in != "" {
				msg += " in " + in
			}
		}
		return msg + ". No SandHold account was made and no key is kept: each call carries a short-lived token from your org."
	}
	return sandholdConnectedLine(*r.Kept, r.Created)
}

// sandholdConnectedLine is the sentence after a one-step connect.
func sandholdConnectedLine(k sandholdKept, created bool) string {
	msg := "Connected to " + k.conn.URL
	if who, in := k.conn.Who(); who != "" {
		msg += " as " + who
		if in != "" {
			msg += " in " + in
		}
	}
	msg += "."
	if created {
		msg += " A new SandHold account was made for this machine; to keep it, press Keep this account in Open in SandHold (an email, a password and an authenticator app)."
	}
	return msg
}
