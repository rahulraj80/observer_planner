package orgclient

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"

	"github.com/marmutapp/superbased-observer/internal/orgcontract"
)

// reSignSandhold returns doc with body replaced and genuinely signed over it.
func reSignSandhold(priv ed25519.PrivateKey, doc orgcontract.SandholdPolicyDoc, body string) orgcontract.SandholdPolicyDoc {
	sum := sha256.Sum256([]byte(body))
	doc.Body, doc.BodyHash = body, hex.EncodeToString(sum[:])
	doc.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, orgcontract.SandholdPolicySigningMessage(doc.OrgID, doc.Version, body)))
	return doc
}
