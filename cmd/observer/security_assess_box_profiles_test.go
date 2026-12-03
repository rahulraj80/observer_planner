//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// orgListNode is a node whose organization allows only some hosts: a profile that
// names another is refused the way the node refuses it.
type orgListNode struct {
	allow []string
	mu    sync.Mutex
	saved map[string][]string
}

const orgListKey = "shk_test_org_list_key_0123456789"

func newOrgListNode(t *testing.T, allow ...string) (*orgListNode, *httptest.Server) {
	n := &orgListNode{allow: allow, saved: map[string][]string{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		js := func(code int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		n.mu.Lock()
		defer n.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/profiles":
			js(200, []map[string]any{})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/profiles/"):
			var in struct {
				Setup struct {
					Network *struct {
						Allow []string `json:"allow"`
					} `json:"network"`
				} `json:"setup"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			var hosts []string
			if in.Setup.Network != nil {
				hosts = in.Setup.Network.Allow
			}
			var refused []string
			for _, h := range hosts {
				if !slices.Contains(n.allow, h) {
					refused = append(refused, h)
				}
			}
			if len(refused) > 0 {
				js(400, map[string]string{"error": "network targets not allowed for this organisation: " + strings.Join(refused, ", "), "fix": "leave those hosts out; your organisation may allow " + strings.Join(n.allow, ", ")})
				return
			}
			n.saved[strings.TrimPrefix(r.URL.Path, "/v1/profiles/")] = hosts
			js(201, map[string]any{"name": strings.TrimPrefix(r.URL.Path, "/v1/profiles/")})
		default:
			js(404, map[string]string{"error": "not found"})
		}
	}))
	t.Cleanup(srv.Close)
	return n, srv
}

func offerProfilesAgainst(t *testing.T, srv *httptest.Server) []dashapi.BoxProfileResult {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(home+"/.observer", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SANDHOLD_URL", srv.URL)
	t.Setenv("SANDHOLD_API_KEY", orgListKey)
	w := &boxWire{ctx: context.Background(), cache: map[string]boxFactsEntry{}}
	res, err := w.offerProfiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestOfferProfilesLeavesOutTheHostsTheOrganizationDoesNotAllow(t *testing.T) {
	n, srv := newOrgListNode(t, "github.com", "pypi.org", "files.pythonhosted.org", "registry.npmjs.org")
	res := offerProfilesAgainst(t, srv)
	by := map[string]dashapi.BoxProfileResult{}
	for _, r := range res {
		by[r.Name] = r
	}
	if r := by["assess-scan"]; !r.Created || len(r.Left) != 0 || r.Problem != "" {
		t.Errorf("scan: %+v", r)
	}
	run := by["assess-run"]
	if !run.Created || run.Problem != "" || !slices.Contains(run.Left, "proxy.golang.org") || !slices.Contains(run.Left, "sum.golang.org") || slices.Contains(run.Left, "pypi.org") {
		t.Errorf("run: %+v", run)
	}
	fetch := by["assess-fetch"]
	if !fetch.Created || !slices.Equal(fetch.Left, []string{"gitlab.com", "bitbucket.org"}) {
		t.Errorf("fetch: %+v", fetch)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if got := n.saved["assess-fetch"]; !slices.Equal(got, []string{"github.com"}) {
		t.Errorf("the fetch profile was saved with %v", got)
	}
	for _, h := range n.saved["assess-run"] {
		if !slices.Contains(n.allow, h) {
			t.Errorf("the run profile names %s, which the list does not allow", h)
		}
	}
	lines := strings.Join(boxProfileLines(res), "\n")
	if !strings.Contains(lines, "assess-fetch: created without gitlab.com, bitbucket.org, which your organization's network list does not allow.") || !strings.Contains(lines, "assess-scan: created.") {
		t.Errorf("lines:\n%s", lines)
	}
}

func TestOfferProfilesReportsAProfileWhoseHostsAreAllRefused(t *testing.T) {
	_, srv := newOrgListNode(t, "example.com")
	res := offerProfilesAgainst(t, srv)
	for _, r := range res {
		switch r.Name {
		case "assess-scan":
			if !r.Created {
				t.Errorf("scan: %+v", r)
			}
		default:
			if r.Created || r.Problem == "" || !strings.Contains(r.Problem, "network targets not allowed") {
				t.Errorf("%s: %+v", r.Name, r)
			}
		}
	}
	if lines := boxProfileLines(res); !strings.Contains(strings.Join(lines, "\n"), "assess-run: could not be made.") {
		t.Errorf("lines: %v", lines)
	}
}

func TestOrgRefusedHostsReadsOnlyTheOrganizationsRefusal(t *testing.T) {
	ae := func(status int, msg string) error { return &sandhold.APIError{Status: status, Msg: msg} }
	if got := orgRefusedHosts(ae(400, "network targets not allowed for this organisation: a.example, *.b.example (to fix: x)")); !slices.Equal(got, []string{"a.example", "*.b.example"}) {
		t.Errorf("hosts: %v", got)
	}
	for name, err := range map[string]error{
		"nil":            nil,
		"a platform one": ae(400, "network targets blocked by the platform floor: 169.254.169.254"),
		"a plain error":  errors.New("network targets not allowed for this organisation: a.example"),
		"a server error": ae(500, "network targets not allowed for this organisation: a.example"),
		"junk hosts":     ae(400, "network targets not allowed for this organisation: bad host!, <x>"),
	} {
		if got := orgRefusedHosts(err); len(got) != 0 {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestBoxHeldAndRefusedWordsAreSentences(t *testing.T) {
	held := boxHeldWords([]byte(`{"code":"confirm_required","message":"x","pending":{"id":"pend-abc","expires_at":"2026-12-03T02:40:14Z"}}`))
	for _, want := range []string{"held for a person", "agent's shell", "Nothing started", "observer terminals confirm pend-abc", "2026-12-03T02:40:14Z"} {
		if !strings.Contains(held, want) {
			t.Errorf("held words lack %q: %s", want, held)
		}
	}
	if got := boxHeldWords([]byte("nonsense")); !strings.Contains(got, "held for a person") || !strings.Contains(got, "nonsense") {
		t.Errorf("an unreadable hold: %s", got)
	}
	if got := boxRefusedWords([]byte(`{"error":"that run was already started","code":"x"}`)); got != "that run was already started" {
		t.Errorf("refused: %s", got)
	}
	if got := boxRefusedWords([]byte(`plain text`)); got != "plain text" {
		t.Errorf("plain: %s", got)
	}
}
