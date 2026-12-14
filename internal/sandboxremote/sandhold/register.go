package sandhold

import (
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
	"strings"
	"time"
)

// register.go is the tool side of the node's device register (SandHold
// contract C1, 2026-12-14: one click from a fresh Observer to the default
// node, no browser, no passkey). The machine holds an Ed25519 device key,
// one per node; it signs a register request with it, and the node answers
// with an API key: for a key it has not seen, a new personal account on
// the Starter grant (the person's click accepted the node's Terms and DPA,
// whose versions the request names); for a key it knows, a new API key for
// that same account, which is how a kept key that expired is renewed
// without the person.
//
//   - GET  /v1/device/register: is it open, the legal versions, the offer.
//   - POST /v1/device/register: the signed request; 201 created, 200 known.
//
// A node older than C1 answers 404 to both (ErrNoDeviceRegister): the
// caller falls back to the browser sign-in (signin.go).

// RegisterPath is the device register's address on a node.
const RegisterPath = "/v1/device/register"

// RegisterDomain is the first line of the signed message.
const RegisterDomain = "sandhold-device-register-v1"

// ErrNoDeviceRegister: the node has no device register (it predates it).
var ErrNoDeviceRegister = errors.New("this node has no one-step sign-up")

// LegalDoc is one legal text a register accepts: its version and address.
type LegalDoc struct {
	Version string `json:"version"`
	URL     string `json:"url"`
}

// RegisterInfo is GET /v1/device/register.
type RegisterInfo struct {
	// Open: the node takes new device accounts; Reason says why not.
	Open    bool         `json:"open"`
	Reason  string       `json:"reason,omitempty"`
	Terms   LegalDoc     `json:"terms"`
	DPA     LegalDoc     `json:"dpa"`
	Privacy LegalDoc     `json:"privacy"`
	Offer   *PublicOffer `json:"offer,omitempty"`
}

// Accept is the legal versions a register accepts (the ones the person was
// shown).
type Accept struct {
	Terms string `json:"terms"`
	DPA   string `json:"dpa"`
}

// Accept is the versions this info names.
func (i *RegisterInfo) Accept() Accept {
	if i == nil {
		return Accept{}
	}
	return Accept{Terms: i.Terms.Version, DPA: i.DPA.Version}
}

// RegisterInfo reads the node's device register facts (no credential):
// ErrNoDeviceRegister on a node without it.
func (c *Client) RegisterInfo(ctx context.Context) (*RegisterInfo, error) {
	cc := *c
	cc.Key, cc.Auth = "", nil
	var out RegisterInfo
	err := cc.Do(ctx, http.MethodGet, RegisterPath, nil, &out)
	var ae *APIError
	if errors.As(err, &ae) && ae.Status == http.StatusNotFound {
		return nil, ErrNoDeviceRegister
	}
	if err != nil {
		return nil, err
	}
	out.Reason = PlainLine(out.Reason)
	for _, d := range []*LegalDoc{&out.Terms, &out.DPA, &out.Privacy} {
		d.Version, d.URL = PlainLine(d.Version), PlainLine(d.URL)
	}
	if out.Offer != nil {
		out.Offer.Expect = PlainLine(out.Offer.Expect)
		plainGrant(out.Offer.Starter)
		plainGrant(out.Offer.Verified)
	}
	if out.Terms.Version == "" || out.DPA.Version == "" {
		return nil, fmt.Errorf("%s answered the device register without its Terms and DPA versions", c.URL)
	}
	return &out, nil
}

// DeviceKey is this machine's Ed25519 key for one node. It never prints its
// private half: String, GoString and every fmt verb name its public id.
type DeviceKey struct {
	priv ed25519.PrivateKey
}

// NewDeviceKey makes a new key from r (nil: crypto/rand).
func NewDeviceKey(r io.Reader) (DeviceKey, error) {
	if r == nil {
		r = rand.Reader
	}
	_, priv, err := ed25519.GenerateKey(r)
	if err != nil {
		return DeviceKey{}, fmt.Errorf("sandhold: make a device key: %w", err)
	}
	return DeviceKey{priv: priv}, nil
}

// Valid reports a usable key.
func (k DeviceKey) Valid() bool { return len(k.priv) == ed25519.PrivateKeySize }

// PublicKey is the raw public key, base64url without padding (the wire
// form).
func (k DeviceKey) PublicKey() string {
	if !k.Valid() {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(k.priv.Public().(ed25519.PublicKey))
}

// ID is the key's identity as the node keeps it: hex sha256 of the raw
// public key. Not a secret.
func (k DeviceKey) ID() string {
	if !k.Valid() {
		return ""
	}
	h := sha256.Sum256(k.priv.Public().(ed25519.PublicKey))
	return hex.EncodeToString(h[:])
}

// String names the key by its public id.
func (k DeviceKey) String() string {
	id := k.ID()
	if len(id) > 12 {
		id = id[:12]
	}
	return "sandhold device key " + id
}

// GoString is String.
func (k DeviceKey) GoString() string { return k.String() }

// Format prints String for every verb.
func (k DeviceKey) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(k.String())) }

// DeviceRecord is a device key as it is kept (in the keystore, beside the
// API key): the node it is for, the key, and the legal versions the person
// accepted when it first registered (a renewal sends those).
type DeviceRecord struct {
	URL      string
	Key      DeviceKey
	Accepted Accept
	Created  time.Time
}

// String names the record without its key.
func (r DeviceRecord) String() string { return "sandhold device key for " + r.URL }

// GoString is String.
func (r DeviceRecord) GoString() string { return r.String() }

// Format prints String for every verb.
func (r DeviceRecord) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(r.String())) }

type storedDevice struct {
	Version  int       `json:"version"`
	URL      string    `json:"url"`
	Seed     string    `json:"seed"`
	Accepted Accept    `json:"accepted"`
	Created  time.Time `json:"created"`
}

// EncodeDevice is the keystore value of a device record.
func EncodeDevice(r DeviceRecord) ([]byte, error) {
	if r.URL == "" || !r.Key.Valid() {
		return nil, errors.New("sandhold: a device record needs a node and a key")
	}
	return json.Marshal(storedDevice{Version: 1, URL: r.URL, Seed: base64.RawURLEncoding.EncodeToString(r.Key.priv.Seed()), Accepted: r.Accepted, Created: r.Created.UTC()})
}

// DecodeDevice parses a keystore value; it never echoes the value.
func DecodeDevice(b []byte) (DeviceRecord, error) {
	var s storedDevice
	bad := errors.New("sandhold: the saved device key does not parse")
	if err := json.Unmarshal(b, &s); err != nil || s.Version != 1 || s.URL == "" {
		return DeviceRecord{}, bad
	}
	seed, err := base64.RawURLEncoding.DecodeString(s.Seed)
	if err != nil || len(seed) != ed25519.SeedSize {
		return DeviceRecord{}, bad
	}
	return DeviceRecord{URL: s.URL, Key: DeviceKey{priv: ed25519.NewKeyFromSeed(seed)}, Accepted: s.Accepted, Created: s.Created}, nil
}

// DeviceRecordName is the keystore record of the device key for node: one
// per node, under the same service as the API key.
func DeviceRecordName(node string) string {
	h := sha256.Sum256([]byte(node))
	return "device:" + hex.EncodeToString(h[:8])
}

// RegisterMessage is what a register request signs: the lines joined by
// "\n" (C1): the domain, the node's address (no trailing slash), the
// timestamp, the nonce, the public key, the Terms and the DPA versions.
func RegisterMessage(node, timestamp, nonce, publicKey string, accept Accept) []byte {
	return []byte(strings.Join([]string{RegisterDomain, strings.TrimRight(node, "/"), timestamp, nonce, publicKey, accept.Terms, accept.DPA}, "\n"))
}

// registerBody is the POST body.
type registerBody struct {
	ClientID  string `json:"client_id"`
	PublicKey string `json:"public_key"`
	Timestamp string `json:"timestamp"`
	Nonce     string `json:"nonce"`
	Accept    Accept `json:"accept"`
	Signature string `json:"signature"`
}

// SignRegister builds the signed body for node at now, the nonce from r
// (nil: crypto/rand). Pure but for the random nonce.
func SignRegister(node string, key DeviceKey, clientID string, accept Accept, now time.Time, r io.Reader) (registerBody, error) {
	if !key.Valid() {
		return registerBody{}, errors.New("sandhold: no device key")
	}
	if r == nil {
		r = rand.Reader
	}
	nb := make([]byte, 16)
	if _, err := io.ReadFull(r, nb); err != nil {
		return registerBody{}, fmt.Errorf("sandhold: a nonce: %w", err)
	}
	return signRegisterWith(node, key, clientID, accept, now, base64.RawURLEncoding.EncodeToString(nb)), nil
}

// signRegisterWith is SignRegister with the nonce given (the contract's
// fixed-time signing case checks it).
func signRegisterWith(node string, key DeviceKey, clientID string, accept Accept, now time.Time, nonce string) registerBody {
	b := registerBody{
		ClientID: clientID, PublicKey: key.PublicKey(),
		Timestamp: now.UTC().Format(time.RFC3339), Nonce: nonce,
		Accept: accept,
	}
	sig := ed25519.Sign(key.priv, RegisterMessage(node, b.Timestamp, b.Nonce, b.PublicKey, accept))
	b.Signature = base64.RawURLEncoding.EncodeToString(sig)
	return b
}

// Registration is what a register gave: the key (as a Grant, like the
// browser sign-in's), whether the node made a new account, and the offer.
type Registration struct {
	Grant
	Created bool
	Offer   *PublicOffer
}

type registerReply struct {
	APIKey    string       `json:"api_key"`
	KeyID     string       `json:"key_id"`
	Org       string       `json:"org"`
	User      string       `json:"user"`
	ExpiresAt time.Time    `json:"expires_at"`
	Created   bool         `json:"created"`
	Offer     *PublicOffer `json:"offer,omitempty"`
}

// Register sends one signed register request. A refusal comes back as a
// *RegisterError (its row of registerRefusals), a node without the register
// as ErrNoDeviceRegister.
func (c *Client) Register(ctx context.Context, key DeviceKey, clientID string, accept Accept, now time.Time, r io.Reader) (Registration, error) {
	body, err := SignRegister(c.URL, key, clientID, accept, now, r)
	if err != nil {
		return Registration{}, err
	}
	cc := *c
	cc.Key, cc.Auth = "", nil // the register takes no credential: the signature is it
	var out registerReply
	if err := cc.Do(ctx, http.MethodPost, RegisterPath, body, &out); err != nil {
		return Registration{}, registerError(err)
	}
	if out.APIKey == "" {
		return Registration{}, fmt.Errorf("%s answered the device register without a key", c.URL)
	}
	if out.Offer != nil {
		out.Offer.Expect = PlainLine(out.Offer.Expect)
		plainGrant(out.Offer.Starter)
		plainGrant(out.Offer.Verified)
	}
	return Registration{
		Grant:   Grant{Key: out.APIKey, KeyID: PlainLine(out.KeyID), Org: PlainLine(out.Org), User: PlainLine(out.User), ExpiresAt: out.ExpiresAt},
		Created: out.Created, Offer: out.Offer,
	}, nil
}

// RegisterError is a node's refusal of a register: its code, the sentence
// for the person, what fixes it, how long to wait (signup_limit,
// slow_down), and the node's own words (Detail), which C1 addresses to the
// tool rather than the person, so a known code shows Observer's sentence
// and fix and keeps the node's words beside them.
type RegisterError struct {
	Code       string
	Msg        string
	Fix        string
	Detail     string
	RetryAfter time.Duration
}

func (e *RegisterError) Error() string {
	if e.Fix != "" {
		return e.Msg + " (to fix: " + e.Fix + ")"
	}
	return e.Msg
}

// The register's refusal codes (C1).
const (
	RegisterInvalidRequest   = "invalid_request"
	RegisterInvalidSignature = "invalid_signature"
	RegisterStale            = "stale_request"
	RegisterReplayed         = "replayed"
	RegisterTermsChanged     = "terms_changed"
	RegisterSignupClosed     = "signup_closed"
	RegisterSignupLimit      = "signup_limit"
	RegisterAccessDenied     = "access_denied"
	RegisterSlowDown         = "slow_down"
)

// registerRefusal is one row: the code, Observer's sentence and its fix
// (a Retry-After the node sends replaces the fix with the wait).
type registerRefusal struct {
	code, msg, fix string
}

// registerRefusals is the table, one row per C1 code.
var registerRefusals = []registerRefusal{
	{RegisterInvalidRequest, "The node did not accept the sign-up request.", "Update Observer, or connect with the browser sign-in instead."},
	{RegisterInvalidSignature, "The node could not check this machine's signature.", "Update Observer, or connect with the browser sign-in instead."},
	{RegisterStale, "The node says this machine's clock is off by more than five minutes.", "Set this machine's clock right, then try again."},
	{RegisterReplayed, "The node saw this same request already.", "Try again."},
	{RegisterTermsChanged, "SandHold's Terms or DPA changed since they were shown.", "Look at them again and press the button once more."},
	{RegisterSignupClosed, "This SandHold node is not taking new accounts right now.", "Try again later, or ask the node's operator."},
	{RegisterSignupLimit, "This SandHold node has had too many new accounts from your network today.", "Try again later."},
	{RegisterAccessDenied, "The node refused this machine's account (it may be blocked).", "Ask the node's operator."},
	{RegisterSlowDown, "The node asks this machine to slow down.", "Wait a minute, then try again."},
}

// RegisterRefusalCodes are the codes the table covers (tests pin them to
// C1).
func RegisterRefusalCodes() []string {
	out := make([]string, 0, len(registerRefusals))
	for _, r := range registerRefusals {
		out = append(out, r.code)
	}
	return out
}

// registerError reads a node's refusal into a *RegisterError; a 404 is
// ErrNoDeviceRegister, and anything that is not a refusal is returned as it
// is.
func registerError(err error) error {
	var ae *APIError
	code := ""
	var oe *OAuthError
	switch {
	case errors.As(err, &oe) && oe.APIError != nil:
		ae, code = oe.APIError, oe.Code
	case errors.As(err, &ae):
		code = ae.Code
	default:
		return err
	}
	if ae.Status == http.StatusNotFound {
		return ErrNoDeviceRegister
	}
	re := &RegisterError{Code: PlainLine(code), Msg: PlainLine(ae.Msg), Fix: PlainLine(ae.Fix), RetryAfter: ae.RetryAfter}
	for _, row := range registerRefusals {
		if row.code != code {
			continue
		}
		if re.Msg != code {
			re.Detail = re.Msg
		}
		re.Msg, re.Fix = row.msg, row.fix
		break
	}
	if re.RetryAfter > 0 {
		re.Fix = fmt.Sprintf("Try again in %d minutes.", max(1, int((re.RetryAfter+time.Minute-1)/time.Minute)))
	}
	if re.Msg == "" {
		re.Msg = "the node answered " + http.StatusText(ae.Status)
	}
	return re
}
