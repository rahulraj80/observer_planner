package orgclient

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/orgcontract"
)

// sandholdPolicyServer serves GET /api/agent/sandhold-policy with a scripted
// answer, and records the If-None-Match each fetch sent.
type sandholdPolicyServer struct {
	srv     *httptest.Server
	status  int
	doc     orgcontract.SandholdPolicyDoc
	raw     string
	gotETag string
}

func newSandholdPolicyServer(t *testing.T) *sandholdPolicyServer {
	t.Helper()
	ss := &sandholdPolicyServer{status: http.StatusNotFound}
	ss.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != orgcontract.SandholdPolicyPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		ss.gotETag = r.Header.Get("If-None-Match")
		switch {
		case ss.raw != "":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(ss.raw))
		case ss.status == http.StatusNotModified:
			w.WriteHeader(http.StatusNotModified)
		case ss.status != http.StatusOK:
			writeTestJSON(w, ss.status, map[string]string{"error": "scripted"})
		default:
			w.Header().Set("ETag", orgcontract.SandholdPolicyETag(ss.doc.Version, ss.doc.BodyHash))
			writeTestJSON(w, http.StatusOK, ss.doc)
		}
	}))
	t.Cleanup(ss.srv.Close)
	return ss
}

func sandholdTestBody(node string) orgcontract.SandholdPolicyBody {
	if node == "" {
		return orgcontract.SandholdPolicyBody{}
	}
	return orgcontract.SandholdPolicyBody{
		Nodes:    []orgcontract.SandholdPolicyNode{{URL: node, Name: "Team", Approved: true}},
		Issuer:   "https://org.example",
		TokenURL: "https://org.example/oauth2/token",
	}
}

func mustSignSandhold(t *testing.T, priv ed25519.PrivateKey, org string, version int64, node string) orgcontract.SandholdPolicyDoc {
	t.Helper()
	d, err := orgcontract.SignSandholdPolicy(priv, org, version, sandholdTestBody(node))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestFetchOrgSandholdPolicy walks the rail's ladder against ONE node: each
// step scripts the server, fetches once, and asserts what the node now holds
// (the node URL ResolveOrgSandhold hands the SandHold card) and what it
// sent. A 404, 304, 401, 5xx, page, unsigned, foreign-org, foreign-key,
// replayed or contract-breaking document NEVER clears or changes the last
// verified settings; the version is monotonic; and only a SIGNED empty body
// takes the org's node away.
func TestFetchOrgSandholdPolicy(t *testing.T) {
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	_, otherPriv, _ := ed25519.GenerateKey(rand.Reader)
	ss := newSandholdPolicyServer(t)
	c, s, _ := enrolledClient(t, ss.srv.URL)

	const nodeA, nodeB = "https://a.sandhold.example", "https://b.sandhold.example"
	v1 := mustSignSandhold(t, priv, "org-1", 1, nodeA)
	inflated := v1
	inflated.Version = 50
	unsigned := mustSignSandhold(t, priv, "org-1", 2, nodeB)
	unsigned.Signature = ""
	// A body the org key signed but that breaks the contract (http to a
	// remote node) is refused after the signature holds.
	bad := signRaw(t, priv, "org-1", 2, `{"nodes":[{"url":"http://evil.example","approved":true}],"issuer":"https://org.example"}`)

	steps := []struct {
		name        string
		status      int
		doc         orgcontract.SandholdPolicyDoc
		raw         string
		wantChanged bool
		wantErr     bool
		wantNode    string // "" = no org path offered
		wantVersion int64  // 0 = nothing cached
		wantETag    bool   // the fetch sent the cached document's ETag
	}{
		{name: "older server (404), nothing cached", status: 404},
		{name: "signed v1 is cached", status: 200, doc: v1, wantChanged: true, wantNode: nodeA, wantVersion: 1},
		{name: "304 for the held document keeps it", status: 304, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "same version again is a no-op", status: 200, doc: v1, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "404 keeps the last verified settings", status: 404, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "401 keeps them", status: 401, wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "5xx keeps them", status: 503, wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "an older server's page keeps them, no error", raw: "<html>", wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "unsigned refused", status: 200, doc: unsigned, wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "another org's document refused", status: 200, doc: mustSignSandhold(t, priv, "org-2", 2, nodeB), wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "a key that is not the org's refused", status: 200, doc: mustSignSandhold(t, otherPriv, "org-1", 2, nodeB), wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "v1 replayed at an inflated version refused", status: 200, doc: inflated, wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "a signed body that breaks the contract refused", status: 200, doc: bad, wantErr: true, wantNode: nodeA, wantVersion: 1, wantETag: true},
		{name: "signed v2 moves to node B", status: 200, doc: mustSignSandhold(t, priv, "org-1", 2, nodeB), wantChanged: true, wantNode: nodeB, wantVersion: 2, wantETag: true},
		{name: "an older genuine document is not re-applied", status: 200, doc: v1, wantNode: nodeB, wantVersion: 2, wantETag: true},
		{name: "a signed empty v3 takes the org path away", status: 200, doc: mustSignSandhold(t, priv, "org-1", 3, ""), wantChanged: true, wantVersion: 3, wantETag: true},
	}
	for _, st := range steps {
		ss.status, ss.doc, ss.raw = st.status, st.doc, st.raw
		changed, err := c.FetchOrgSandholdPolicy(ctx)
		if (err != nil) != st.wantErr {
			t.Fatalf("%s: err = %v, wantErr %v", st.name, err, st.wantErr)
		}
		if changed != st.wantChanged {
			t.Errorf("%s: changed = %v, want %v", st.name, changed, st.wantChanged)
		}
		if (ss.gotETag != "") != st.wantETag {
			t.Errorf("%s: sent If-None-Match %q, want sent=%v", st.name, ss.gotETag, st.wantETag)
		}
		row, ok, err := s.GetOrgSandholdPolicy(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if gotV := map[bool]int64{true: row.Version}[ok]; gotV != st.wantVersion {
			t.Errorf("%s: cached version %d, want %d", st.name, gotV, st.wantVersion)
		}
		d, has, err := s.ResolveOrgSandhold(ctx, "org-1")
		if err != nil {
			t.Fatal(err)
		}
		if got := map[bool]string{true: d.NodeURL}[has]; got != st.wantNode {
			t.Errorf("%s: org node %q, want %q", st.name, got, st.wantNode)
		}
		if has && (d.Issuer != "https://org.example" || d.TokenURL != "https://org.example/oauth2/token") {
			t.Errorf("%s: token service %+v", st.name, d)
		}
	}
	// A departed org's row never offers its node.
	if _, has, _ := s.ResolveOrgSandhold(ctx, "org-2"); has {
		t.Fatal("another org's enrolment resolved this org's node")
	}
}

// signRaw signs an arbitrary body string (a body the encoder would refuse).
func signRaw(t *testing.T, priv ed25519.PrivateKey, org string, version int64, body string) orgcontract.SandholdPolicyDoc {
	t.Helper()
	good, err := orgcontract.SignSandholdPolicy(priv, org, version, orgcontract.SandholdPolicyBody{})
	if err != nil {
		t.Fatal(err)
	}
	return reSignSandhold(priv, good, body)
}

// TestSandholdPolicyClearedOnUnenrol: leaving the org drops its SandHold
// settings.
func TestSandholdPolicyClearedOnUnenrol(t *testing.T) {
	ctx := context.Background()
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	ss := newSandholdPolicyServer(t)
	c, s, _ := enrolledClient(t, ss.srv.URL)
	ss.status, ss.doc = 200, mustSignSandhold(t, priv, "org-1", 1, "https://a.sandhold.example")
	if _, err := c.FetchOrgSandholdPolicy(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteEnrolment(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.GetOrgSandholdPolicy(ctx); ok {
		t.Fatal("sandhold policy survived unenrolment")
	}
}
