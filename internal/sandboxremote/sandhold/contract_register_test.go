package sandhold

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The one-step sign-up (C1) against SandHold's own contract files
// (contract/customer/device-register-*.json, written by the node's real
// handlers).

func TestContractDeviceRegisterInfo(t *testing.T) {
	c := contractNode(t, loadVector(t, "device-register-info"))
	info, err := c.RegisterInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !info.Open || info.Terms.Version != "<day>-draft" || info.DPA.Version != "<day>-draft" {
		t.Fatalf("info = %+v", info)
	}
	if info.Terms.URL != "https://node.example:48000/legal/terms" || info.DPA.URL != "https://node.example:48000/legal/dpa" {
		t.Fatalf("legal = %+v %+v", info.Terms, info.DPA)
	}
	if info.Offer == nil || info.Offer.Starter == nil || info.Offer.Starter.CreditUSD != 10 || info.Offer.Line() == "" {
		t.Fatalf("offer = %+v", info.Offer)
	}
	if a := info.Accept(); a.Terms != info.Terms.Version || a.DPA != info.DPA.Version {
		t.Fatalf("accept = %+v", a)
	}
}

func TestContractDeviceRegisterCreatedAndKnown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		created bool
	}{{"device-register-created", true}, {"device-register-known", false}} {
		t.Run(tc.name, func(t *testing.T) {
			c := contractNode(t, loadVector(t, tc.name))
			k, _ := NewDeviceKey(nil)
			reg, err := c.Register(context.Background(), k, "Observer on laptop", Accept{Terms: "<day>-draft", DPA: "<day>-draft"}, time.Now(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if reg.Created != tc.created || reg.Key != "<api-key>" || reg.KeyID != "<key-id>" || reg.Org != "<org-id>" || reg.User != "<user-id>" {
				t.Fatalf("registration = %+v", reg)
			}
			if !reg.ExpiresAt.Equal(time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)) {
				t.Fatalf("expires = %v", reg.ExpiresAt)
			}
			if reg.Offer == nil || reg.Offer.Starter == nil {
				t.Fatalf("offer = %+v", reg.Offer)
			}
		})
	}
}

func TestContractDeviceRegisterRefusals(t *testing.T) {
	for _, tc := range []struct{ file, code string }{
		{"device-register-bad-signature", RegisterInvalidSignature},
		{"device-register-stale", RegisterStale},
		{"device-register-replayed", RegisterReplayed},
		{"device-register-terms-changed", RegisterTermsChanged},
		{"device-register-limit", RegisterSignupLimit},
	} {
		t.Run(tc.file, func(t *testing.T) {
			c := contractNode(t, loadVector(t, tc.file))
			k, _ := NewDeviceKey(nil)
			_, err := c.Register(context.Background(), k, "Observer on laptop", Accept{Terms: "<day>", DPA: "<day>-draft"}, time.Now(), nil)
			var re *RegisterError
			if !errors.As(err, &re) {
				t.Fatalf("err = %v (%T)", err, err)
			}
			if re.Code != tc.code || re.Msg == "" || re.Fix == "" || re.Detail == "" {
				t.Fatalf("refusal = %+v", re)
			}
			// The node's fix speaks to the tool ("sign the request's
			// lines"); the person reads Observer's.
			if strings.Contains(re.Fix, "sign the request") || strings.Contains(re.Fix, "Retry-After") || strings.Contains(re.Fix, `"accept"`) {
				t.Fatalf("fix shows the node's tool-facing words: %q", re.Fix)
			}
		})
	}
}

func TestContractDeviceRegisterSigning(t *testing.T) {
	b, err := os.ReadFile(filepath.Join(contractDir, "device-register-signing.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Request struct {
			Accept    Accept `json:"accept"`
			ClientID  string `json:"client_id"`
			Nonce     string `json:"nonce"`
			PublicKey string `json:"public_key"`
			Signature string `json:"signature"`
			Timestamp string `json:"timestamp"`
		} `json:"request"`
		Signs string `json:"signs"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	// The test key: its Ed25519 seed is the bytes 65..96.
	seed := make([]byte, 32)
	for i := range seed {
		seed[i] = byte(65 + i)
	}
	k, err := NewDeviceKey(bytes.NewReader(seed))
	if err != nil {
		t.Fatal(err)
	}
	if k.PublicKey() != v.Request.PublicKey {
		t.Fatalf("public key = %s, contract %s", k.PublicKey(), v.Request.PublicKey)
	}
	at, err := time.Parse(time.RFC3339, v.Request.Timestamp)
	if err != nil {
		t.Fatal(err)
	}
	const node = "https://node.example:48000"
	if got := string(RegisterMessage(node+"/", v.Request.Timestamp, v.Request.Nonce, v.Request.PublicKey, v.Request.Accept)); got != v.Signs {
		t.Fatalf("signed text = %q, contract %q", got, v.Signs)
	}
	body := signRegisterWith(node, k, v.Request.ClientID, v.Request.Accept, at, v.Request.Nonce)
	if body.Signature != v.Request.Signature || body.Timestamp != v.Request.Timestamp {
		t.Fatalf("signature = %s at %s, contract %s at %s", body.Signature, body.Timestamp, v.Request.Signature, v.Request.Timestamp)
	}
	if n, err := base64.RawURLEncoding.DecodeString(v.Request.Nonce); err != nil || len(n) < 16 {
		t.Fatalf("contract nonce %q: %v", v.Request.Nonce, err)
	}
}
