package orgcontract

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func sandholdBody() SandholdPolicyBody {
	return SandholdPolicyBody{
		Nodes:    []SandholdPolicyNode{{URL: "https://sandhold.acme.example:48000", Name: "Team node", Approved: true}},
		Issuer:   "https://org.acme.example",
		TokenURL: "https://org.acme.example/oauth2/token",
	}
}

// TestSandholdPolicySignVerify pins the rail's signature rules: a document
// verifies for its own org under the signing key, and every tamper (another
// org, another version, another body, the display rail's domain, a missing
// signature, another key) is refused.
func TestSandholdPolicySignVerify(t *testing.T) {
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	otherPub, _, _ := ed25519.GenerateKey(rand.Reader)
	pin := base64.StdEncoding.EncodeToString(pub)
	doc, err := SignSandholdPolicy(priv, "org-a", 3, sandholdBody())
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifySandholdPolicy(doc, "org-a", pin); err != nil {
		t.Fatalf("genuine document refused: %v", err)
	}
	displaySigned := doc
	displaySigned.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(priv, DisplayPolicySigningMessage("org-a", 3, doc.Body)))
	tests := []struct {
		name   string
		mutate func(d *SandholdPolicyDoc)
		org    string
		pin    string
	}{
		{name: "other org", mutate: func(d *SandholdPolicyDoc) {}, org: "org-b", pin: pin},
		{name: "org id rewritten", mutate: func(d *SandholdPolicyDoc) { d.OrgID = "org-b" }, org: "org-b", pin: pin},
		{name: "version inflated", mutate: func(d *SandholdPolicyDoc) { d.Version = 99 }, org: "org-a", pin: pin},
		{name: "version zero", mutate: func(d *SandholdPolicyDoc) { d.Version = 0 }, org: "org-a", pin: pin},
		{name: "body swapped", mutate: func(d *SandholdPolicyDoc) { d.Body = strings.Replace(d.Body, "acme", "evil", 1) }, org: "org-a", pin: pin},
		{name: "body and hash swapped", mutate: func(d *SandholdPolicyDoc) {
			other, _ := SignSandholdPolicy(priv, "org-a", 3, SandholdPolicyBody{})
			d.Body, d.BodyHash = other.Body, other.BodyHash
		}, org: "org-a", pin: pin},
		{name: "unsigned", mutate: func(d *SandholdPolicyDoc) { d.Signature = "" }, org: "org-a", pin: pin},
		{name: "display rail signature", mutate: func(d *SandholdPolicyDoc) { *d = displaySigned }, org: "org-a", pin: pin},
		{name: "other key pinned", mutate: func(d *SandholdPolicyDoc) {}, org: "org-a", pin: base64.StdEncoding.EncodeToString(otherPub)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := doc
			tc.mutate(&d)
			if err := VerifySandholdPolicy(d, tc.org, tc.pin); err == nil {
				t.Fatal("tampered document verified")
			}
		})
	}
}

// TestSandholdPolicyBodyContract pins what a body may carry.
func TestSandholdPolicyBodyContract(t *testing.T) {
	many := SandholdPolicyBody{Issuer: "https://org.example"}
	for i := 0; i <= sandholdPolicyMaxNodes; i++ {
		many.Nodes = append(many.Nodes, SandholdPolicyNode{URL: "https://n" + strings.Repeat("x", i) + ".example"})
	}
	tests := []struct {
		name string
		body SandholdPolicyBody
		ok   bool
	}{
		{name: "one node", body: sandholdBody(), ok: true},
		{name: "empty", body: SandholdPolicyBody{}, ok: true},
		{name: "loopback http node", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "http://127.0.0.1:18100"}}, Issuer: "http://localhost:8453"}, ok: true},
		{name: "issuer without node", body: SandholdPolicyBody{Issuer: "https://org.example"}},
		{name: "node without issuer", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://n.example"}}}},
		{name: "http off this machine", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "http://n.example"}}, Issuer: "https://org.example"}},
		{name: "query in url", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://n.example/?a=b"}}, Issuer: "https://org.example"}},
		{name: "userinfo", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://u:p@n.example"}}, Issuer: "https://org.example"}},
		{name: "duplicate", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://n.example"}, {URL: "https://N.example"}}, Issuer: "https://org.example"}},
		{name: "control char name", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://n.example", Name: "a\nb"}}, Issuer: "https://org.example"}},
		{name: "bad token url", body: SandholdPolicyBody{Nodes: []SandholdPolicyNode{{URL: "https://n.example"}}, Issuer: "https://org.example", TokenURL: "ftp://x"}},
		{name: "too many nodes", body: many},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := EncodeSandholdPolicyBody(tc.body)
			if (err == nil) != tc.ok {
				t.Fatalf("encode err %v, want ok=%v", err, tc.ok)
			}
			if !tc.ok {
				return
			}
			got, err := DecodeSandholdPolicyBody(enc)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Nodes) != len(tc.body.Nodes) || got.Issuer != tc.body.Issuer {
				t.Fatalf("round trip %+v", got)
			}
		})
	}
	if enc, _ := EncodeSandholdPolicyBody(SandholdPolicyBody{}); enc != `{"nodes":[]}` {
		t.Fatalf("empty body encodes as %s", enc)
	}
	if _, err := DecodeSandholdPolicyBody(`{"nodes":[{"url":"http://evil.example"}],"issuer":"https://o.example"}`); err == nil {
		t.Fatal("a verified body that breaks the contract must still be refused")
	}
}
