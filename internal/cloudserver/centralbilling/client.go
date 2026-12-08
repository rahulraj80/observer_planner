// Package centralbilling is observer-cloud's client of SandHold billing
// (sandhold_server's sandhold-billing; T13 B1, 2026-12-06), the billing
// system of record for SandHold and Observer: one customer record across
// both, one fleet-wide card ledger, provider secrets held only there.
//
// It is behind a flag: with SBCI_CENTRAL_BILLING_URL unset, FromEnv
// returns nil and nothing in observer-cloud changes. Observer's live Paddle
// path is not switched over in B1 (Rahul decides when); with the flag on,
// observer-cloud can mirror accounts and seats to the service (shadow mode)
// and run `observer-cloud central-billing check`.
//
// Every request is signed with the app's Ed25519 key (sandhold_server
// docs/design/billing-service.md §3; the contract's signing.json, copied
// into testdata). Entitlements are verified with the service's public key.
package centralbilling

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// The environment (all four together; URL unset turns the client off).
const (
	EnvURL           = "SBCI_CENTRAL_BILLING_URL"
	EnvClient        = "SBCI_CENTRAL_BILLING_CLIENT" // app:NAME as registered (default app:observer-cloud)
	EnvKeyFile       = "SBCI_CENTRAL_BILLING_KEY_FILE"
	EnvServerKeyFile = "SBCI_CENTRAL_BILLING_SERVER_KEY_FILE"
)

const requestContext = "sandhold-billing-request-v1"

// StringToSign is what a client signs for one request.
func StringToSign(method, target, client string, date int64, nonce string, body []byte) string {
	sum := sha256.Sum256(body)
	return strings.Join([]string{requestContext, method, target, client, strconv.FormatInt(date, 10), nonce, hex.EncodeToString(sum[:])}, "\n")
}

// Sign sets the four signature headers on r (nonce "" makes one).
func Sign(r *http.Request, client string, key ed25519.PrivateKey, body []byte, now time.Time, nonce string) {
	if nonce == "" {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		nonce = hex.EncodeToString(b)
	}
	sig := ed25519.Sign(key, []byte(StringToSign(r.Method, r.URL.RequestURI(), client, now.Unix(), nonce, body)))
	r.Header.Set("Sandhold-Client", client)
	r.Header.Set("Sandhold-Date", strconv.FormatInt(now.Unix(), 10))
	r.Header.Set("Sandhold-Nonce", nonce)
	r.Header.Set("Sandhold-Signature", "ed25519="+base64.StdEncoding.EncodeToString(sig))
}

// Error is a refusal from the service.
type Error struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Msg    string `json:"error"`
	Expect int64  `json:"expect,omitempty"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("central billing: %d %s: %s", e.Status, e.Code, e.Msg)
}

// Client talks to the billing service as one app.
type Client struct {
	Base      string
	ID        string
	Key       ed25519.PrivateKey
	ServerKey ed25519.PublicKey
	HTTP      *http.Client
	Now       func() time.Time
}

func readKey(path string, size int) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	k, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != size {
		return nil, fmt.Errorf("%s: not the base64 of a %d-byte Ed25519 key", path, size)
	}
	return k, nil
}

// FromEnv is the client the environment configures, or nil when
// SBCI_CENTRAL_BILLING_URL is unset (the flag is off).
func FromEnv(getenv func(string) string) (*Client, error) {
	base := strings.TrimSuffix(strings.TrimSpace(getenv(EnvURL)), "/")
	if base == "" {
		return nil, nil
	}
	if !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://127.0.0.1:") && !strings.HasPrefix(base, "http://localhost:") {
		return nil, fmt.Errorf("%s must be https (or http on loopback)", EnvURL)
	}
	id := strings.TrimSpace(getenv(EnvClient))
	if id == "" {
		id = "app:observer-cloud"
	}
	if !strings.HasPrefix(id, "app:") {
		return nil, fmt.Errorf("%s must be app:NAME", EnvClient)
	}
	kf, sf := getenv(EnvKeyFile), getenv(EnvServerKeyFile)
	if kf == "" || sf == "" {
		return nil, fmt.Errorf("%s needs %s and %s", EnvURL, EnvKeyFile, EnvServerKeyFile)
	}
	key, err := readKey(kf, ed25519.PrivateKeySize)
	if err != nil {
		return nil, err
	}
	pub, err := readKey(sf, ed25519.PublicKeySize)
	if err != nil {
		return nil, err
	}
	return &Client{Base: base, ID: id, Key: ed25519.PrivateKey(key), ServerKey: ed25519.PublicKey(pub), HTTP: &http.Client{Timeout: 10 * time.Second}, Now: time.Now}, nil
}

// Call makes one signed call; out takes a 200/201 answer.
func (c *Client) Call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	Sign(req, c.ID, c.Key, body, c.Now(), "")
	res, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("central billing: %w", err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
	if err != nil {
		return err
	}
	if res.StatusCode != 200 && res.StatusCode != 201 {
		e := &Error{Status: res.StatusCode}
		_ = json.Unmarshal(b, e)
		return e
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

// Info is what the service is.
type Info struct {
	Provider       string `json:"provider"`
	Label          string `json:"label"`
	TestMode       bool   `json:"testMode"`
	Simulated      bool   `json:"simulated"`
	Instant        bool   `json:"instant"`
	EntitlementTTL string `json:"entitlementTtl"`
	KeyID          string `json:"keyid"`
}

func (c *Client) Info(ctx context.Context) (*Info, error) {
	var in Info
	return &in, c.Call(ctx, http.MethodGet, "/billing/v1/info", nil, &in)
}

// Account is an org's account and the customer it belongs to.
type Account struct {
	Account  string `json:"account"`
	Customer string `json:"customer"`
	Created  bool   `json:"created"`
}

// EnsureAccount makes (or returns) an Observer org's account. A verified
// email joins the customer a SandHold org with the same verified email has.
func (c *Client) EnsureAccount(ctx context.Context, org, name, email string, emailVerified bool) (*Account, error) {
	var a Account
	return &a, c.Call(ctx, http.MethodPost, "/billing/v1/accounts", map[string]any{"org": org, "name": name, "email": email, "emailVerified": emailVerified}, &a)
}

// Session is a card or top-up page minted by the service.
type Session struct {
	Session   string          `json:"session"`
	Provider  string          `json:"provider"`
	URL       string          `json:"url"`
	Paddle    json.RawMessage `json:"paddle,omitempty"`
	TestMode  bool            `json:"testMode"`
	Simulated bool            `json:"simulated"`
}

// CardSession asks for a card page (testCard only while the service
// simulates charges).
func (c *Client) CardSession(ctx context.Context, org, returnURL, testCard string) (*Session, error) {
	in := map[string]any{"org": org, "purpose": "card", "amountCents": 0, "returnUrl": returnURL}
	if testCard != "" {
		in["testCard"] = testCard
	}
	var s Session
	return &s, c.Call(ctx, http.MethodPost, "/billing/v1/sessions", in, &s)
}

// Event is one event of the app's feed.
type Event struct {
	Seq  int64          `json:"seq"`
	Org  string         `json:"org"`
	Type string         `json:"type"`
	At   time.Time      `json:"at"`
	Data map[string]any `json:"data"`
}

// Events is the feed after seq.
func (c *Client) Events(ctx context.Context, after int64, limit int) ([]Event, int64, error) {
	var out struct {
		Events []Event `json:"events"`
		Next   int64   `json:"next"`
	}
	err := c.Call(ctx, http.MethodGet, fmt.Sprintf("/billing/v1/events?after=%d&limit=%d", after, limit), nil, &out)
	return out.Events, out.Next, err
}

// SetSeats records an org's seats (shadow mode in B1).
func (c *Client) SetSeats(ctx context.Context, org, plan string, seats int) error {
	return c.Call(ctx, http.MethodPost, "/billing/v1/seats", map[string]any{"org": org, "plan": plan, "seats": seats}, nil)
}

// CloseAccount tells the service the org was deleted.
func (c *Client) CloseAccount(ctx context.Context, org string) error {
	return c.Call(ctx, http.MethodPost, "/billing/v1/accounts/close", map[string]any{"org": org}, nil)
}

// SignupAcceptance is one document version a person accepted at sign-up.
type SignupAcceptance struct {
	Doc        string    `json:"doc"` // terms, dpa, privacy
	Version    string    `json:"version"`
	AcceptedAt time.Time `json:"acceptedAt"`
}

// SignupSignals are the privacy-minimal sign-up signals: the network
// prefix only (an IPv4 /24 or an IPv6 /48; the service refuses anything
// finer) and a coarse BROWSER/PLATFORM family (chrome/desktop, ...).
type SignupSignals struct {
	NetPrefix string `json:"netPrefix"`
	UAFamily  string `json:"uaFamily"`
}

// SignupResult is the service's answer: how many acceptances it newly
// recorded, how many it had already (a retry), and whether it stored the
// signals.
type SignupResult struct {
	Org      string `json:"org"`
	Account  string `json:"account"`
	Recorded int    `json:"recorded"`
	Already  int    `json:"already"`
	Signals  bool   `json:"signals"`
}

// RecordSignup sends an org's sign-up record (POST
// /billing/v1/accounts/signup, contract api-signup*.json): the documents
// accepted and when, and the optional signals (nil sends none). The
// service is idempotent: a retry records nothing twice.
func (c *Client) RecordSignup(ctx context.Context, org string, acceptances []SignupAcceptance, signals *SignupSignals) (*SignupResult, error) {
	in := struct {
		Org         string             `json:"org"`
		Acceptances []SignupAcceptance `json:"acceptances"`
		Signals     *SignupSignals     `json:"signals,omitempty"`
	}{org, acceptances, signals}
	var r SignupResult
	if err := c.Call(ctx, http.MethodPost, "/billing/v1/accounts/signup", in, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Envelope is a signed entitlement.
type Envelope struct {
	Payload string `json:"payload"`
	KeyID   string `json:"keyid"`
	Sig     string `json:"sig"`
}

// Entitlement is what an org may do.
type Entitlement struct {
	V               int       `json:"v"`
	Client          string    `json:"client"`
	Org             string    `json:"org"`
	Account         string    `json:"account"`
	Issued          time.Time `json:"issued"`
	Expires         time.Time `json:"expires"`
	CreditLeftCents int64     `json:"creditLeftCents"`
	Paying          bool      `json:"paying"`
	MayCreate       bool      `json:"mayCreate"`
	Throttle        bool      `json:"throttle"`
	Held            bool      `json:"held"`
	Reason          string    `json:"reason,omitempty"`
}

// The verdicts (the contract's entitlements.json).
var (
	ErrKeyID     = errors.New("unknown_key")
	ErrSignature = errors.New("bad_signature")
	ErrFormat    = errors.New("bad_format")
	ErrVersion   = errors.New("unknown_version")
	ErrClient    = errors.New("other_client")
	ErrOrg       = errors.New("other_org")
	ErrExpired   = errors.New("expired")
)

// KeyID is the hex of sha256(pub)[:16].
func KeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return hex.EncodeToString(h[:16])
}

// Verify checks an envelope for client and org at now.
func Verify(env Envelope, pub ed25519.PublicKey, client, org string, now time.Time) (*Entitlement, error) {
	if env.KeyID != KeyID(pub) {
		return nil, ErrKeyID
	}
	b, err1 := base64.StdEncoding.DecodeString(env.Payload)
	sig, err2 := base64.StdEncoding.DecodeString(env.Sig)
	if err1 != nil || err2 != nil {
		return nil, ErrFormat
	}
	if !ed25519.Verify(pub, b, sig) {
		return nil, ErrSignature
	}
	var e Entitlement
	if err := json.Unmarshal(b, &e); err != nil {
		return nil, ErrFormat
	}
	if e.V != 1 {
		return nil, ErrVersion
	}
	if !e.Expires.After(e.Issued) {
		return nil, ErrFormat
	}
	if e.Client != client {
		return nil, ErrClient
	}
	if e.Org != org {
		return nil, ErrOrg
	}
	if !now.Before(e.Expires) {
		return &e, ErrExpired
	}
	return &e, nil
}

// Entitlement fetches and verifies an org's entitlement.
func (c *Client) Entitlement(ctx context.Context, org string) (*Entitlement, error) {
	var env Envelope
	if err := c.Call(ctx, http.MethodGet, "/billing/v1/entitlements/"+org, nil, &env); err != nil {
		return nil, err
	}
	return Verify(env, c.ServerKey, c.ID, org, c.Now())
}
