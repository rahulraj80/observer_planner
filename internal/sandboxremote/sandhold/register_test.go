package sandhold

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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeC1 is a SandHold node's device register as contract C1 says it
// (2026-12-14), checked the way the node checks it: timestamp window, nonce
// replay, signature over the seven lines, legal versions for a new key.
type fakeC1 struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	known  map[string]bool // key id -> account made
	nonces map[string]bool
	terms  string
	dpa    string
	open   bool
	// refuse, when set, is the error code the POST answers with.
	refuse string
	posts  int
	now    time.Time
}

func newFakeC1(t *testing.T) *fakeC1 {
	f := &fakeC1{t: t, known: map[string]bool{}, nonces: map[string]bool{}, terms: "2026-12-01", dpa: "2026-11-15", open: true, now: time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeC1) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != RegisterPath {
		http.NotFound(w, r)
		return
	}
	if r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
		f.t.Errorf("the register carried a credential")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodGet {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"open": f.open, "reason": map[bool]string{false: "closed for now"}[f.open],
			"terms":   map[string]string{"version": f.terms, "url": f.srv.URL + "/legal/terms"},
			"dpa":     map[string]string{"version": f.dpa, "url": f.srv.URL + "/legal/dpa"},
			"privacy": map[string]string{"version": "p1", "url": f.srv.URL + "/legal/privacy"},
			"offer":   map[string]any{"starter": map[string]any{"creditUsd": 10, "days": 14, "tiers": []string{"sealed"}}},
		})
		return
	}
	f.posts++
	var b registerBody
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		f.fail(w, 400, RegisterInvalidRequest, "bad json", "")
		return
	}
	if f.refuse != "" {
		code := f.refuse
		status := map[string]int{RegisterSignupClosed: 403, RegisterSignupLimit: 429, RegisterSlowDown: 429, RegisterAccessDenied: 403, RegisterInvalidSignature: 401}[code]
		if status == 0 {
			status = 400
		}
		if code == RegisterSignupLimit {
			w.Header().Set("Retry-After", "600")
		}
		f.fail(w, status, code, "node says "+code, "")
		return
	}
	pub, err := base64.RawURLEncoding.DecodeString(b.PublicKey)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		f.fail(w, 400, RegisterInvalidRequest, "bad key", "")
		return
	}
	ts, err := time.Parse(time.RFC3339, b.Timestamp)
	if err != nil || ts.Sub(f.now).Abs() > 5*time.Minute {
		f.fail(w, 400, RegisterStale, "clock", "")
		return
	}
	nb, err := base64.RawURLEncoding.DecodeString(b.Nonce)
	if err != nil || len(nb) < 16 {
		f.fail(w, 400, RegisterInvalidRequest, "nonce", "")
		return
	}
	if f.nonces[b.PublicKey+b.Nonce] {
		f.fail(w, 400, RegisterReplayed, "seen", "")
		return
	}
	f.nonces[b.PublicKey+b.Nonce] = true
	sig, _ := base64.RawURLEncoding.DecodeString(b.Signature)
	msg := strings.Join([]string{"sandhold-device-register-v1", f.srv.URL, b.Timestamp, b.Nonce, b.PublicKey, b.Accept.Terms, b.Accept.DPA}, "\n")
	if !ed25519.Verify(pub, []byte(msg), sig) {
		f.fail(w, 401, RegisterInvalidSignature, "bad signature", "")
		return
	}
	h := sha256.Sum256(pub)
	id := hex.EncodeToString(h[:])
	created := !f.known[id]
	if created {
		if b.Accept.Terms != f.terms || b.Accept.DPA != f.dpa {
			f.fail(w, 400, RegisterTermsChanged, "the terms changed", "")
			return
		}
		if !f.open {
			f.fail(w, 403, RegisterSignupClosed, "closed", "")
			return
		}
		f.known[id] = true
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"api_key": fmt.Sprintf("shk_%s_%d", id[:8], f.posts), "key_id": fmt.Sprintf("k%d", f.posts),
		"org": "org_self", "user": "dev_" + id[:6], "expires_at": f.now.Add(30 * 24 * time.Hour), "created": created,
	})
}

func (f *fakeC1) fail(w http.ResponseWriter, status int, code, desc, fix string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	m := map[string]string{"error": code, "error_description": desc}
	if fix != "" {
		m["fix"] = fix
	}
	_ = json.NewEncoder(w).Encode(m)
}

func TestRegisterInfoAndCreateThenRenew(t *testing.T) {
	f := newFakeC1(t)
	c := NewClient(f.srv.URL, "")
	info, err := c.RegisterInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Open || info.Accept() != (Accept{Terms: "2026-12-01", DPA: "2026-11-15"}) || info.Offer == nil || info.Offer.Starter == nil {
		t.Fatalf("info = %+v", info)
	}
	k, err := NewDeviceKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := c.Register(context.Background(), k, "Observer on test", info.Accept(), f.now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reg.Created || reg.Key == "" || reg.KeyID != "k1" || reg.ExpiresAt.IsZero() {
		t.Fatalf("first register = %+v", reg)
	}
	// The same key again: the same account, a new key (how renewal works),
	// even with no versions accepted.
	again, err := c.Register(context.Background(), k, "Observer on test", Accept{}, f.now.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if again.Created || again.Key == reg.Key || again.User != reg.User {
		t.Fatalf("renewal = %+v (first %+v)", again, reg)
	}
}

func TestRegisterRefusalRows(t *testing.T) {
	// Every C1 refusal code has a row, and each reads into a RegisterError
	// with a sentence and a fix.
	want := []string{"invalid_request", "invalid_signature", "stale_request", "replayed", "terms_changed", "signup_closed", "signup_limit", "access_denied", "slow_down"}
	if got := RegisterRefusalCodes(); !slices.Equal(got, want) {
		t.Fatalf("codes = %v, want %v", got, want)
	}
	for _, code := range want {
		t.Run(code, func(t *testing.T) {
			f := newFakeC1(t)
			f.refuse = code
			k, _ := NewDeviceKey(nil)
			_, err := NewClient(f.srv.URL, "").Register(context.Background(), k, "x", Accept{Terms: f.terms, DPA: f.dpa}, f.now, nil)
			var re *RegisterError
			if !errors.As(err, &re) {
				t.Fatalf("err = %v (%T)", err, err)
			}
			if re.Code != code || re.Msg == "" || re.Fix == "" {
				t.Fatalf("refusal = %+v", re)
			}
			if code == RegisterSignupLimit && (re.RetryAfter != 10*time.Minute || !strings.Contains(re.Fix, "10 minutes")) {
				t.Fatalf("signup_limit = %+v", re)
			}
		})
	}
}

func TestRegisterChecksTheNodeWouldMake(t *testing.T) {
	f := newFakeC1(t)
	c := NewClient(f.srv.URL, "")
	k, _ := NewDeviceKey(nil)
	acc := Accept{Terms: f.terms, DPA: f.dpa}
	cases := []struct {
		name string
		run  func() error
		code string
	}{
		{"stale clock", func() error {
			_, err := c.Register(context.Background(), k, "x", acc, f.now.Add(-10*time.Minute), nil)
			return err
		}, RegisterStale},
		{"old terms", func() error {
			_, err := c.Register(context.Background(), k, "x", Accept{Terms: "old", DPA: f.dpa}, f.now, nil)
			return err
		}, RegisterTermsChanged},
		{"replayed nonce", func() error {
			fixed := bytes.Repeat([]byte{7}, 16)
			if _, err := c.Register(context.Background(), k, "x", acc, f.now, bytes.NewReader(fixed)); err != nil {
				return err
			}
			_, err := c.Register(context.Background(), k, "x", acc, f.now, bytes.NewReader(fixed))
			return err
		}, RegisterReplayed},
		{"signed for another node", func() error {
			body, _ := SignRegister("https://other.example", k, "x", acc, f.now, nil)
			return registerError(c.Do(context.Background(), http.MethodPost, RegisterPath, body, nil))
		}, RegisterInvalidSignature},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var re *RegisterError
			if err := tc.run(); !errors.As(err, &re) || re.Code != tc.code {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
		})
	}
}

func TestRegisterOnAnOlderNode(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c := NewClient(srv.URL, "")
	if _, err := c.RegisterInfo(context.Background()); !errors.Is(err, ErrNoDeviceRegister) {
		t.Fatalf("info err = %v", err)
	}
	k, _ := NewDeviceKey(nil)
	if _, err := c.Register(context.Background(), k, "x", Accept{}, time.Now(), nil); !errors.Is(err, ErrNoDeviceRegister) {
		t.Fatalf("register err = %v", err)
	}
}

func TestRegisterMessageLines(t *testing.T) {
	got := string(RegisterMessage("https://n.example/", "2026-12-14T10:00:00Z", "bm9uY2U", "cHVi", Accept{Terms: "t1", DPA: "d1"}))
	want := "sandhold-device-register-v1\nhttps://n.example\n2026-12-14T10:00:00Z\nbm9uY2U\ncHVi\nt1\nd1"
	if got != want {
		t.Fatalf("message =\n%q\nwant\n%q", got, want)
	}
}

func TestDeviceKeyCustody(t *testing.T) {
	k, err := NewDeviceKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	r := DeviceRecord{URL: "https://n.example", Key: k, Accepted: Accept{Terms: "t", DPA: "d"}, Created: time.Unix(1, 0)}
	b, err := EncodeDevice(r)
	if err != nil {
		t.Fatal(err)
	}
	back, err := DecodeDevice(b)
	if err != nil {
		t.Fatal(err)
	}
	if back.Key.ID() != k.ID() || back.Key.PublicKey() != k.PublicKey() || back.Accepted != r.Accepted || back.URL != r.URL {
		t.Fatalf("round trip = %+v", back)
	}
	// The private half never prints, by any verb.
	var seed struct {
		Seed string `json:"seed"`
	}
	_ = json.Unmarshal(b, &seed)
	for _, s := range []string{fmt.Sprint(k), fmt.Sprintf("%v %+v %#v %s %q", k, k, k, k, k), fmt.Sprint(r), fmt.Sprintf("%+v %#v", r, r)} {
		if strings.Contains(s, seed.Seed) || strings.Contains(s, base64.RawURLEncoding.EncodeToString(k.priv)) {
			t.Fatalf("a device key printed its secret: %s", s)
		}
	}
	if _, err := DecodeDevice([]byte(`{"version":1,"url":"x","seed":"short"}`)); err == nil {
		t.Fatal("a bad seed parsed")
	}
	if DeviceRecordName("https://a.example") == DeviceRecordName("https://b.example") {
		t.Fatal("two nodes share a record name")
	}
}

func TestRenewingKeyRetriesOnce(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Header.Get("X-API-Key"))
		if r.Header.Get("X-API-Key") != "key-NEW-7" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"the key expired","fix":"connect again"}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	renews := 0
	k := NewRenewingKey("old", func(_ context.Context, old string) (string, error) {
		renews++
		if old != "old" {
			t.Errorf("renew got %q", old)
		}
		return "key-NEW-7", nil
	})
	c := NewClientAuth(srv.URL, k, nil)
	var out map[string]bool
	if err := c.Do(context.Background(), http.MethodPost, "/v1/x", map[string]int{"a": 1}, &out); err != nil {
		t.Fatal(err)
	}
	if !out["ok"] || renews != 1 || !slices.Equal(calls, []string{"old", "key-NEW-7"}) {
		t.Fatalf("out %v renews %d calls %v", out, renews, calls)
	}
	// A node that refuses the new key too: one renewal, then its refusal.
	bad := NewRenewingKey("old", func(context.Context, string) (string, error) { renews++; return "still-old", nil })
	renews, calls = 0, nil
	err := NewClientAuth(srv.URL, bad, nil).Do(context.Background(), http.MethodGet, "/v1/x", nil, nil)
	var ae *APIError
	if !errors.As(err, &ae) || ae.Status != http.StatusUnauthorized || renews != 1 || len(calls) != 2 {
		t.Fatalf("err %v renews %d calls %v", err, renews, calls)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %s", k, k, k), "key-NEW-7") {
		t.Fatal("a renewing key printed its value")
	}
}
