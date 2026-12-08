package centralbilling

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testdata/ holds the files of sandhold_server's contract this client uses
// (internal/billing/testdata/contract/billing-upstream), byte-identical;
// MANIFEST.sha256 lists their hashes there.

func contractKey(name string) ed25519.PrivateKey {
	s := sha256.Sum256([]byte("sandhold-billing-contract-test-only:" + name))
	return ed25519.NewKeyFromSeed(s[:])
}

func read(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}

// The copies are sandhold_server's: each matches its line in the manifest.
func TestContractCopies(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "MANIFEST.sha256"))
	if err != nil {
		t.Fatal(err)
	}
	sums := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		sum, name, _ := strings.Cut(line, "  ")
		sums[name] = sum
	}
	ents, _ := os.ReadDir("testdata")
	for _, e := range ents {
		if e.Name() == "MANIFEST.sha256" {
			continue
		}
		f, _ := os.ReadFile(filepath.Join("testdata", e.Name()))
		h := sha256.Sum256(f)
		if sums[e.Name()] != hex.EncodeToString(h[:]) {
			t.Errorf("%s is not sandhold_server's", e.Name())
		}
	}
}

func TestSigningVectors(t *testing.T) {
	var c struct {
		Cases []struct {
			Name, Method, Target, Client, Date, Nonce, Body, StringToSign, Signature, KeyOf, Expect string
		}
	}
	read(t, "signing.json", &c)
	n := 0
	for _, x := range c.Cases {
		if x.Expect != "accept" {
			continue
		}
		d, _ := strconv.ParseInt(x.Date, 10, 64)
		req, _ := http.NewRequest(x.Method, "http://billing.test"+x.Target, nil)
		Sign(req, x.Client, contractKey(x.Client), []byte(x.Body), time.Unix(d, 0), x.Nonce)
		if got := StringToSign(x.Method, x.Target, x.Client, d, x.Nonce, []byte(x.Body)); got != x.StringToSign {
			t.Errorf("%s: string to sign %q", x.Name, got)
		}
		if got := req.Header.Get("Sandhold-Signature"); got != x.Signature {
			t.Errorf("%s: %s, want %s", x.Name, got, x.Signature)
		}
		n++
	}
	if n < 3 {
		t.Fatalf("%d accept cases", n)
	}
}

func TestEntitlementVectors(t *testing.T) {
	var keys struct{ Server struct{ PublicKey string } }
	read(t, "keys.json", &keys)
	pub, _ := base64.StdEncoding.DecodeString(keys.Server.PublicKey)
	var c struct {
		Cases []struct {
			Name, Client, Org, Expect string
			Envelope                  Envelope
			Now                       time.Time
			Decoded                   *Entitlement
		}
	}
	read(t, "entitlements.json", &c)
	for _, x := range c.Cases {
		e, err := Verify(x.Envelope, pub, x.Client, x.Org, x.Now)
		got := "accept"
		if err != nil {
			got = err.Error()
		}
		if got != x.Expect {
			t.Errorf("%s: %s, want %s", x.Name, got, x.Expect)
		}
		if x.Decoded != nil && (e == nil || *e != *x.Decoded) {
			t.Errorf("%s: %+v", x.Name, e)
		}
	}
}

// A fake service that answers each call with its contract vector, after
// checking the request's signature with the app's contract key.
func TestCallsAgainstVectors(t *testing.T) {
	type vec struct {
		Client, Method, Path string
		Status               int
		Request, Response    json.RawMessage
	}
	vecs := map[string]vec{}
	for _, f := range []string{"api-info.json", "api-seats.json", "api-session-card.json", "api-events.json", "api-account-close.json"} {
		var v vec
		read(t, f, &v)
		vecs[v.Method+" "+strings.Split(v.Path, "?")[0]] = v
	}
	app := contractKey("app:observer-cloud")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d, _ := strconv.ParseInt(r.Header.Get("Sandhold-Date"), 10, 64)
		sig, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Sandhold-Signature"), "ed25519="))
		if r.Header.Get("Sandhold-Client") != "app:observer-cloud" ||
			!ed25519.Verify(app.Public().(ed25519.PublicKey), []byte(StringToSign(r.Method, r.URL.RequestURI(), "app:observer-cloud", d, r.Header.Get("Sandhold-Nonce"), body)), sig) {
			w.WriteHeader(401)
			w.Write([]byte(`{"code":"bad_signature","error":"bad signature"}`))
			return
		}
		v, ok := vecs[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(404)
			return
		}
		w.WriteHeader(v.Status)
		w.Write(v.Response)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, ID: "app:observer-cloud", Key: app, HTTP: srv.Client(), Now: time.Now}
	ctx := context.Background()
	in, err := c.Info(ctx)
	if err != nil || in.Provider == "" || !in.TestMode {
		t.Fatalf("info %+v %v", in, err)
	}
	if err := c.SetSeats(ctx, "obs_1", "team", 3); err != nil {
		t.Fatal(err)
	}
	s, err := c.CardSession(ctx, "obs_1", "https://observer.example/billing", "")
	if err != nil || s.Session == "" || s.URL == "" {
		t.Fatalf("session %+v %v", s, err)
	}
	ev, next, err := c.Events(ctx, 0, 100)
	if err != nil || len(ev) == 0 || next == 0 {
		t.Fatalf("events %v %d %v", ev, next, err)
	}
	// Closing a deleted org's account (idempotent at the service: the
	// again and unknown vectors are 200 too).
	if err := c.CloseAccount(ctx, "org_a"); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"api-account-close-again.json", "api-account-close-unknown.json"} {
		var v vec
		read(t, f, &v)
		if v.Status != 200 || v.Path != "/billing/v1/accounts/close" {
			t.Errorf("%s: %d %s", f, v.Status, v.Path)
		}
	}
	// A wrong key is refused, and the refusal decodes.
	c.Key = contractKey("node:sb")
	var e *Error
	if _, err := c.Info(ctx); !errors.As(err, &e) || e.Status != 401 || e.Code != "bad_signature" {
		t.Errorf("wrong key: %v", err)
	}
}

// The flag off: no client, nothing changes.
func TestFromEnvOff(t *testing.T) {
	c, err := FromEnv(func(string) string { return "" })
	if c != nil || err != nil {
		t.Fatalf("%v %v", c, err)
	}
	if _, err := FromEnv(func(k string) string {
		if k == EnvURL {
			return "http://billing.example"
		}
		return ""
	}); err == nil {
		t.Error("plain http off loopback was accepted")
	}
	if _, err := FromEnv(func(k string) string {
		if k == EnvURL {
			return "http://127.0.0.1:18310"
		}
		return ""
	}); err == nil {
		t.Error("no key files was accepted")
	}
}

// A test-mode run against a real service (sb's): set
// SBCI_CENTRAL_BILLING_LIVE_TEST=1 and the four SBCI_CENTRAL_BILLING_*
// variables. It makes a throwaway org's account, a simulated card, seats,
// reads the entitlement and closes the account.
func TestLiveTestMode(t *testing.T) {
	if os.Getenv("SBCI_CENTRAL_BILLING_LIVE_TEST") != "1" {
		t.Skip("set SBCI_CENTRAL_BILLING_LIVE_TEST=1 and the SBCI_CENTRAL_BILLING_* variables")
	}
	c, err := FromEnv(os.Getenv)
	if err != nil || c == nil {
		t.Fatalf("%v %v", c, err)
	}
	ctx := context.Background()
	in, err := c.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !in.TestMode {
		t.Fatal("the service is not in test mode: stopped")
	}
	org := "obs_livecheck_" + strconv.FormatInt(time.Now().Unix(), 36)
	a, err := c.EnsureAccount(ctx, org, "B1 live check (throwaway)", "", false)
	if err != nil || a.Account == "" {
		t.Fatalf("account %+v %v", a, err)
	}
	t.Logf("account %s customer %s", a.Account, a.Customer)
	testCard := ""
	if in.Simulated && in.Instant {
		testCard = "4000003800000446"
	}
	s, err := c.CardSession(ctx, org, "https://observer.example/billing", testCard)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("session %s at %s (simulated %v)", s.Session, s.Provider, s.Simulated)
	if err := c.SetSeats(ctx, org, "team", 2); err != nil {
		t.Fatal(err)
	}
	e, err := c.Entitlement(ctx, org)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("entitlement: mayCreate %v credit %d paying %v", e.MayCreate, e.CreditLeftCents, e.Paying)
	if err := c.CloseAccount(ctx, org); err != nil {
		t.Fatal(err)
	}
}

// The sign-up record (sandhold_server bb44605): the Observer vector is
// replayed against a fake service that checks the signature with the
// app's contract key and the request body against the vector's, and the
// answer decodes. The node vectors and the refusal pin the same shape.
func TestRecordSignupAgainstVectors(t *testing.T) {
	type vec struct {
		Client, Method, Path string
		Status               int
		Request, Response    json.RawMessage
	}
	var obs vec
	read(t, "api-signup-observer.json", &obs)
	if obs.Client != "app:observer-cloud" || obs.Method != http.MethodPost || obs.Path != "/billing/v1/accounts/signup" {
		t.Fatalf("observer vector: %+v", obs)
	}
	app := contractKey("app:observer-cloud")
	var answer vec
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		body, _ := io.ReadAll(r.Body)
		d, _ := strconv.ParseInt(r.Header.Get("Sandhold-Date"), 10, 64)
		sig, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(r.Header.Get("Sandhold-Signature"), "ed25519="))
		if r.Method != obs.Method || r.URL.Path != obs.Path || r.Header.Get("Content-Type") != "application/json" ||
			!ed25519.Verify(app.Public().(ed25519.PublicKey), []byte(StringToSign(r.Method, r.URL.RequestURI(), obs.Client, d, r.Header.Get("Sandhold-Nonce"), body)), sig) {
			w.WriteHeader(401)
			w.Write([]byte(`{"code":"bad_signature","error":"bad signature"}`))
			return
		}
		var got, want any
		if err := json.Unmarshal(body, &got); err != nil {
			t.Errorf("body %s: %v", body, err)
		}
		_ = json.Unmarshal(answer.Request, &want)
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Errorf("request body\n got %s\nwant %s", gb, wb)
		}
		w.WriteHeader(answer.Status)
		w.Write(answer.Response)
	}))
	defer srv.Close()
	c := &Client{Base: srv.URL, ID: obs.Client, Key: app, HTTP: srv.Client(), Now: time.Now}
	ctx := context.Background()
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	acc := []SignupAcceptance{{"terms", "2026-12-06", at}, {"dpa", "2026-12-06", at}}

	answer = obs
	r, err := c.RecordSignup(ctx, "obs_1", acc, &SignupSignals{NetPrefix: "2001:db8:1::/48", UAFamily: "safari/mobile"})
	if err != nil || r.Org != "obs_1" || r.Account == "" || r.Recorded != 2 || r.Already != 0 || !r.Signals {
		t.Fatalf("observer sign-up: %+v %v", r, err)
	}

	// The node vectors: the same shape from another client; a retry is
	// "already", and a full address is refused (bad_signal) and decodes.
	c.ID, c.Key = "node:sb", contractKey("node:sb")
	app = c.Key
	obs.Client = "node:sb"
	for _, f := range []string{"api-signup.json", "api-signup-again.json"} {
		read(t, f, &answer)
		r, err := c.RecordSignup(ctx, "org_a", acc, &SignupSignals{NetPrefix: "203.0.113.0/24", UAFamily: "chrome/desktop"})
		if err != nil || r.Recorded+r.Already != 2 {
			t.Errorf("%s: %+v %v", f, r, err)
		}
	}
	read(t, "api-signup-refused.json", &answer)
	var e *Error
	if _, err := c.RecordSignup(ctx, "org_a", acc, &SignupSignals{NetPrefix: "203.0.113.7/32", UAFamily: "chrome/desktop"}); !errors.As(err, &e) || e.Status != 400 || e.Code != "bad_signal" {
		t.Errorf("refused: %v", err)
	}
	if hits != 4 {
		t.Errorf("%d calls, want 4", hits)
	}
}
