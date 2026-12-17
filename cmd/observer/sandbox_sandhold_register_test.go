//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandholdC1Node is a SandHold node with the one-step device register
// (contract C1, 2026-12-14), checked as the node checks it (timestamp,
// nonce, the seven signed lines, current legal versions for a new key),
// plus the calls a connect makes after (whoami, targets, offer, revoke).
type sandholdC1Node struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex
	// accounts maps a device key id to its account's user; keys holds the
	// API keys that work, revoked the ids revoked.
	accounts map[string]string
	keys     map[string]bool
	revoked  []string
	nonces   map[string]bool
	terms    string
	dpa      string
	open     bool
	// refuse is the error code the next POSTs answer with ("" none);
	// spurious answers terms_changed once even for the current versions.
	refuse   string
	spurious bool
	posts    int
	issued   []string
}

func newSandholdC1Node(t *testing.T) *sandholdC1Node {
	t.Helper()
	f := &sandholdC1Node{t: t, accounts: map[string]string{}, keys: map[string]bool{}, nonces: map[string]bool{}, terms: "t-2026-12", dpa: "d-2026-11", open: true}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/device/register", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		sandholdWriteJSON(w, 200, map[string]any{
			"open": f.open, "reason": map[bool]string{false: "sign-up is paused for maintenance"}[f.open],
			"terms":   map[string]string{"version": f.terms, "url": f.srv.URL + "/legal/terms"},
			"dpa":     map[string]string{"version": f.dpa, "url": f.srv.URL + "/legal/dpa"},
			"privacy": map[string]string{"version": "p1", "url": f.srv.URL + "/legal/privacy"},
			"offer":   map[string]any{"starter": sandholdTestStarter, "verified": sandholdTestVerified, "cardCheckUsd": 1},
		})
	})
	mux.HandleFunc("POST /v1/device/register", f.register)
	mux.HandleFunc("GET /v1/whoami", func(w http.ResponseWriter, r *http.Request) {
		if !f.valid(r) {
			sandholdWriteJSON(w, 401, map[string]string{"error": "the key expired", "fix": "connect again"})
			return
		}
		sandholdWriteJSON(w, 200, map[string]any{"account": "self", "name": "Device account", "user": "dev1", "org": "self_1"})
	})
	mux.HandleFunc("GET /v1/targets", func(w http.ResponseWriter, r *http.Request) {
		if !f.valid(r) {
			sandholdWriteJSON(w, 401, map[string]string{"error": "the key expired"})
			return
		}
		sandholdWriteJSON(w, 200, map[string]any{"targets": []map[string]any{
			{"id": "gvisor", "tier": "sealed", "tierMeans": "its own user-space kernel", "tierRank": 3, "state": "active", "default": true, "capabilities": map[string]any{"isolation": "user-kernel", "egressAllowlist": true}},
		}, "starter": map[string]any{"isolation": "sealed", "openNetwork": false}})
	})
	mux.HandleFunc("GET /v1/offer", func(w http.ResponseWriter, _ *http.Request) {
		sandholdWriteJSON(w, 404, map[string]string{"error": "no offer", "code": "no_offer"})
	})
	mux.HandleFunc("DELETE /v1/keys/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.revoked = append(f.revoked, r.PathValue("id"))
		delete(f.keys, r.Header.Get("X-API-Key"))
		f.mu.Unlock()
		w.WriteHeader(204)
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *sandholdC1Node) valid(r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.keys[r.Header.Get("X-API-Key")]
}

// expireAll makes every key the node issued stop working (an expiry).
func (f *sandholdC1Node) expireAll() {
	f.mu.Lock()
	f.keys = map[string]bool{}
	f.mu.Unlock()
}

func (f *sandholdC1Node) fail(w http.ResponseWriter, status int, code string) {
	if code == sandhold.RegisterSignupLimit {
		w.Header().Set("Retry-After", "3600")
	}
	sandholdWriteJSON(w, status, map[string]string{"error": code, "error_description": "the node says " + code})
}

func (f *sandholdC1Node) register(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posts++
	if r.Header.Get("X-API-Key") != "" {
		f.t.Errorf("the register carried a key")
	}
	var b struct {
		ClientID  string `json:"client_id"`
		PublicKey string `json:"public_key"`
		Timestamp string `json:"timestamp"`
		Nonce     string `json:"nonce"`
		Accept    struct{ Terms, DPA string }
		Signature string `json:"signature"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		f.fail(w, 400, sandhold.RegisterInvalidRequest)
		return
	}
	switch f.refuse {
	case "":
	case sandhold.RegisterSignupLimit:
		f.fail(w, 429, f.refuse)
		return
	case sandhold.RegisterSignupClosed, sandhold.RegisterAccessDenied:
		f.fail(w, 403, f.refuse)
		return
	default:
		f.fail(w, 400, f.refuse)
		return
	}
	pub, _ := base64.RawURLEncoding.DecodeString(b.PublicKey)
	sig, _ := base64.RawURLEncoding.DecodeString(b.Signature)
	ts, err := time.Parse(time.RFC3339, b.Timestamp)
	if err != nil || time.Since(ts).Abs() > 5*time.Minute {
		f.fail(w, 400, sandhold.RegisterStale)
		return
	}
	if f.nonces[b.Nonce] {
		f.fail(w, 400, sandhold.RegisterReplayed)
		return
	}
	f.nonces[b.Nonce] = true
	msg := strings.Join([]string{"sandhold-device-register-v1", f.srv.URL, b.Timestamp, b.Nonce, b.PublicKey, b.Accept.Terms, b.Accept.DPA}, "\n")
	if len(pub) != ed25519.PublicKeySize || !ed25519.Verify(pub, []byte(msg), sig) {
		f.fail(w, 401, sandhold.RegisterInvalidSignature)
		return
	}
	h := sha256.Sum256(pub)
	id := hex.EncodeToString(h[:])
	user, known := f.accounts[id]
	if !known {
		if f.spurious || b.Accept.Terms != f.terms || b.Accept.DPA != f.dpa {
			f.spurious = false
			f.fail(w, 400, sandhold.RegisterTermsChanged)
			return
		}
		if !f.open {
			f.fail(w, 403, sandhold.RegisterSignupClosed)
			return
		}
		user = fmt.Sprintf("dev%d", len(f.accounts)+1)
		f.accounts[id] = user
	}
	key := fmt.Sprintf("sandhold_c1_%s_%d", id[:10], f.posts)
	f.keys[key] = true
	f.issued = append(f.issued, key)
	status := 200
	if !known {
		status = 201
	}
	sandholdWriteJSON(w, status, map[string]any{
		"api_key": key, "key_id": fmt.Sprintf("key_%d", f.posts), "org": "self_" + user, "user": user,
		"expires_at": time.Now().Add(30 * 24 * time.Hour).UTC(), "created": !known,
	})
}

// noKeys fails when an answer carries any key the node issued.
func (f *sandholdC1Node) noKeys(t *testing.T, where, s string) {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range f.issued {
		if strings.Contains(s, k) {
			t.Fatalf("%s carried an API key: %s", where, s)
		}
	}
}

// sandholdC1Dash points the dashboard's sign-in seams at node as the
// default node (after sandholdConnectEnv).
func sandholdC1Dash(t *testing.T, node string) {
	t.Helper()
	inner := sandholdDashDeps
	sandholdDashDeps = func(cfg string) (sandholdDeps, error) {
		d, err := inner(cfg)
		d.now = time.Now
		d.lookupEnv = func(k string) (string, bool) {
			if k == sandhold.EnvDefaultURL {
				return node, true
			}
			return "", false
		}
		return d, err
	}
	t.Cleanup(func() { sandholdDashDeps = inner })
	sandholdInfoCache.Lock()
	sandholdInfoCache.m = map[string]sandholdInfoEntry{}
	sandholdInfoCache.Unlock()
}

func sandholdAccountGet(t *testing.T) sandholdAccountView {
	t.Helper()
	var h http.HandlerFunc
	for _, rt := range sandholdDashboardRoutes("", nil) {
		if rt.Pattern == "GET /api/terminal/sandbox/sandhold/account" {
			h = rt.Handler
		}
	}
	if h == nil {
		t.Fatal("no account route")
	}
	req := httptest.NewRequest(http.MethodGet, "/api/terminal/sandbox/sandhold/account?fresh=1", nil)
	req.Header.Set(hostedConfirmHeader, sandholdConnectToken)
	req.AddCookie(&http.Cookie{Name: hostedConfirmCookie, Value: sandholdConnectToken})
	w := httptest.NewRecorder()
	h(w, req)
	code, raw := w.Code, w.Body.String()
	if code != http.StatusOK {
		t.Fatalf("account: %d %s", code, raw)
	}
	var v sandholdAccountView
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func sandholdUseOneClickPost(t *testing.T, caller sandholdCaller, fp string, a sandholdAccountView) (int, map[string]any, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]any{"fingerprint": fp, "account": sandholdUseAccountReq{Node: a.Node, Terms: a.Terms.Version, DPA: a.DPA.Version}})
	return sandholdConnectCall(t, caller, http.MethodPost, "/api/terminal/sandbox/sandhold/use", string(b), true)
}

// TestSandholdUseOneClick is the one click end to end on a fresh install:
// the account shown first, the refusals that send nothing, then one press
// that makes a SandHold account, keeps its key and the device key, and
// makes the four settings; Stop using SandHold keeps the connection.
func TestSandholdUseOneClick(t *testing.T) {
	cfgPath, obs, _ := sandholdUseEnv(t)
	f := newSandholdC1Node(t)
	sandholdC1Dash(t, f.srv.URL)

	a := sandholdAccountGet(t)
	if !a.Needed || !a.OneStep || !a.Defaulted || a.Node != f.srv.URL || a.Terms.Version != "t-2026-12" || a.Terms.URL != f.srv.URL+"/legal/terms" || a.DPA.URL != f.srv.URL+"/legal/dpa" {
		t.Fatalf("account view: %+v", a)
	}
	lines := strings.Join(a.Lines, "\n")
	for _, want := range []string{"Creates a SandHold account for this machine on " + f.srv.URL, "paid from your SuperBased usage credits: $10 of credit with no card", "Pressing it accepts SandHold's Terms (" + f.srv.URL + "/legal/terms) and DPA (" + f.srv.URL + "/legal/dpa)."} {
		if !strings.Contains(lines, want) {
			t.Errorf("account lines lack %q:\n%s", want, lines)
		}
	}
	v := sandholdUsePlace(t)

	// An agent's process: refused before anything is sent.
	if code, m, raw := sandholdUseOneClickPost(t, sandholdAgentCaller, v.Fingerprint, a); code != http.StatusForbidden || m["code"] != "agent_initiated" {
		t.Fatalf("agent: %d %s", code, raw)
	}
	// A stale list, and another node than the one shown: nothing sent.
	if code, m, raw := sandholdUseOneClickPost(t, nil, "0123456789abcdef01234567", a); code != http.StatusConflict || m["code"] != "stale" {
		t.Fatalf("stale: %d %s", code, raw)
	}
	other := a
	other.Node = "https://other.example"
	if code, m, raw := sandholdUseOneClickPost(t, nil, v.Fingerprint, other); code != http.StatusConflict || m["code"] != "stale" {
		t.Fatalf("other node: %d %s", code, raw)
	}
	if f.posts != 0 {
		t.Fatalf("a refused click sent %d registers", f.posts)
	}

	code, m, raw := sandholdUseOneClickPost(t, nil, v.Fingerprint, a)
	f.noKeys(t, "use", raw)
	if code != http.StatusOK || m["connected"] != true {
		t.Fatalf("use: %d %s", code, raw)
	}
	if msg, _ := m["message"].(string); !strings.Contains(msg, "Connected to "+f.srv.URL) || !strings.Contains(msg, "A new SandHold account was made for this machine") {
		t.Fatalf("message: %q", msg)
	}
	sb, selected := sandholdUseSettings(t, cfgPath)
	if !selected || !sb.Enabled || !sb.DefaultOn || sb.Backends[0] != "sandhold" {
		t.Fatalf("settings: %v %+v", selected, sb)
	}
	conn, err := sandholdLoadConnection(obs)
	if err != nil || conn == nil || conn.URL != f.srv.URL || conn.DeviceKey == "" || !conn.Renewable() || conn.User != "dev1" {
		t.Fatalf("connection: %+v %v", conn, err)
	}
	dev, err := sandholdLoadDevice(obs, f.srv.URL)
	if err != nil || dev == nil || dev.Key.ID() != conn.DeviceKey || dev.Accepted.Terms != "t-2026-12" {
		t.Fatalf("device key: %v %v", dev, err)
	}
	if cred, err := sandholdLoadCredential(obs); err != nil || cred == nil || !strings.HasPrefix(cred.Key, "sandhold_c1_") {
		t.Fatalf("key: %v %v", cred, err)
	}
	// Neither the connection record nor the use record holds a secret.
	for _, p := range []string{sandholdConnectionPath(obs), sandholdUseRecordPath(obs)} {
		b, _ := os.ReadFile(p)
		f.noKeys(t, p, string(b))
	}
	if a := sandholdAccountGet(t); a.Needed || len(a.Lines) != 0 {
		t.Fatalf("connected, the account view still asks: %+v", a)
	}

	// Stop using SandHold: the settings go back, the connection stays.
	u := sandholdUsePlace(t)
	if code, _, raw := sandholdUsePost(t, nil, "/api/terminal/sandbox/sandhold/use/undo", u.UndoFingerprint); code != http.StatusOK {
		t.Fatalf("undo: %d %s", code, raw)
	}
	if conn, _ := sandholdLoadConnection(obs); conn == nil {
		t.Fatal("Stop using SandHold dropped the connection")
	}
	if f.posts != 1 {
		t.Fatalf("registers sent: %d, want 1", f.posts)
	}
}

// TestSandholdUseOneClickRefusals: each refusal of the sign-up changes
// nothing (no settings, no connection, no device key) and answers the
// node's sentence with a fix; a spurious terms_changed is read again once.
func TestSandholdUseOneClickRefusals(t *testing.T) {
	cases := []struct {
		name   string
		setup  func(f *sandholdC1Node)
		status int
		code   string
	}{
		{"signup_limit", func(f *sandholdC1Node) { f.refuse = sandhold.RegisterSignupLimit }, http.StatusTooManyRequests, sandhold.RegisterSignupLimit},
		{"signup_closed", func(f *sandholdC1Node) { f.refuse = sandhold.RegisterSignupClosed }, http.StatusUnprocessableEntity, sandhold.RegisterSignupClosed},
		{"access_denied", func(f *sandholdC1Node) { f.refuse = sandhold.RegisterAccessDenied }, http.StatusUnprocessableEntity, sandhold.RegisterAccessDenied},
		{"terms_changed", func(f *sandholdC1Node) { f.terms = "t-2027-01" }, http.StatusConflict, sandhold.RegisterTermsChanged},
		{"spurious terms_changed", func(f *sandholdC1Node) { f.spurious = true }, http.StatusOK, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath, obs, _ := sandholdUseEnv(t)
			f := newSandholdC1Node(t)
			sandholdC1Dash(t, f.srv.URL)
			a := sandholdAccountGet(t)
			tc.setup(f)
			v := sandholdUsePlace(t)
			code, m, raw := sandholdUseOneClickPost(t, nil, v.Fingerprint, a)
			if code != tc.status {
				t.Fatalf("status %d, want %d: %s", code, tc.status, raw)
			}
			if tc.code == "" {
				if conn, _ := sandholdLoadConnection(obs); conn == nil {
					t.Fatal("not connected after a spurious terms_changed")
				}
				return
			}
			if m["code"] != tc.code || m["error"] == "" || m["fix"] == "" {
				t.Fatalf("refusal: %s", raw)
			}
			if tc.code == sandhold.RegisterSignupLimit && !strings.Contains(fmt.Sprint(m["fix"]), "60 minutes") {
				t.Fatalf("signup_limit fix: %v", m["fix"])
			}
			if tc.code == sandhold.RegisterTermsChanged {
				acct, _ := m["account"].(map[string]any)
				terms, _ := acct["terms"].(map[string]any)
				if terms["version"] != "t-2027-01" {
					t.Fatalf("terms_changed did not show the new terms: %s", raw)
				}
			}
			if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
				t.Fatalf("a refused sign-up changed the settings: %v", err)
			}
			if conn, _ := sandholdLoadConnection(obs); conn != nil {
				t.Fatalf("a refused sign-up kept a connection: %+v", conn)
			}
			if dev, _ := sandholdLoadDevice(obs, f.srv.URL); dev != nil {
				t.Fatal("a refused sign-up kept the device key")
			}
		})
	}
}

// TestSandholdUseOneClickOlderNode: a node without the one-step sign-up
// (404) gets the settings and its browser sign-in next, said so.
func TestSandholdUseOneClickOlderNode(t *testing.T) {
	cfgPath, _, _ := sandholdUseEnv(t)
	f := newSandholdFakeNode(t, "key_1", "")
	sandholdC1Dash(t, f.srv.URL)
	a := sandholdAccountGet(t)
	if !a.Needed || a.OneStep || !a.Browser || !strings.Contains(strings.Join(a.Lines, " "), "no one-step sign-up yet") {
		t.Fatalf("account view: %+v", a)
	}
	v := sandholdUsePlace(t)
	code, m, raw := sandholdUseOneClickPost(t, nil, v.Fingerprint, a)
	if code != http.StatusOK || m["connected"] != false {
		t.Fatalf("use: %d %s", code, raw)
	}
	flow, _ := m["connect"].(map[string]any)
	if flow == nil || (flow["state"] != sandholdFlowWaiting && flow["state"] != sandholdFlowStarting) {
		t.Fatalf("no browser sign-in started: %s", raw)
	}
	if sb, selected := sandholdUseSettings(t, cfgPath); !selected || !sb.Enabled {
		t.Fatalf("settings not made: %+v", sb)
	}
}

// TestSandholdConnectOneStep: the card's Connect with no node named is the
// one-step sign-up; a known device key gets the same account again.
func TestSandholdConnectOneStep(t *testing.T) {
	_, obs := sandholdConnectEnv(t)
	f := newSandholdC1Node(t)
	sandholdC1Dash(t, f.srv.URL)
	a := sandholdAccountGet(t)
	body, _ := json.Marshal(map[string]any{"account": sandholdUseAccountReq{Node: a.Node, Terms: a.Terms.Version, DPA: a.DPA.Version}})
	if code, m, raw := sandholdConnectCall(t, sandholdAgentCaller, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", string(body), true); code != http.StatusForbidden || m["code"] != "agent_initiated" {
		t.Fatalf("agent: %d %s", code, raw)
	}
	code, m, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", string(body), true)
	f.noKeys(t, "connect", raw)
	if code != http.StatusOK || m["state"] != sandholdFlowConnected {
		t.Fatalf("connect: %d %s", code, raw)
	}
	first, _ := sandholdLoadConnection(obs)

	// Disconnect removes the key, the record and the device key.
	if code, _, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/disconnect", "{}", true); code != http.StatusOK {
		t.Fatalf("disconnect: %d %s", code, raw)
	}
	if dev, _ := sandholdLoadDevice(obs, f.srv.URL); dev != nil {
		t.Fatal("disconnect kept the device key")
	}
	if len(f.revoked) != 1 {
		t.Fatalf("revoked %v", f.revoked)
	}
	// Connecting again makes a new account (the device key went).
	if code, _, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", string(body), true); code != http.StatusOK {
		t.Fatalf("connect again: %d %s", code, raw)
	}
	again, _ := sandholdLoadConnection(obs)
	if again.DeviceKey == first.DeviceKey || len(f.accounts) != 2 {
		t.Fatalf("after disconnect the same device key was used: %+v %+v", first, again)
	}
}

// TestSandholdSilentRenewal: a kept key that expired is renewed at the one
// seam a launch resolves its credential at, and a 401 from the node renews
// it inside a call; both keep the same account, and nothing asks the
// person.
func TestSandholdSilentRenewal(t *testing.T) {
	deps, _ := sandholdTestDeps(t)
	deps.now = time.Now
	f := newSandholdC1Node(t)
	savedEnv, savedRenew := sandholdLookupEnv, sandholdRenewDeps
	sandholdLookupEnv = func(string) (string, bool) { return "", false }
	sandholdRenewDeps = func(dir string) sandholdDeps {
		d := deps
		d.observerDir = dir
		return d
	}
	sandholdSetState(deps.observerDir, config.Default().Terminal.Sandbox.SandHold)
	t.Cleanup(func() {
		sandholdLookupEnv, sandholdRenewDeps = savedEnv, savedRenew
		sandholdDirMu.Lock()
		sandholdDirSet, sandholdCfgSet = "", nil
		sandholdDirMu.Unlock()
	})

	k, _, err := sandholdRegisterKeep(context.Background(), deps, f.srv.URL, &sandhold.Accept{Terms: f.terms, DPA: f.dpa}, nil)
	if err != nil {
		t.Fatal(err)
	}
	user := k.conn.User

	// The record says the key expired: the probe does not block (it
	// renews), and resolving the credential renews it.
	conn := k.conn
	conn.ExpiresAt = time.Now().Add(-time.Hour)
	if err := sandholdSaveConnection(deps.observerDir, conn); err != nil {
		t.Fatal(err)
	}
	if p := sandholdProbeFor(&conn, nil, false, time.Now()); p.Verdict != "" || !strings.Contains(p.Hint, "Observer gets a new one at the next launch") {
		t.Fatalf("probe of a renewable expired key: %+v", p)
	}
	f.expireAll()
	cred, err := sandholdHostedCredential(deps.observerDir)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := sandholdLoadConnection(deps.observerDir)
	if f.posts != 2 || after.User != user || after.Expired(time.Now()) || cred.Get(sandhold.EnvKey) == "" {
		t.Fatalf("renewal: posts %d, user %q -> %q, %+v", f.posts, user, after.User, after)
	}
	if len(f.revoked) != 1 {
		t.Fatalf("the replaced key was not revoked: %v", f.revoked)
	}

	// A key the node stops taking mid-use: the box's call gets a 401,
	// renews once, and goes through.
	f.expireAll()
	box, err := sandholdNewBox(cred, f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if who, err := box.API().Whoami(context.Background()); err != nil || who.User != "dev1" {
		t.Fatalf("whoami after a 401: %+v %v", who, err)
	}
	if f.posts != 3 {
		t.Fatalf("registers: %d, want 3", f.posts)
	}

	// Not renewable (a browser sign-in's key): no renewal is tried.
	plain := sandhold.Connection{URL: f.srv.URL, ExpiresAt: time.Now().Add(-time.Hour)}
	if sandholdShouldRenew(&plain, time.Now()) {
		t.Fatal("a browser sign-in's key would be renewed")
	}
	if p := sandholdProbeFor(&plain, nil, false, time.Now()); p.Verdict != verdictSandholdKeyExpired {
		t.Fatalf("probe of an expired browser key: %+v", p)
	}
	if _, err := sandholdRenewKey(context.Background(), t.TempDir(), f.srv.URL, ""); !errors.Is(err, errSandholdNoDevice) {
		t.Fatalf("renewal with no device key: %v", err)
	}
}

func TestSandholdRenewRows(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	dev := func(exp time.Time) *sandhold.Connection {
		return &sandhold.Connection{URL: "https://n", DeviceKey: "abc", ExpiresAt: exp}
	}
	cases := []struct {
		name string
		conn *sandhold.Connection
		want bool
	}{
		{"none", nil, false},
		{"browser key, expired", &sandhold.Connection{URL: "https://n", ExpiresAt: now.Add(-time.Hour)}, false},
		{"org member", &sandhold.Connection{URL: "https://n", DeviceKey: "abc", OrgIssuer: "x", ExpiresAt: now.Add(-time.Hour)}, false},
		{"no expiry", dev(time.Time{}), false},
		{"expired", dev(now.Add(-time.Hour)), true},
		{"within a day", dev(now.Add(23 * time.Hour)), true},
		{"a week left", dev(now.Add(7 * 24 * time.Hour)), false},
	}
	for _, tc := range cases {
		if got := sandholdShouldRenew(tc.conn, now); got != tc.want {
			t.Errorf("%s: renew %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestSandholdAccountLines(t *testing.T) {
	legal := func(v *sandholdAccountView) {
		v.Terms = sandhold.LegalDoc{Version: "t", URL: "https://n/legal/terms"}
		v.DPA = sandhold.LegalDoc{Version: "d", URL: "https://n/legal/dpa"}
	}
	cases := []struct {
		name string
		v    sandholdAccountView
		want []string
		can  bool
	}{
		{"connected", sandholdAccountView{}, nil, false},
		{"new", sandholdAccountView{Needed: true, Node: "https://n", OneStep: true, Open: true, Offer: "Start free."}, []string{"Creates a SandHold account for this machine on https://n.", "Start free.", "Pressing it accepts SandHold's Terms (https://n/legal/terms) and DPA (https://n/legal/dpa)."}, true},
		{"known", sandholdAccountView{Needed: true, Node: "https://n", OneStep: true, Known: true}, []string{"Connects this machine again to its SandHold account on https://n.", "Pressing it accepts SandHold's Terms (https://n/legal/terms) and DPA (https://n/legal/dpa)."}, true},
		{"closed", sandholdAccountView{Needed: true, Node: "https://n", OneStep: true, Reason: "paused"}, []string{"SandHold at https://n cannot make an account for this machine: paused"}, false},
		{"older node", sandholdAccountView{Needed: true, Node: "https://n", Browser: true}, []string{"This SandHold node (https://n) has no one-step sign-up yet: after this, its sign-in page opens, where you create an account or sign in."}, false},
		{"unreachable", sandholdAccountView{Needed: true, Node: "https://n", Problem: "timeout"}, []string{"SandHold at https://n could not be reached (timeout), so this machine cannot be connected now. Try again in a moment."}, false},
	}
	for _, tc := range cases {
		if tc.v.OneStep {
			legal(&tc.v)
		}
		got := sandholdAccountLines(tc.v)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
		tc.v.Lines = got
		if sandholdAccountCanRegister(tc.v) != tc.can {
			t.Errorf("%s: can register %v, want %v", tc.name, !tc.can, tc.can)
		}
	}
}

// TestSandholdConnectCLIOneStep: `observer sandbox connect` with no node
// and no saved connection uses the one-step sign-up, never without the
// person's yes.
func TestSandholdConnectCLIOneStep(t *testing.T) {
	deps, opened := sandholdTestDeps(t)
	deps.now = time.Now
	f := newSandholdC1Node(t)
	deps.lookupEnv = func(k string) (string, bool) {
		if k == sandhold.EnvDefaultURL {
			return f.srv.URL, true
		}
		return "", false
	}
	var out bytes.Buffer
	err := runSandholdConnectWith(context.Background(), &out, deps, "", sandholdConnectOpts{})
	if err == nil || !strings.Contains(err.Error(), "--yes") || f.posts != 0 {
		t.Fatalf("no yes: %v posts %d\n%s", err, f.posts, out.String())
	}
	asked := ""
	out.Reset()
	err = runSandholdConnectWith(context.Background(), &out, deps, "", sandholdConnectOpts{ask: func(p string) (bool, error) { asked = p; return false, nil }})
	if err != nil || asked == "" || f.posts != 0 || !strings.Contains(out.String(), "nothing was sent") {
		t.Fatalf("declined: %v %q posts %d\n%s", err, asked, f.posts, out.String())
	}
	out.Reset()
	if err := runSandholdConnectWith(context.Background(), &out, deps, "", sandholdConnectOpts{yes: true}); err != nil {
		t.Fatalf("connect: %v\n%s", err, out.String())
	}
	f.noKeys(t, "connect output", out.String())
	for _, want := range []string{
		"Creates a SandHold account for this machine on " + f.srv.URL,
		"Pressing it accepts SandHold's Terms (" + f.srv.URL + "/legal/terms)",
		"A new SandHold account was made for this machine",
		"Connected to " + f.srv.URL,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out.String())
		}
	}
	if len(*opened) != 0 {
		t.Fatalf("the one-step sign-up opened a browser: %v", *opened)
	}
	if conn, _ := sandholdLoadConnection(deps.observerDir); conn == nil || conn.DeviceKey == "" {
		t.Fatalf("connection: %+v", conn)
	}
}

// sandholdTestStarter and sandholdTestVerified are a node's free grants
// at SandHold's defaults (2026-12-06), as its device sign-up offers them.
var (
	sandholdTestStarter = map[string]any{
		"kind": "starter", "creditUsd": 10, "days": 14, "tiers": []string{"sealed"}, "network": "allowlist",
		"maxRunMinutes": 30, "cpu": "1", "memory": "2Gi", "disk": "10Gi", "atOnce": 2, "perDay": 20,
		"cpuThrottle": map[string]any{"abovePercent": 80, "afterMinutes": 10, "toPercent": 25},
	}
	sandholdTestVerified = map[string]any{
		"kind": "verified", "creditUsd": 80, "days": 30, "tiers": []string{"shared", "shielded", "sealed", "vault"}, "network": "per_domain",
		"maxRunMinutes": 120, "cpu": "2", "memory": "4Gi", "disk": "20Gi", "atOnce": 4,
	}
)
