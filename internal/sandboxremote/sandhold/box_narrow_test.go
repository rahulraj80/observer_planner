package sandhold

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

// box_narrow_test.go: a create that leaves hosts out of its profile's network
// (BoxSpec.WithoutHosts, the box assessment's extra hosts that are off or do not
// apply) sends the profile's list minus those hosts, and refuses (deleting) a box the
// node let reach a host it left out. It never widens, and it refuses when it cannot
// narrow rather than make a box with the profile's whole list.

type narrowNode struct {
	mu    sync.Mutex
	srv   *httptest.Server
	allow []string // the profile's own list
	open  bool
	sent  *CreateNetwork
	widen bool // the node ignores the create's list and gives the profile's
	// silent: like the live node, the create answer does not list the hosts; the
	// box's report does.
	silent  bool
	got     []string
	deleted int
}

func newNarrowNode(t *testing.T, allow []string) *narrowNode {
	n := &narrowNode{allow: allow}
	n.srv = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *narrowNode) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/profiles/assess-run":
		net := map[string]any{"allow": n.allow}
		if n.open {
			net = map[string]any{"open": true}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"name": "assess-run", "version": 1, "etag": `"1"`,
			"setup":   map[string]any{"network": net},
			"network": map[string]any{"mode": map[bool]string{true: "open", false: "limited"}[n.open], "allow": n.allow, "open": n.open},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/sandboxes":
		var req CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		n.sent = req.Network
		got := n.allow
		if req.Network != nil && len(req.Network.Allow) > 0 && !n.widen {
			got = req.Network.Allow
		}
		n.got = got
		ans := map[string]any{"id": "sb1", "state": "Running", "isolation": "vault", "network": "limited", "allow": got}
		if n.silent {
			delete(ans, "allow")
		}
		_ = json.NewEncoder(w).Encode(ans)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sandboxes/sb1/report":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "sb1", "state": "Running", "network": "limited", "allow": n.got})
	case r.Method == http.MethodDelete && r.URL.Path == "/v1/sandboxes/sb1":
		n.deleted++
		w.WriteHeader(http.StatusNoContent)
	default:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "not found"})
	}
}

func (n *narrowNode) create(t *testing.T, drop []string) (sandboxremote.BoxInfo, error) {
	b, err := NewBox(n.srv.URL, boxKey)
	if err != nil {
		t.Fatal(err)
	}
	return b.Create(context.Background(), sandboxremote.BoxSpec{
		RunID: "r1", Template: "assess-run", TimeoutSeconds: 600, Tier: vocab.TierInternet, WithoutHosts: drop, ReadAllow: true,
	})
}

func TestCreateLeavesHostsOutOfTheProfile(t *testing.T) {
	prof := []string{"deb.debian.org", "pypi.org", "proxy.golang.org", "sum.golang.org"}
	n := newNarrowNode(t, prof)
	info, err := n.create(t, []string{"proxy.golang.org", "sum.golang.org", "gitlab.com"})
	if err != nil {
		t.Fatal(err)
	}
	if n.sent == nil || !slices.Equal(n.sent.Allow, []string{"deb.debian.org", "pypi.org"}) || n.sent.Open {
		t.Fatalf("sent %+v", n.sent)
	}
	if info.Extra["allow"] != "deb.debian.org,pypi.org" {
		t.Errorf("allow said %q", info.Extra["allow"])
	}
	// Nothing to leave out: the profile's network stands (no list is sent).
	n2 := newNarrowNode(t, []string{"deb.debian.org"})
	if _, err := n2.create(t, []string{"proxy.golang.org"}); err != nil || n2.sent != nil {
		t.Fatalf("err %v sent %+v", err, n2.sent)
	}
}

func TestCreateRefusesABoxThatReachesAHostItLeftOut(t *testing.T) {
	n := newNarrowNode(t, []string{"deb.debian.org", "proxy.golang.org"})
	n.widen = true
	_, err := n.create(t, []string{"proxy.golang.org"})
	if !errors.Is(err, sandboxremote.ErrRefused) || !strings.Contains(err.Error(), "proxy.golang.org") || n.deleted == 0 {
		t.Fatalf("err %v deleted %d", err, n.deleted)
	}
}

// The live node's create answer does not list the hosts: the box's report is read,
// so the check after a create is real and the run's record names what the box reaches.
func TestCreateReadsTheHostsFromTheBoxReport(t *testing.T) {
	n := newNarrowNode(t, []string{"deb.debian.org", "proxy.golang.org", "sum.golang.org"})
	n.silent = true
	info, err := n.create(t, nil)
	if err != nil || info.Extra["allow"] != "deb.debian.org,proxy.golang.org,sum.golang.org" {
		t.Fatalf("err %v allow %q", err, info.Extra["allow"])
	}
	w := newNarrowNode(t, []string{"deb.debian.org", "proxy.golang.org"})
	w.silent, w.widen = true, true
	if _, err := w.create(t, []string{"proxy.golang.org"}); !errors.Is(err, sandboxremote.ErrRefused) || w.deleted == 0 {
		t.Fatalf("a silent node that widened: err %v deleted %d", err, w.deleted)
	}
}

func TestCreateRefusesWhenItCannotNarrow(t *testing.T) {
	open := newNarrowNode(t, nil)
	open.open = true
	if _, err := open.create(t, []string{"proxy.golang.org"}); err == nil || !strings.Contains(err.Error(), "open") {
		t.Fatalf("open profile: %v", err)
	}
	only := newNarrowNode(t, []string{"proxy.golang.org", "sum.golang.org"})
	if _, err := only.create(t, []string{"proxy.golang.org", "sum.golang.org"}); err == nil || only.sent != nil {
		t.Fatalf("nothing left: %v (sent %+v)", err, only.sent)
	}
	b, _ := NewBox(only.srv.URL, boxKey)
	if _, err := b.Create(context.Background(), sandboxremote.BoxSpec{RunID: "r", TimeoutSeconds: 60, Tier: vocab.TierInternet, WithoutHosts: []string{"a.example"}}); err == nil {
		t.Fatal("a create with no profile left hosts out")
	}
}
