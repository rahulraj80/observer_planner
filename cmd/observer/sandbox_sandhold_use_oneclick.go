//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"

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
}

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
	st, err := sandholdUseLoad(configPath)
	if err != nil {
		return res, err
	}
	changes := sandholdUseChanges(st)
	if len(changes) > 0 {
		if fingerprint != sandholdUseFingerprint("use", changes) {
			return res, errSandholdUseStale
		}
		if st.cfg.Terminal.Sandbox.PinnedNoBackend != "" {
			return res, errors.New("your organization sets this machine's sandbox backends")
		}
	}
	if acct != nil && !sandholdConnected(deps) {
		node, defaulted, nerr := sandholdConnectNode(deps, "")
		if nerr != nil {
			return res, nerr
		}
		if acct.Node != node {
			return res, errSandholdUseNodeChanged
		}
		res.Node, res.Defaulted = node, defaulted
		if acct.Terms == "" || acct.DPA == "" {
			res.Browser = true
		} else {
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
	}
	if len(changes) == 0 {
		v, verr := sandholdUsePlanView(configPath, observerDir)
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
