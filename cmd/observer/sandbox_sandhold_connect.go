//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_connect.go is the one implementation of connecting this
// machine to a SandHold node by the node's browser sign-in (RFC 8628 device
// flow, SandHold note 42). Two callers share it: `observer sandbox connect`
// (runSandholdConnect, which prints) and the dashboard's Connect button
// (sandbox_sandhold_connect_routes.go, which runs it in the daemon and shows
// the code on the SandHold card). Both pick the node the same way
// (sandholdConnectNode), read the node's free offer the same way
// (sandholdNodeOffer), and keep what an approval gives the same way
// (sandholdSignInKeep): the key in the keystore, the connection record
// beside it, the old key revoked.

// sandholdKept is what one approved sign-in set up on this machine.
type sandholdKept struct {
	conn    sandhold.Connection
	where   string
	expires time.Time
	// whoErr is the node's refusal to say who the key belongs to.
	whoErr error
	// targetsFailed: the isolation the node offers could not be read.
	targetsFailed bool
}

// sandholdConnectNode picks the node a sign-in goes to (sandholdConnectTarget)
// and checks its address: defaulted is true when nothing named one.
func sandholdConnectNode(deps sandholdDeps, raw string) (string, bool, error) {
	saved, _ := sandholdLoadCredential(deps.observerDir)
	raw, defaulted := sandholdConnectTarget(deps, raw, saved)
	node, err := sandhold.NodeURL(raw)
	if err != nil {
		return "", false, err
	}
	return node, defaulted, nil
}

// sandholdSignInKeep runs the node's browser sign-in for node: shown gets the
// page and the code once the node gave them, and note gets each sentence
// worth telling the person on the way (an old key that could not be revoked).
// An approval's key is kept in the keystore and only then is the connection
// record written; a key this machine cannot keep is revoked at once.
func sandholdSignInKeep(ctx context.Context, deps sandholdDeps, node string, shown func(s sandhold.Start, sameNode bool), note func(string)) (sandholdKept, error) {
	if deps.now == nil {
		deps.now = time.Now
	}
	if note == nil {
		note = func(string) {}
	}
	si := &sandhold.SignIn{
		Client:   sandhold.NewClient(node, ""),
		ClientID: sandholdClientID(deps.hostname),
		Sleep:    deps.sleep, Now: deps.now,
		Shown: shown,
	}
	g, err := si.Run(ctx)
	if err != nil {
		return sandholdKept{}, err
	}
	return sandholdKeepGrant(ctx, deps, node, g, "", note)
}

// sandholdKeepGrant keeps what a node granted this machine, however the
// grant was had (the browser sign-in above, or the one-step device
// register, sandbox_sandhold_register.go): the key in the keystore, and
// only then the connection record (deviceKey names the device key the
// grant came by, "" for the browser sign-in); a key this machine cannot
// keep is revoked at once, and the key it replaces is revoked at its node.
func sandholdKeepGrant(ctx context.Context, deps sandholdDeps, node string, g sandhold.Grant, deviceKey string, note func(string)) (sandholdKept, error) {
	if deps.now == nil {
		deps.now = time.Now
	}
	if note == nil {
		note = func(string) {}
	}
	saved, savedErr := sandholdLoadCredential(deps.observerDir)
	c := sandhold.NewClient(node, g.Key)
	conn := sandhold.Connection{URL: node, KeyID: g.KeyID, Org: g.Org, User: g.User, ExpiresAt: g.ExpiresAt, ConnectedAt: deps.now().UTC(), DeviceKey: deviceKey}
	where, err := sandholdSaveCredential(deps.observerDir, sandhold.Credential{URL: node, Key: g.Key, KeyID: g.KeyID})
	if err != nil {
		// Never leave a key working that this machine cannot keep.
		if rerr := c.RevokeKey(ctx, g.KeyID); rerr != nil {
			return sandholdKept{}, fmt.Errorf("%w; the new key could not be revoked either (%w): revoke it in the node's portal, %s/app (API access)", err, rerr, node)
		}
		return sandholdKept{}, fmt.Errorf("%w (the new key was revoked at the node)", err)
	}
	conn.KeyStore = where
	k := sandholdKept{where: where, expires: g.ExpiresAt}
	if who, err := c.Whoami(ctx); err == nil {
		conn.Org, conn.User = firstNonEmpty(who.Org, conn.Org), firstNonEmpty(who.User, conn.User)
		conn.KeyID = firstNonEmpty(conn.KeyID, who.KeyID)
		conn.Account, conn.Name, conn.Email, conn.OrgName = who.Account, who.Name, who.Email, who.OrgName
	} else {
		k.whoErr = err
	}
	targets, limits, terr := c.TargetsAndLimits(ctx)
	if terr == nil {
		// Only what the account may use: a starter account is not offered
		// the host-kernel tiers or an open network.
		conn.Offers, conn.Starter = sandhold.OffersWithin(targets, limits), limits
	} else {
		conn.TargetsError = sandhold.PlainLine(terr.Error())
		k.targetsFailed = true
	}
	if plan, err := c.Offer(ctx); err == nil && plan != nil {
		plan.CheckedAt = deps.now().UTC()
		conn.Plan = plan
	}
	if err := sandholdSaveConnection(deps.observerDir, conn); err != nil {
		return sandholdKept{}, fmt.Errorf("the key is kept, but the connection record could not be written: %w", err)
	}
	// A new sign-in revokes the key it replaces, sent only to the node that
	// issued it. Best effort: the old node may be gone.
	if savedErr == nil && saved != nil && saved.Key != g.Key && saved.KeyID != "" {
		old := sandhold.NewClient(saved.URL, saved.Key)
		if err := old.RevokeKey(ctx, saved.KeyID); err != nil {
			note(fmt.Sprintf("Note: the key this machine held for %s could not be revoked (%s); revoke it in that node's portal under API access.", saved.URL, sandhold.PlainLine(err.Error())))
		}
	}
	k.conn = conn
	return k, nil
}

// sandholdConnectOpts are `observer sandbox connect`'s choices beyond the
// node.
type sandholdConnectOpts struct {
	// noBrowser: print the approval page, never open it.
	noBrowser bool
	// browser: use the node's browser sign-in even where the one-step
	// sign-up would do.
	browser bool
	// yes accepts SandHold's Terms and DPA without asking; ask asks (nil
	// where no person can answer).
	yes bool
	ask func(prompt string) (bool, error)
}

// runSandholdConnect is `observer sandbox connect` with the browser options
// only (no --yes, nobody to ask).
func runSandholdConnect(ctx context.Context, w io.Writer, deps sandholdDeps, raw string, noBrowser bool) error {
	return runSandholdConnectWith(ctx, w, deps, raw, sandholdConnectOpts{noBrowser: noBrowser})
}

// runSandholdConnectWith is `observer sandbox connect`. With no node named
// and this machine not connected, it uses the node's one-step sign-up (no
// browser), after showing what that makes and accepts; --browser, a node
// named, or a node without the one-step sign-up take the browser sign-in.
func runSandholdConnectWith(ctx context.Context, w io.Writer, deps sandholdDeps, raw string, opts sandholdConnectOpts) error {
	out := sandhold.PlainWriter(w)
	if strings.TrimSpace(raw) == "" && !opts.browser {
		done, err := sandholdConnectOneStep(ctx, out, deps, opts)
		if done || err != nil {
			return err
		}
	}
	noBrowser := opts.noBrowser
	node, defaulted, err := sandholdConnectNode(deps, raw)
	if err != nil {
		return fmt.Errorf("sandbox connect: %w", err)
	}
	if defaulted {
		fmt.Fprintf(out, "No node given: connecting to SandHold at %s (another node: observer sandbox connect <node-url>).\n", node)
	}
	if lines := sandholdNodeOffer(ctx, node); len(lines) > 0 {
		for _, l := range lines {
			fmt.Fprintln(out, l)
		}
		fmt.Fprintln(out)
	}
	shown := func(s sandhold.Start, sameNode bool) {
		fmt.Fprintf(out, "To connect, approve this machine in your browser:\n\n  %s\n\nCode: %s   (the page must show this same code)\n\n", s.Page(), sandhold.PlainLine(s.UserCode))
		switch {
		case !sameNode:
			fmt.Fprintf(out, "Note: that page is not under %s, the address you gave. Open it only if it is your node.\n", node)
		case !noBrowser && deps.openBrowser != nil && sandholdBrowserSafe.MatchString(s.Page()):
			deps.openBrowser(s.Page())
			fmt.Fprintln(out, "Your browser should open that page; if it does not, open it yourself.")
		}
		fmt.Fprintf(out, "Waiting for your approval (the code works for %d minutes; Ctrl-C to stop)...\n", sandholdCodeMinutes(s))
	}
	k, err := sandholdSignInKeep(ctx, deps, node, shown, func(n string) { fmt.Fprintln(out, n) })
	switch {
	case errors.Is(err, sandhold.ErrNoBrowserSignIn):
		return fmt.Errorf("sandbox connect: %s has no browser sign-in (it is switched off there, or the node is older); to fix: ask the node's operator, or use the node's own `sandhold login --key-stdin`", node)
	case errors.Is(err, sandhold.ErrDenied):
		return fmt.Errorf("sandbox connect: not connected: %w", err)
	case errors.Is(err, sandhold.ErrExpired):
		// The node's own words for this repeat ours ("not approved in
		// time; start again"), so they are not printed: one sentence and
		// the fix.
		return fmt.Errorf("sandbox connect: not connected: %w; to fix: run observer sandbox connect %s again", sandhold.ErrExpired, node)
	case err != nil:
		return fmt.Errorf("sandbox connect: %w", err)
	}
	sandholdPrintConnected(out, node, k.where, k.conn, k.expires, k.whoErr, k.targetsFailed)
	return nil
}

// sandholdCodeMinutes is how long the sign-in code works, in whole minutes
// (ten when the node named no expiry).
func sandholdCodeMinutes(s sandhold.Start) int {
	if mins := s.ExpiresIn / 60; mins > 0 {
		return mins
	}
	return 10
}

// sandholdConnectTarget picks the node `observer sandbox connect` signs in
// to: the one named, else SANDHOLD_URL, else the saved connection's node,
// else the default node (defaulted is then true).
func sandholdConnectTarget(deps sandholdDeps, raw string, saved *sandhold.Credential) (string, bool) {
	if raw == "" && deps.lookupEnv != nil {
		raw, _ = deps.lookupEnv(sandhold.EnvURL)
	}
	fromSaved := false
	if raw == "" && saved != nil {
		raw, fromSaved = saved.URL, true
	}
	// A saved connection to SandHold's public node, under its address or
	// an old name, is the default node too (its own address is kept).
	defaulted := fromSaved && sandhold.IsDefaultNode(raw)
	if strings.TrimSpace(raw) == "" {
		// No node named: SandHold's public node (or the one
		// SANDHOLD_DEFAULT_URL names), where a person signs up in the
		// same browser step and starts on Starter with no card.
		raw, defaulted = sandhold.DefaultNode, true
		if deps.lookupEnv != nil {
			if v, ok := deps.lookupEnv(sandhold.EnvDefaultURL); ok && strings.TrimSpace(v) != "" {
				raw = v
			}
		}
	}
	return raw, defaulted
}

// sandholdPrintConnected prints what `observer sandbox connect` set up:
// who the key belongs to, where it is kept, the plan and the isolation
// the node offers.
func sandholdPrintConnected(out io.Writer, node, where string, conn sandhold.Connection, expires time.Time, whoErr error, targetsFailed bool) {
	fmt.Fprintf(out, "\nConnected to %s", node)
	if who, in := conn.Who(); who != "" {
		fmt.Fprintf(out, " as %s", who)
		if in != "" {
			fmt.Fprintf(out, " in %s", in)
		}
	}
	fmt.Fprintln(out, ".")
	fmt.Fprintf(out, "  The key is kept in %s and sent only to %s", where, node)
	if !expires.IsZero() {
		fmt.Fprintf(out, "; it works until %s", expires.UTC().Format("2 Jan 2006"))
	}
	fmt.Fprintln(out, ".")
	fmt.Fprintln(out, "  Disconnect any time with: observer sandbox disconnect (it revokes the key at the node).")
	if whoErr != nil {
		fmt.Fprintf(out, "  Note: the node did not say who the key belongs to (%s).\n", sandhold.PlainLine(whoErr.Error()))
	}
	if conn.Plan != nil {
		fmt.Fprintf(out, "  Plan: %s\n", conn.Plan.Summary)
		if l := conn.Plan.CardLine(); l != "" {
			fmt.Fprintf(out, "  %s\n", l)
		}
		if l := conn.Plan.LimitsLine(); l != "" {
			fmt.Fprintf(out, "  %s\n", l)
		}
		if l := conn.Plan.ExpectLine(); l != "" {
			fmt.Fprintf(out, "  What to expect: %s\n", l)
		}
	}
	fmt.Fprintln(out)
	switch {
	case targetsFailed:
		fmt.Fprintf(out, "The isolation this node offers could not be read: %s\n", conn.TargetsError)
	case len(conn.Offers) == 0:
		fmt.Fprintln(out, "This node offers you no isolation right now (no target is active for you); ask its operator.")
	default:
		fmt.Fprintln(out, "Isolation this node offers you:")
		for _, o := range conn.Offers {
			fmt.Fprintf(out, "  %s\n", o.Line())
		}
		if conn.Starter != nil && !conn.Starter.OpenNetwork {
			fmt.Fprintf(out, "  (Your account's Starter limits: %s or stronger, and an allow list of package sources and model APIs, never the whole internet.)\n", sandhold.TierTitle(conn.Starter.Isolation))
		}
	}
	fmt.Fprintln(out, "\nThe node appears in Observer's sandbox backends as \"sandhold\" (observer sandbox status --backend sandhold).")
	fmt.Fprintln(out, "Next: Use SandHold on Terminals > Sandboxes (or `observer sandbox use sandhold`) makes New Terminal start on it. Before its first run from a project, New Terminal shows what a run sends to the node and asks you to agree (`observer sandbox hosted consent sandhold --workspace <project folder>` does the same here).")
}

// sandholdNodeOffer is the node's free offer, in its words, as the
// lines shown before the browser step (best effort: a node without
// self-serve sign-up, or one that does not answer quickly, gives none).
func sandholdNodeOffer(ctx context.Context, node string) []string {
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	info, err := sandhold.NewClient(node, "").Signup(cctx)
	if err != nil || info == nil || !info.SelfServe {
		return nil
	}
	var lines []string
	if l := info.Offer.Line(); l != "" {
		lines = append(lines, "New to SandHold? "+l)
		if e := info.Offer.Expect; e != "" {
			lines = append(lines, "What to expect: "+sandhold.PlainLine(e))
		}
	}
	switch {
	case info.SignupClosed && info.InviteAccepted:
		lines = append(lines, "This node takes new accounts by invitation for now: with an invite code, create your account on the page that opens; with an account, just sign in.")
	case info.SignupClosed:
		lines = append(lines, "This node is not taking new accounts right now; with an account, just sign in.")
	default:
		lines = append(lines, "On the page that opens, create your account "+info.CreateAccountWords()+" (or sign in) and this machine is connected in the same step.")
	}
	return lines
}

// sandholdConnectOneStep is connect's one-step sign-up: done is false when
// it does not apply here (this machine is connected, or the node predates
// it, said so), and the browser sign-in follows.
func sandholdConnectOneStep(ctx context.Context, out io.Writer, deps sandholdDeps, opts sandholdConnectOpts) (bool, error) {
	acct := sandholdAccount(ctx, deps, true)
	switch {
	case !acct.Needed:
		return false, nil
	case acct.Browser:
		fmt.Fprintf(out, "%s has no one-step sign-up yet: using its browser sign-in.\n", acct.Node)
		return false, nil
	case !sandholdAccountCanRegister(acct):
		return true, fmt.Errorf("sandbox connect: %s", strings.Join(acct.Lines, " "))
	}
	if acct.Defaulted {
		fmt.Fprintf(out, "No node given: connecting to SandHold at %s (another node: observer sandbox connect <node-url>).\n", acct.Node)
	}
	for _, l := range acct.Lines {
		fmt.Fprintln(out, l)
	}
	if !opts.yes {
		if opts.ask == nil {
			return true, errors.New("sandbox connect: run it again with --yes to accept SandHold's Terms and DPA and connect (or answer in a terminal; --browser signs in on the node's page instead)")
		}
		ok, err := opts.ask("Accept and connect? [y/N] ")
		if err != nil || !ok {
			fmt.Fprintln(out, "Not connected: nothing was sent.")
			return true, err
		}
	}
	k, reg, err := sandholdRegisterKeep(ctx, deps, acct.Node, &sandhold.Accept{Terms: acct.Terms.Version, DPA: acct.DPA.Version}, func(n string) { fmt.Fprintln(out, n) })
	if err != nil {
		msg, fix, _, _ := sandholdRegisterRefusal(err)
		return true, fmt.Errorf("sandbox connect: not connected: %s; to fix: %s", strings.TrimSuffix(msg, "."), fix)
	}
	if reg.Created {
		fmt.Fprintln(out, "A new SandHold account was made for this machine; to keep it, press Keep this account in Open in SandHold (observer sandbox open) and set an email, a password and an authenticator app.")
	}
	sandholdPrintConnected(out, acct.Node, k.where, k.conn, k.expires, k.whoErr, k.targetsFailed)
	return true, nil
}
