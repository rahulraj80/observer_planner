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

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// orgListNode is a node whose organization allows only some hosts: a profile that
// names another is refused the way the node refuses it.
type orgListNode struct {
	allow []string
	mu    sync.Mutex
	saved map[string][]string
	// existing are profiles already on the node (name to its own hosts); ifMatch the
	// If-Match each save sent.
	existing map[string][]string
	ifMatch  map[string]string
}

const orgListKey = "shk_test_org_list_key_0123456789"

func newOrgListNode(t *testing.T, allow ...string) (*orgListNode, *httptest.Server) {
	n := &orgListNode{allow: allow, saved: map[string][]string{}, existing: map[string][]string{}, ifMatch: map[string]string{}}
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
			list := []map[string]any{}
			for name, hosts := range n.existing {
				list = append(list, map[string]any{
					"name": name, "about": "mine", "mine": true, "version": 3, "etag": `"3"`,
					"setup": map[string]any{"isolation": "vault", "network": map[string]any{"allow": hosts}, "packages": []string{"git"}},
				})
			}
			js(200, list)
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
			n.ifMatch[strings.TrimPrefix(r.URL.Path, "/v1/profiles/")] = r.Header.Get("If-Match")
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
	return offerProfilesWith(t, srv, config.Config{})
}

func offerProfilesWith(t *testing.T, srv *httptest.Server, cfg config.Config) []dashapi.BoxProfileResult {
	t.Helper()
	home := t.TempDir()
	if err := os.MkdirAll(home+"/.observer", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("SANDHOLD_URL", srv.URL)
	t.Setenv("SANDHOLD_API_KEY", orgListKey)
	w := &boxWire{ctx: context.Background(), cfg: cfg, cache: map[string]boxFactsEntry{}}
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

// A profile made before the organization's list allowed the extra hosts gains them when
// the person creates the profiles again (with the ETag it was read with, everything else
// kept); with the extra hosts switched off in Settings it is left as it is.
func TestOfferProfilesAddsTheExtraHostsToAnExistingProfile(t *testing.T) {
	n, srv := newOrgListNode(t, "github.com", "gitlab.com", "deb.debian.org", "pypi.org", "proxy.golang.org", "sum.golang.org")
	n.existing["assess-run"] = []string{"deb.debian.org", "pypi.org"}
	n.existing["assess-fetch"] = []string{"github.com"}
	n.existing["assess-scan"] = nil
	on := config.Default()
	on.Security.Assessments.BoxExtraHosts = true
	res := offerProfilesWith(t, srv, on)
	by := map[string]dashapi.BoxProfileResult{}
	for _, r := range res {
		by[r.Name] = r
	}
	if r := by["assess-run"]; !r.Existed || !r.Updated || !slices.Equal(r.Added, []string{"proxy.golang.org", "sum.golang.org"}) {
		t.Errorf("run: %+v", r)
	}
	if r := by["assess-fetch"]; !r.Updated || !slices.Equal(r.Added, []string{"gitlab.com"}) || !slices.Equal(r.Left, []string{"bitbucket.org"}) {
		t.Errorf("fetch: %+v", r)
	}
	if r := by["assess-scan"]; r.Updated || len(r.Added) != 0 {
		t.Errorf("scan (no network) was widened: %+v", r)
	}
	n.mu.Lock()
	if got := n.saved["assess-run"]; !slices.Equal(got, []string{"deb.debian.org", "pypi.org", "proxy.golang.org", "sum.golang.org"}) || n.ifMatch["assess-run"] != `"3"` {
		t.Errorf("run saved %v with If-Match %q", got, n.ifMatch["assess-run"])
	}
	n.mu.Unlock()
	lines := strings.Join(boxProfileLines(res), "\n")
	if !strings.Contains(lines, "assess-run: was already there; added proxy.golang.org, sum.golang.org (Go modules for your tests).") ||
		!strings.Contains(lines, "Left out bitbucket.org") {
		t.Errorf("lines:\n%s", lines)
	}
	// Switched off in Settings: nothing is added.
	n2, srv2 := newOrgListNode(t, "deb.debian.org", "proxy.golang.org", "sum.golang.org")
	n2.existing["assess-run"] = []string{"deb.debian.org"}
	off := config.Default()
	off.Security.Assessments.BoxExtraHosts = false
	for _, r := range offerProfilesWith(t, srv2, off) {
		if r.Updated {
			t.Errorf("off: %+v", r)
		}
	}
	n2.mu.Lock()
	defer n2.mu.Unlock()
	if _, saved := n2.saved["assess-run"]; saved {
		t.Error("off: the profile was saved")
	}
}

func TestBoxGoModulesAt(t *testing.T) {
	dir := t.TempDir()
	if boxGoModulesAt(dir) {
		t.Error("no go.mod")
	}
	_ = os.WriteFile(dir+"/go.mod", []byte("module a\n\nrequire github.com/google/uuid v1.6.0\n"), 0o600)
	if !boxGoModulesAt(dir) {
		t.Error("requires a module")
	}
	_ = os.MkdirAll(dir+"/vendor", 0o700)
	_ = os.WriteFile(dir+"/vendor/modules.txt", []byte("# github.com/google/uuid v1.6.0\n"), 0o600)
	if boxGoModulesAt(dir) {
		t.Error("vendored")
	}
	link := t.TempDir()
	_ = os.Symlink(dir+"/go.mod", link+"/go.mod")
	if boxGoModulesAt(link) {
		t.Error("a linked go.mod was read")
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

// The report names the extra hosts every box of the run reached, the fetch box
// included (it is deleted before the others are made, so it is not in boxes).
func TestExtraHostsReachedCountsTheFetchBox(t *testing.T) {
	r := &assessBoxRun{fetchAllow: []string{"github.com", "GitLab.com"}}
	r.boxes = []*madeBox{{allow: []string{"deb.debian.org", "proxy.golang.org"}}, {allow: nil}}
	if got := r.extraHostsReached(); !slices.Equal(got, []string{"gitlab.com", "proxy.golang.org"}) {
		t.Errorf("reached %v", got)
	}
	if got := (&assessBoxRun{}).extraHostsReached(); len(got) != 0 {
		t.Errorf("none: %v", got)
	}
}
