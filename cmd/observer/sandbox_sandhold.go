//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/keystore"
	"github.com/marmutapp/superbased-observer/internal/sandboxbackend"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	"github.com/marmutapp/superbased-observer/internal/sandboxselect"
)

// sandbox_sandhold.go is the SandHold row (SandHold notes 41 D2 and D3, 42):
// `observer sandbox connect <node-url>` signs this machine in to a SandHold
// node by the node's browser sign-in, `observer sandbox disconnect` revokes
// the key and forgets it, and the row runs a sandboxed terminal on that node
// as one more hosted vendor of the shared core (terminal_sandbox_hosted*.go):
// the same consent, upload, capture relay, teardown and leftover list as the
// other hosted rows, over the node's public API
// (internal/sandboxremote/sandhold Box). The key lives in the keystore (the
// OS keychain, or its hardened owner-only file fallback); the non-secret
// connection record is an owner-only state file, so the row is described
// without opening the keychain or calling the node (invariant I6).
// SANDHOLD_URL and SANDHOLD_API_KEY win over the saved sign-in (CI).

const sandholdComponent = "terminals.sandbox.sandhold"

// sandholdConnectHow is how this machine connects to a node.
const sandholdConnectHow = "connect with `observer sandbox connect <node-url>`, or set " + sandhold.EnvURL + " and " + sandhold.EnvKey

// The row's own probe verdicts (copy keys); a missing connection is the
// shared credential_missing.
const (
	verdictSandholdNotConnected = "credential_missing" //nolint:gosec // G101: a verdict copy key, not a credential
	verdictSandholdKeyExpired   = "credential_expired" //nolint:gosec // G101: a verdict copy key, not a credential
)

func init() {
	// The row's provider table: its template and box_binary from
	// [terminal.sandbox.hosted.sandhold], its node from the connection
	// (or SANDHOLD_URL), never a region or an endpoint from a file.
	hostedVendorConfigTable = append(hostedVendorConfigTable, hostedVendorConfigRow{
		vendor: sandboxremote.VendorSandHold,
		read: func(c config.TerminalSandboxHostedConfig) config.TerminalSandboxHostedProviderConfig {
			pc := c.SandHold
			pc.Region, pc.EndpointSPKISHA256, pc.OrgPublished, pc.BoxBinaryInImage = "", "", false, false
			pc.Endpoint = sandholdNode(sandholdNodeDir())
			return pc
		},
	})
	registerHostedVendor(hostedVendorReg{
		vendor: sandboxremote.VendorSandHold, component: sandholdComponent,
		newClient: func(cred sandboxremote.Credential, endpoint string) (sandboxremote.Client, error) {
			return sandholdNewBox(cred, endpoint)
		},
		localProbe:       sandholdLocalProbe,
		credential:       sandholdHostedCredential,
		credentialSource: sandholdHostedCredentialSource,
		connectHow:       sandholdConnectHow,
		built:            func(r *sandboxRuntime) { sandholdSetNodeDir(r.observerDir) },
		probeHint: func(d *hostedDriver) string {
			return sandholdProbeAt(d.r.observerDir, d.now()).Hint
		},
		// While the component is not selected the row still says whether
		// this machine is connected: it reads only its own state file.
		inactiveHint: func(r *sandboxRuntime, _ config.Config) string {
			return sandholdProbeAt(r.observerDir, time.Now()).Hint
		},
		tiers: func(r *sandboxRuntime) []sandboxselect.NodeTier {
			conn, err := sandholdLoadConnection(r.observerDir)
			if err != nil {
				return nil
			}
			return sandholdNodeTiers(conn)
		},
	})
	sandboxSubcommands = append(sandboxSubcommands, newSandboxConnectCmd, newSandboxDisconnectCmd)
}

// sandholdNewBox is the row's wire client for a resolved credential. The key
// goes only to the node it is bound to (the core checked the binding before
// this).
func sandholdNewBox(cred sandboxremote.Credential, endpoint string) (*sandhold.Box, error) {
	key := cred.Get(sandhold.EnvKey)
	if cred.Source == sandboxremote.SourceKeystore {
		// A kept key this machine renews by itself (the one-step sign-up's
		// device key): a 401 from the node gets a new key once and the
		// call goes again (sandbox_sandhold_register.go).
		dir := sandholdNodeDir()
		if conn, err := sandholdLoadConnection(dir); err == nil && conn.Renewable() {
			if u, uerr := sandhold.NodeURL(endpoint); uerr == nil && u == conn.URL && strings.TrimSpace(key) != "" {
				return sandhold.NewBoxAuth(u, sandhold.NewRenewingKey(key, func(ctx context.Context, old string) (string, error) {
					return sandholdRenewKey(ctx, dir, u, old)
				}), nil)
			}
		}
	}
	return sandhold.NewBox(endpoint, key)
}

// sandholdLookupEnv reads SANDHOLD_URL and SANDHOLD_API_KEY (a variable for
// tests).
var sandholdLookupEnv = os.LookupEnv

// sandholdDirMu guards sandholdDirSet, the observer dir the row's node is
// read from: the built driver's, else the default ~/.observer (the CLI verbs
// that list or remove leftover boxes run without a driver).
var (
	sandholdDirMu  sync.Mutex
	sandholdDirSet string
)

func sandholdSetNodeDir(dir string) {
	sandholdDirMu.Lock()
	sandholdDirSet = dir
	sandholdDirMu.Unlock()
}

func sandholdNodeDir() string {
	sandholdDirMu.Lock()
	dir := sandholdDirSet
	sandholdDirMu.Unlock()
	if dir == "" {
		dir, _ = hostedObserverDir()
	}
	return dir
}

// sandholdEnv reads one of the row's variables, trimmed.
func sandholdEnv(name string) string {
	v, _ := sandholdLookupEnv(name)
	return strings.TrimSpace(v)
}

// sandholdNode is the node a launch would use, from local facts only:
// SANDHOLD_URL, else the node of the saved connection; "" for none. An
// address NodeURL refuses is returned as it is, so the row says why.
func sandholdNode(observerDir string) string {
	if raw := sandholdEnv(sandhold.EnvURL); raw != "" {
		if u, err := sandhold.NodeURL(raw); err == nil {
			return u
		}
		return raw
	}
	if conn, err := sandholdLoadConnection(observerDir); err == nil && conn != nil {
		return conn.URL
	}
	return ""
}

// sandholdHostedCredentialSource says where the key would come from without
// reading it (sandhold.Resolve's rules over local facts): "env" for
// SANDHOLD_API_KEY with a node, "keystore" for a saved sign-in to the node
// in use, "" for none.
func sandholdHostedCredentialSource(observerDir string) string {
	conn, err := sandholdLoadConnection(observerDir)
	if err != nil {
		conn = nil
	}
	envURL := sandholdEnv(sandhold.EnvURL)
	if sandholdEnv(sandhold.EnvKey) != "" && (envURL != "" || conn != nil) {
		return sandboxremote.SourceEnv
	}
	if conn == nil {
		return ""
	}
	if envURL != "" {
		if u, err := sandhold.NodeURL(envURL); err != nil || !sandhold.SameNodeURL(u, conn.URL) {
			return "" // the saved key belongs to the saved node only
		}
	}
	return sandboxremote.SourceKeystore
}

// sandholdHostedCredential reads the key at use time (a launch, the leftover
// list's confirm): sandhold.Resolve over the saved sign-in and the
// environment, bound to the node it belongs to.
func sandholdHostedCredential(observerDir string) (sandboxremote.Credential, error) {
	if sandholdEnv(sandhold.EnvKey) == "" {
		// The one seam a launch resolves its key at: a kept key that has
		// expired, or expires within a day, is renewed here first when this
		// machine can renew it (the one-step sign-up's device key).
		if err := sandholdRenewIfDue(observerDir); err != nil {
			return sandboxremote.Credential{}, fmt.Errorf("%w: %w", sandboxremote.ErrCredentialMissing, err)
		}
	}
	saved, err := sandholdLoadCredential(observerDir)
	if err != nil && sandholdEnv(sandhold.EnvKey) == "" {
		return sandboxremote.Credential{}, fmt.Errorf("%w: %w", sandboxremote.ErrCredentialMissing, err)
	}
	s, err := sandhold.Resolve(saved, sandholdLookupEnv)
	if err != nil {
		return sandboxremote.Credential{}, fmt.Errorf("%w: %w", sandboxremote.ErrCredentialMissing, err)
	}
	if s.Key == "" || s.URL == "" {
		return sandboxremote.Credential{}, fmt.Errorf("%w: this machine is not connected to a SandHold node; %s", sandboxremote.ErrCredentialMissing, sandholdConnectHow)
	}
	src := sandboxremote.SourceKeystore
	if s.FromEnv {
		src = sandboxremote.SourceEnv
	}
	return sandboxremote.Credential{Provider: sandboxremote.VendorSandHold, Fields: map[string]string{sandhold.EnvKey: s.Key}, Endpoint: s.URL, Source: src}, nil
}

// sandholdLocalProbe is the row's own probe rows, before the shared ladder:
// a connection record that cannot be read, and a saved key past its expiry
// (a CI key in the environment wins over both). Local facts only.
func sandholdLocalProbe(d *hostedDriver) (string, string) {
	if sandholdHostedCredentialSource(d.r.observerDir) == sandboxremote.SourceEnv {
		return "", ""
	}
	p := sandholdProbeAt(d.r.observerDir, d.now())
	if p.Verdict == verdictSandholdKeyExpired || (p.Verdict == verdictSandholdNotConnected && p.Reason != sandhold.NotConnected) {
		return p.Verdict, p.Reason
	}
	return "", ""
}

// sandholdProbeAt is the row's connection state over observerDir.
func sandholdProbeAt(observerDir string, now time.Time) sandboxselect.Probe {
	conn, err := sandholdLoadConnection(observerDir)
	return sandholdProbeFor(conn, err, sandholdEnvKeySet(), now)
}

// sandholdNodeTiers are the isolations the connected node offers this
// machine, as read at connect (Connection.Offers), weakest first; nil when
// not connected or none was read.
func sandholdNodeTiers(conn *sandhold.Connection) []sandboxselect.NodeTier {
	if conn == nil {
		return nil
	}
	var out []sandboxselect.NodeTier
	for _, o := range conn.Offers {
		out = append(out, sandboxselect.NodeTier{
			Tier: strings.ToLower(o.Tier), Title: sandhold.TierTitle(o.Tier), Class: string(o.Class),
			Networks: append([]string(nil), o.Networks...), Targets: append([]string(nil), o.Targets...), Default: o.Default,
		})
	}
	return out
}

// sandholdEnvKeySet reports a CI key in the environment (it wins over a
// saved sign-in, note 41 D3).
func sandholdEnvKeySet() bool { return sandholdEnv(sandhold.EnvKey) != "" }

// sandholdProbeFor says the connection's state from local facts, top-down:
// its Verdict is "" when the connection is usable (the shared ladder then
// decides), and its Hint is the row's note.
func sandholdProbeFor(conn *sandhold.Connection, readErr error, envKey bool, now time.Time) sandboxselect.Probe {
	p := sandboxselect.Probe{Compiled: true, Version: "1", Sources: []string{"live"}}
	switch {
	case readErr != nil:
		p.Verdict = verdictSandholdNotConnected
		p.Reason = "the SandHold connection record could not be read (" + readErr.Error() + "); connect again: observer sandbox connect <node-url>"
		p.Hint = p.Reason
	case conn == nil && envKey:
		p.Hint = "a key is set in " + sandhold.EnvKey + " for the node in " + sandhold.EnvURL + " (it wins over a saved sign-in; not checked here, the probe never calls the node)"
	case conn == nil:
		p.Verdict, p.Reason = verdictSandholdNotConnected, sandhold.NotConnected
		p.Hint = sandhold.NotConnected
	case conn.Expired(now) && conn.Renewable():
		// The one-step sign-up's key renews itself at the next launch.
		p.Hint = conn.Summary(now)
	case conn.Expired(now):
		p.Verdict = verdictSandholdKeyExpired
		p.Reason = "the key for " + conn.URL + " expired on " + conn.ExpiresAt.UTC().Format("2 Jan 2006") + "; connect again: observer sandbox connect " + conn.URL
		p.Hint = conn.Summary(now)
	default:
		p.Hint = conn.Summary(now)
		if envKey {
			p.Hint += "; " + sandhold.EnvKey + " is set and wins over this sign-in"
		}
	}
	return p
}

// ---- where the connection is kept -------------------------------------------

// sandholdKeystoreOpen opens the key's store (a variable so tests use a
// file store in a temporary directory, never the OS keychain).
var sandholdKeystoreOpen = func(observerDir string) keystore.Store {
	return hostedKeystoreOpen(sandhold.KeystoreService, hostedCredDir(observerDir))
}

// sandholdDir is the row's state directory.
func sandholdDir(observerDir string) string {
	return hostedProviderDir(observerDir, sandboxbackend.BackendSandHold)
}

// sandholdConnectionPath is the non-secret connection record.
func sandholdConnectionPath(observerDir string) string {
	return filepath.Join(sandholdDir(observerDir), "connection.json")
}

// sandholdLoadConnection reads the connection record: nil and no error when
// this machine is not connected.
func sandholdLoadConnection(observerDir string) (*sandhold.Connection, error) {
	b, err := hostedReadOwned(sandholdConnectionPath(observerDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c sandhold.Connection
	if err := json.Unmarshal(b, &c); err != nil || c.Version != 1 || c.URL == "" {
		return nil, errors.New("the record does not parse")
	}
	return &c, nil
}

// sandholdSaveConnection writes the connection record (owner only, a fresh
// temporary file renamed over the old one).
func sandholdSaveConnection(observerDir string, c sandhold.Connection) error {
	c.Version = 1
	return hostedWithState(observerDir, true, func() error {
		return hostedWriteOwned(sandholdConnectionPath(observerDir), c)
	})
}

// sandholdLoadCredential reads the saved key: nil and no error when none is
// saved.
func sandholdLoadCredential(observerDir string) (*sandhold.Credential, error) {
	raw, err := sandholdKeystoreOpen(observerDir).Get(sandhold.KeystoreRecord)
	if errors.Is(err, keystore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("the SandHold key could not be read from the keystore: %w", err)
	}
	c, err := sandhold.DecodeCredential([]byte(raw))
	if err != nil {
		return nil, err
	}
	return &c, nil
}

// sandholdSaveCredential stores the key in the keystore and says where, in
// plain words.
func sandholdSaveCredential(observerDir string, c sandhold.Credential) (string, error) {
	b, err := sandhold.EncodeCredential(c)
	if err != nil {
		return "", err
	}
	ks := sandholdKeystoreOpen(observerDir)
	if err := ks.Set(sandhold.KeystoreRecord, string(b)); err != nil {
		return "", fmt.Errorf("the SandHold key could not be stored: %w", err)
	}
	if ks.Backend() == "keychain" {
		return "this machine's keychain (service " + sandhold.KeystoreService + ")", nil
	}
	return "an owner-only file under " + hostedCredDir(observerDir) + " (this machine has no usable keychain)", nil
}

// sandholdForget removes the key and the connection record. A key already
// gone still removes the record, so the row never reads as connected with
// nothing behind it.
func sandholdForget(observerDir string) error {
	// The device key of the one-step sign-up goes with the connection: a
	// later connect from this machine registers a new one.
	var nodes []string
	if conn, err := sandholdLoadConnection(observerDir); err == nil && conn != nil {
		nodes = append(nodes, conn.URL)
	}
	if c, err := sandholdLoadCredential(observerDir); err == nil && c != nil {
		nodes = append(nodes, c.URL)
	}
	for _, n := range nodes {
		if err := sandholdForgetDevice(observerDir, n); err != nil {
			return err
		}
	}
	if err := sandholdKeystoreOpen(observerDir).Delete(sandhold.KeystoreRecord); err != nil && !errors.Is(err, keystore.ErrNotFound) {
		return fmt.Errorf("the SandHold key could not be removed from the keystore: %w", err)
	}
	return hostedWithState(observerDir, false, func() error {
		err := os.Remove(sandholdConnectionPath(observerDir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

// ---- observer sandbox connect / disconnect ----------------------------------

// sandholdDeps are the seams of the two commands (tests set them).
type sandholdDeps struct {
	observerDir string
	openBrowser func(string)
	sleep       func(ctx context.Context, d time.Duration) error
	now         func() time.Time
	hostname    func() (string, error)
	lookupEnv   func(string) (string, bool)
	// random is the device key's and the nonces' source (nil:
	// crypto/rand).
	random io.Reader
}

func sandholdDefaultDeps(cfgPath string) (sandholdDeps, error) {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		return sandholdDeps{}, fmt.Errorf("load config: %w", err)
	}
	return sandholdDeps{
		observerDir: sandboxObserverDirFor(cfg),
		openBrowser: openBrowser, now: time.Now, hostname: os.Hostname, lookupEnv: os.LookupEnv,
	}, nil
}

func newSandboxConnectCmd() *cobra.Command {
	var (
		cfgPath   string
		noBrowser bool
		browser   bool
		yes       bool
	)
	cmd := &cobra.Command{
		Use:   "connect [<node-url>]",
		Short: "Connect this machine to a SandHold node: in one step on the default node, or by the node's sign-in page for another (Observer keeps the key)",
		Long: "Connect this machine to a SandHold node. The dashboard does the same from its Connect button (Terminals > Sandboxes).\n\n" +
			"Observer asks the node for a sign-in code, shows you the node's approval page\n" +
			"and the code (and opens the page when it is on the node you named), and waits while you approve this machine there.\n" +
			"The key the node then gives is kept in this machine's keychain and sent only to that node. Observer prints who you\n" +
			"are signed in as and which isolation the node offers. SANDHOLD_URL and SANDHOLD_API_KEY, when set, win over it (CI).\n\n" +
			"With no node named and this machine not connected, it connects to SandHold's public node, " + sandhold.DefaultNode + "\n" +
			"(SANDHOLD_DEFAULT_URL names another), in one step with no browser: it shows that it makes a SandHold account for this\n" +
			"machine there (the node's Starter offer) and that connecting accepts SandHold's Terms and DPA (their addresses), asks\n" +
			"(--yes accepts without asking), and keeps the key the node gives. The machine holds a device key for the node in its\n" +
			"keychain, so an expired key is renewed without you. A node without the one-step sign-up, or --browser, uses the\n" +
			"browser sign-in instead: a new person creates an account on the page that opens (an email, a password and a code\n" +
			"from an authenticator app). Observer then prints the account's plan (its credit and limits, and where to add a card).",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			deps, err := sandholdDefaultDeps(cfgPath)
			if err != nil {
				return fmt.Errorf("sandbox connect: %w", err)
			}
			raw := ""
			if len(args) == 1 {
				raw = args[0]
			}
			opts := sandholdConnectOpts{noBrowser: noBrowser, browser: browser, yes: yes}
			if isInteractiveTerminal(cmd) {
				opts.ask = func(prompt string) (bool, error) { return promptYesNo(cmd, prompt) }
			}
			return runSandholdConnectWith(cmd.Context(), cmd.OutOrStdout(), deps, raw, opts)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", "", "config file (default ~/.observer/config.toml)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the approval page's address without opening a browser")
	cmd.Flags().BoolVar(&browser, "browser", false, "sign in on the node's page (email, password and an authenticator code), even where the one-step sign-up would do")
	cmd.Flags().BoolVar(&yes, "yes", false, "with no node named: accept SandHold's Terms and DPA and connect without asking")
	return cmd
}

func newSandboxDisconnectCmd() *cobra.Command {
	var cfgPath string
	cmd := &cobra.Command{
		Use:   "disconnect",
		Short: "Disconnect this machine from its SandHold node: revoke the key it holds (an org member's connection keeps none) and forget the connection",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			deps, err := sandholdDefaultDeps(cfgPath)
			if err != nil {
				return fmt.Errorf("sandbox disconnect: %w", err)
			}
			return runSandholdDisconnect(cmd.Context(), cmd.OutOrStdout(), deps)
		},
	}
	cmd.Flags().StringVar(&cfgPath, "config", "", "config file (default ~/.observer/config.toml)")
	return cmd
}

// sandholdBrowserSafe is the shape of a page address the browser opener may
// be given (on Windows it passes through cmd's start): letters, digits and
// URL punctuation only, no quote, ampersand, percent, caret, pipe or
// bracket of a shell or cmd. The node's page (/app/#/device?code=XXXX-XXXX)
// fits; anything else is printed for the person to open.
var sandholdBrowserSafe = regexp.MustCompile(`^https?://[A-Za-z0-9.\-:\[\]]+(/[A-Za-z0-9/#?=._~+@:\-]*)?$`)

// sandholdClientID is what the machine calls itself on the approval page.
func sandholdClientID(hostname func() (string, error)) string {
	id := "Observer"
	if hostname != nil {
		if h, err := hostname(); err == nil && strings.TrimSpace(h) != "" {
			id += " on " + sandhold.PlainLine(h)
		}
	}
	if len(id) > 60 {
		id = id[:60]
	}
	return id
}

// runSandholdDisconnect is `observer sandbox disconnect`.
func runSandholdDisconnect(ctx context.Context, w io.Writer, deps sandholdDeps) error {
	out := sandhold.PlainWriter(w)
	saved, err := sandholdLoadCredential(deps.observerDir)
	conn, _ := sandholdLoadConnection(deps.observerDir)
	if err != nil {
		// A key that cannot be read cannot be revoked from here: forget it
		// and say where to revoke it.
		if ferr := sandholdForget(deps.observerDir); ferr != nil {
			return fmt.Errorf("sandbox disconnect: %w", ferr)
		}
		node := "the node"
		if conn != nil {
			node = conn.URL
		}
		fmt.Fprintf(out, "The saved key could not be read (%s), so it was not revoked; it is removed from this machine.\n  To fix: revoke it in %s's portal under API access.\n", sandhold.PlainLine(err.Error()), node)
		return nil
	}
	if saved == nil {
		if conn != nil {
			if err := sandholdForget(deps.observerDir); err != nil {
				return fmt.Errorf("sandbox disconnect: %w", err)
			}
			fmt.Fprintf(out, "No key was kept for %s; its connection record is removed.\n", conn.URL)
			return nil
		}
		fmt.Fprintln(out, "This machine is not connected to a SandHold node.")
		return nil
	}
	revoked := "The key could not be revoked at the node"
	ok := false
	if saved.KeyID == "" {
		revoked += " (no key id was saved with it)"
	} else if err := sandhold.NewClient(saved.URL, saved.Key).RevokeKey(ctx, saved.KeyID); err != nil {
		revoked += " (" + sandhold.PlainLine(err.Error()) + ")"
	} else {
		revoked, ok = "The key is revoked at the node", true
	}
	if err := sandholdForget(deps.observerDir); err != nil {
		return fmt.Errorf("sandbox disconnect: %s, but it could not be removed from this machine: %w", revoked, err)
	}
	fmt.Fprintf(out, "Disconnected from %s. %s and removed from this machine.\n", saved.URL, revoked)
	if !ok {
		fmt.Fprintf(out, "  To fix: revoke it in the node's portal: %s/app (API access)\n", saved.URL)
	}
	return nil
}
