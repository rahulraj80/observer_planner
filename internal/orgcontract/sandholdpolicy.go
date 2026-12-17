package orgcontract

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Org SANDHOLD POLICY rail (this fork, 2026-12-14): where an enrolled member
// reaches the org's SandHold node with the org's short-lived tokens. The org
// server delivers the node address (each joined node's public URL, exactly
// as the org joined it and as the STS issues tokens for it), the Agent
// Access token service's issuer and its token URL, signed for enrolled nodes
// (GET /api/agent/sandhold-policy), so "Connect through your org" works with
// no hand-written settings on the member's machine.
//
// WHY ITS OWN SMALL DOCUMENT: it is fleet-wide (every member of the org gets
// the same addresses, no subject bound), display-shaped (it tells the node
// where to connect; the node still proves use:sandbox at the STS on every
// token) and its version moves with the org's node joins and its STS
// settings, not with any other rail's content. It mirrors the display-policy
// rail (sbo-display-policy-v1): the TOFU-pinned org key, the org id and the
// version bound into the signed message, a monotonic version, a signature
// required, and a 404 that never clears what the node last verified.
//
// Nothing about this document is a credential. A forged or replayed address
// would still need a token the STS only mints for a member holding
// use:sandbox, audience-bound to a node the org joined, and DPoP-bound to
// the member's machine key.

// sandholdPolicySigningDomain domain-separates SandHold-policy signatures
// from every other Ed25519 use the same org key makes.
const sandholdPolicySigningDomain = "sbo-sandhold-policy-v1"

// SandholdPolicyPath is the node rail's route.
const SandholdPolicyPath = "/api/agent/sandhold-policy"

// Caps on a body, so a document cannot grow without bound.
const (
	sandholdPolicyMaxNodes = 32
	sandholdPolicyMaxURL   = 512
	sandholdPolicyMaxName  = 100
)

// SandholdPolicyNode is one SandHold node the org joined and members may
// reach.
type SandholdPolicyNode struct {
	// URL is the node's public base URL exactly as the org joined it: the
	// token audience the STS issues for.
	URL string `json:"url"`
	// Name is the admin's label for it (presentation only).
	Name string `json:"name,omitempty"`
	// Approved is true once the org server saw the node accept the org's
	// tokens; a pending join is listed after every approved one.
	Approved bool `json:"approved"`
}

// SandholdPolicyBody is the signed body.
type SandholdPolicyBody struct {
	// Nodes are the org's joined SandHold nodes, approved first. Empty
	// means the org offers no SandHold path (none joined, or Agent Access
	// off), and a node that held one forgets it.
	Nodes []SandholdPolicyNode `json:"nodes"`
	// Issuer is the org's Agent Access token service (its issuer URL).
	// Empty exactly when Nodes is empty.
	Issuer string `json:"issuer,omitempty"`
	// TokenURL is the token endpoint a member dials (the issuer's
	// /oauth2/token on the org's one public origin).
	TokenURL string `json:"token_url,omitempty"`
}

// SandholdPolicyDoc is the wire document of GET /api/agent/sandhold-policy.
type SandholdPolicyDoc struct {
	// OrgID names the org the document was signed for (bound into the
	// signature).
	OrgID string `json:"org_id"`
	// Version is monotonic per org: the org server moves it whenever the
	// body changes.
	Version int64 `json:"version"`
	// Body is the JSON-encoded [SandholdPolicyBody].
	Body string `json:"body"`
	// BodyHash is hex(SHA-256(Body)): integrity and the ETag, it
	// authorizes nothing.
	BodyHash string `json:"body_hash"`
	// Signature is base64(Ed25519 over [SandholdPolicySigningMessage]).
	Signature string `json:"signature"`
	// PublicKey is base64(Ed25519 public key): the org key the node pins
	// across rails.
	PublicKey string `json:"public_key"`
}

// SandholdPolicyETag is the entity tag of a document: its version and body
// hash, so a node holding exactly that document can be answered 304.
func SandholdPolicyETag(version int64, bodyHash string) string {
	return `"sbo-sandhold-` + strconv.FormatInt(version, 10) + "-" + bodyHash + `"`
}

// checkSandholdURL accepts an https base URL, or http on a loopback host.
func checkSandholdURL(field, raw string) error {
	if len(raw) > sandholdPolicyMaxURL {
		return fmt.Errorf("%s is longer than %d bytes", field, sandholdPolicyMaxURL)
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, "?#\x00\r\n") {
		return fmt.Errorf("%s %q is not an absolute URL without userinfo, query or fragment", field, raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		h := u.Hostname()
		if ip, perr := netip.ParseAddr(h); !strings.EqualFold(h, "localhost") && (perr != nil || !ip.Unmap().IsLoopback()) {
			return fmt.Errorf("%s %q uses http off this machine", field, raw)
		}
	default:
		return fmt.Errorf("%s %q must use https", field, raw)
	}
	return nil
}

// validateSandholdPolicyBody checks a body against the contract.
func validateSandholdPolicyBody(b SandholdPolicyBody) error {
	if len(b.Nodes) > sandholdPolicyMaxNodes {
		return fmt.Errorf("more than %d nodes", sandholdPolicyMaxNodes)
	}
	if len(b.Nodes) == 0 {
		if b.Issuer != "" || b.TokenURL != "" {
			return errors.New("a token service without a node")
		}
		return nil
	}
	if err := checkSandholdURL("issuer", b.Issuer); err != nil {
		return err
	}
	if b.TokenURL != "" {
		if err := checkSandholdURL("token_url", b.TokenURL); err != nil {
			return err
		}
	}
	seen := map[string]bool{}
	for i, n := range b.Nodes {
		if err := checkSandholdURL(fmt.Sprintf("nodes[%d].url", i), n.URL); err != nil {
			return err
		}
		k := strings.ToLower(n.URL)
		if seen[k] {
			return fmt.Errorf("nodes[%d].url %q is listed twice", i, n.URL)
		}
		seen[k] = true
		if len(n.Name) > sandholdPolicyMaxName || strings.ContainsFunc(n.Name, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("nodes[%d].name is too long or holds a control character", i)
		}
	}
	return nil
}

// EncodeSandholdPolicyBody returns the canonical body bytes after checking
// the body. Nodes keep the caller's order (the org server lists approved
// joins first); a nil list encodes as [].
func EncodeSandholdPolicyBody(b SandholdPolicyBody) (string, error) {
	if b.Nodes == nil {
		b.Nodes = []SandholdPolicyNode{}
	}
	if err := validateSandholdPolicyBody(b); err != nil {
		return "", fmt.Errorf("orgcontract.EncodeSandholdPolicyBody: %w", err)
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return "", fmt.Errorf("orgcontract.EncodeSandholdPolicyBody: %w", err)
	}
	return string(raw), nil
}

// DecodeSandholdPolicyBody parses and checks a VERIFIED body. A body that
// breaks the contract is refused (the node keeps what it last verified).
func DecodeSandholdPolicyBody(body string) (SandholdPolicyBody, error) {
	var b SandholdPolicyBody
	if err := json.Unmarshal([]byte(body), &b); err != nil {
		return SandholdPolicyBody{}, fmt.Errorf("orgcontract.DecodeSandholdPolicyBody: %w", err)
	}
	if err := validateSandholdPolicyBody(b); err != nil {
		return SandholdPolicyBody{}, fmt.Errorf("orgcontract.DecodeSandholdPolicyBody: %w", err)
	}
	return b, nil
}

// SandholdPolicySigningMessage returns the bytes signed over a document:
// SHA-256 over domain || 0x00 || orgID || 0x00 || decimal(version) || 0x00 ||
// body (the display-policy framing under this rail's own domain tag).
func SandholdPolicySigningMessage(orgID string, version int64, body string) []byte {
	h := sha256.New()
	h.Write([]byte(sandholdPolicySigningDomain))
	h.Write([]byte{0})
	h.Write([]byte(orgID))
	h.Write([]byte{0})
	h.Write([]byte(strconv.FormatInt(version, 10)))
	h.Write([]byte{0})
	h.Write([]byte(body))
	return h.Sum(nil)
}

// SignSandholdPolicy builds and signs the document. The org server's agent
// handler is the only production caller.
func SignSandholdPolicy(priv ed25519.PrivateKey, orgID string, version int64, body SandholdPolicyBody) (SandholdPolicyDoc, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return SandholdPolicyDoc{}, errors.New("orgcontract.SignSandholdPolicy: bad private key")
	}
	if version < 1 {
		return SandholdPolicyDoc{}, errors.New("orgcontract.SignSandholdPolicy: version must be at least 1")
	}
	encoded, err := EncodeSandholdPolicyBody(body)
	if err != nil {
		return SandholdPolicyDoc{}, err
	}
	sum := sha256.Sum256([]byte(encoded))
	pub, _ := priv.Public().(ed25519.PublicKey)
	return SandholdPolicyDoc{
		OrgID:     orgID,
		Version:   version,
		Body:      encoded,
		BodyHash:  hex.EncodeToString(sum[:]),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, SandholdPolicySigningMessage(orgID, version, encoded))),
		PublicKey: base64.StdEncoding.EncodeToString(pub),
	}, nil
}

// VerifySandholdPolicy checks doc against the node's own enrolment org and
// the pinned org key. Every refusal is an error; the caller keeps its last
// verified value on any error.
func VerifySandholdPolicy(doc SandholdPolicyDoc, expectOrgID, pinnedPubB64 string) error {
	if expectOrgID == "" || doc.OrgID != expectOrgID {
		return fmt.Errorf("orgcontract.VerifySandholdPolicy: document is for org %q, this node is enrolled with %q", doc.OrgID, expectOrgID)
	}
	if doc.Version < 1 {
		return errors.New("orgcontract.VerifySandholdPolicy: version must be at least 1")
	}
	pub, err := base64.StdEncoding.DecodeString(pinnedPubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return errors.New("orgcontract.VerifySandholdPolicy: bad public key")
	}
	if doc.Signature == "" {
		return errors.New("orgcontract.VerifySandholdPolicy: unsigned document")
	}
	sig, err := base64.StdEncoding.DecodeString(doc.Signature)
	if err != nil {
		return errors.New("orgcontract.VerifySandholdPolicy: bad signature encoding")
	}
	sum := sha256.Sum256([]byte(doc.Body))
	if hex.EncodeToString(sum[:]) != doc.BodyHash {
		return errors.New("orgcontract.VerifySandholdPolicy: body hash mismatch")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), SandholdPolicySigningMessage(doc.OrgID, doc.Version, doc.Body), sig) {
		return errors.New("orgcontract.VerifySandholdPolicy: signature invalid (it must cover this rail's domain tag, this org AND this version)")
	}
	return nil
}
