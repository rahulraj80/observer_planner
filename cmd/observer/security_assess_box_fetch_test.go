//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

type tarEntry struct {
	name, body, link string
	typ              byte
}

func makeTarGz(t *testing.T, entries []tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		typ := e.typ
		if typ == 0 {
			typ = tar.TypeReg
		}
		h := &tar.Header{Name: e.name, Typeflag: typ, Mode: 0o644, Linkname: e.link}
		if typ == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if typ == tar.TypeDir {
			h.Mode = 0o755
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if typ == tar.TypeReg {
			_, _ = tw.Write([]byte(e.body))
		}
	}
	_ = tw.Close()
	_ = zw.Close()
	return buf.Bytes()
}

var fetchLimits = sandboxremote.ManifestLimits{MaxFiles: 10, MaxBytes: 1 << 10, MaxFileBytes: 100}

func TestUnpackFetchedKeepsOnlyRegularFilesInsideTheFolder(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "tree")
	data := makeTarGz(t, []tarEntry{
		{name: "./", typ: tar.TypeDir},
		{name: "./a.py", body: "print(1)\n"},
		{name: "./sub/", typ: tar.TypeDir},
		{name: "./sub/b.txt", body: "b"},
		{name: "./link", typ: tar.TypeSymlink, link: "/etc/passwd"},
		{name: "./hard", typ: tar.TypeLink, link: "a.py"},
		{name: "../evil", body: "x"},
		{name: "sub/../../evil2", body: "x"},
		{name: "/abs", body: "x"},
		{name: ".git/config", body: "[core]"},
		{name: "./.git/hooks/pre-commit", body: "#!/bin/sh"},
		{name: "ctl\x01name", body: "x"},
		{name: "back\\slash", body: "x"},
		{name: "dev", typ: tar.TypeChar},
	})
	if err := unpackFetched(bytes.NewReader(data), dir, fetchLimits); err != nil {
		t.Fatal(err)
	}
	var got []string
	_ = filepath.WalkDir(parent, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(parent, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	if strings.Join(got, ",") != "tree/a.py,tree/sub/b.txt" {
		t.Fatalf("files: %v", got)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "a.py")); fi == nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("mode: %v", fi)
	}
}

func TestUnpackFetchedHoldsTheUploadCaps(t *testing.T) {
	cases := map[string][]tarEntry{
		"a file over the file cap": {{name: "big", body: strings.Repeat("x", 101)}},
		"too many files": func() []tarEntry {
			var es []tarEntry
			for i := 0; i < 11; i++ {
				es = append(es, tarEntry{name: fmt.Sprintf("f%d", i), body: "x"})
			}
			return es
		}(),
		"too many bytes": func() []tarEntry {
			var es []tarEntry
			for i := 0; i < 11; i++ {
				es = append(es, tarEntry{name: fmt.Sprintf("f%d", i), body: strings.Repeat("x", 100)})
			}
			return es
		}(),
	}
	lim := fetchLimits
	lim.MaxFiles = 100
	for name, es := range cases {
		l := fetchLimits
		if name == "too many bytes" {
			l = lim
		}
		if err := unpackFetched(bytes.NewReader(makeTarGz(t, es)), filepath.Join(t.TempDir(), "t"), l); err == nil {
			t.Errorf("%s: unpacked", name)
		}
	}
	if err := unpackFetched(strings.NewReader("not gzip"), filepath.Join(t.TempDir(), "t"), fetchLimits); err == nil {
		t.Error("a non-archive unpacked")
	}
}

func TestCleanFetchedName(t *testing.T) {
	for in, want := range map[string]string{
		"./a/b.go": "a/b.go", "a/b.go": "a/b.go", "./": ".", "a/": "a", "./.github/x.yml": ".github/x.yml", ".gitignore": ".gitignore",
	} {
		if got, ok := cleanFetchedName(in); !ok || got != want {
			t.Errorf("%q -> %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"../a", "a/../../b", "/a", ".git", ".git/x", "./.git/hooks/h", "a\\b", "a\x00b", "a\nb", "a//b", "a/./b", strings.Repeat("x", 1025)} {
		if got, ok := cleanFetchedName(in); ok {
			t.Errorf("%q accepted as %q", in, got)
		}
	}
}

// boxFetchNode is a scripted SandHold node for one repository fetch: it makes
// boxes, answers the box user's home, treats every git command as done (rev-parse
// says the commit), serves the packed archive and records every command.
type boxFetchNode struct {
	t       *testing.T
	srv     *httptest.Server
	archive []byte
	head    string
	failGit string // a git subcommand that exits 1
	// dropCreate makes a create's answer be lost after the box exists; refuseCreate
	// makes it a clean refusal.
	dropCreate, refuseCreate bool

	mu      sync.Mutex
	boxes   map[string]bool
	deleted []string
	cmds    []string
	labels  []map[string]string
	reports int
	meta    map[string]map[string]string
}

const boxFetchKey = "shk_test_fetch_key_0123456789"

func newBoxFetchNode(t *testing.T) *boxFetchNode {
	n := &boxFetchNode{t: t, boxes: map[string]bool{}}
	n.srv = httptest.NewServer(http.HandlerFunc(n.serve))
	t.Cleanup(n.srv.Close)
	return n
}

func (n *boxFetchNode) serve(w http.ResponseWriter, r *http.Request) {
	js := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.Header.Get("X-API-Key") != boxFetchKey {
		js(401, map[string]string{"error": "unauthorized"})
		return
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	p := r.URL.Path
	switch {
	case r.Method == http.MethodPost && p == "/v1/sandboxes":
		var req sandhold.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		if n.refuseCreate {
			js(400, map[string]string{"error": "bad_request", "message": "refused"})
			return
		}
		id := fmt.Sprintf("sbx-%d", len(n.boxes)+len(n.deleted)+1)
		n.boxes[id] = true
		n.labels = append(n.labels, req.Metadata)
		n.meta = map[string]map[string]string{id: req.Metadata}
		if n.dropCreate {
			if hj, ok := w.(http.Hijacker); ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
			return
		}
		box := map[string]any{
			"id": id, "state": "Running", "isolation": sandhold.TierVault, "network": sandhold.NetworkLimited,
			"allow": []string{"github.com"}, "metadata": req.Metadata, "expiresAt": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		}
		if req.Template == "assess-scan" {
			box["network"] = sandhold.NetworkNone
			delete(box, "allow")
		}
		js(201, box)
	case r.Method == http.MethodGet && p == "/v1/sandboxes":
		want := r.URL.Query().Get("metadata")
		var out []map[string]any
		for id, md := range n.meta {
			for k, v := range md {
				if n.boxes[id] && k+"="+v == want {
					out = append(out, map[string]any{"id": id, "state": "Running", "metadata": md})
				}
			}
		}
		js(200, map[string]any{"sandboxes": out})
	case strings.HasPrefix(p, "/v1/profiles/"):
		name := strings.TrimPrefix(p, "/v1/profiles/")
		setup := sandhold.ProfileSetup{Network: &sandhold.CreateNetwork{Allow: []string{"github.com"}}}
		if name == "assess-scan" {
			setup = sandhold.ProfileSetup{}
		}
		js(200, sandhold.Profile{Name: name, Setup: setup})
	case strings.HasPrefix(p, "/v1/sandboxes/"):
		id, sub, _ := strings.Cut(strings.TrimPrefix(p, "/v1/sandboxes/"), "/")
		if !n.boxes[id] {
			js(404, map[string]string{"error": "not_found", "message": "no such sandbox"})
			return
		}
		switch {
		case sub == "" && r.Method == http.MethodGet:
			js(200, map[string]any{"id": id, "state": "Running"})
		case sub == "" && r.Method == http.MethodDelete:
			delete(n.boxes, id)
			n.deleted = append(n.deleted, id)
			w.WriteHeader(204)
		case sub == "report":
			n.reports++
			js(404, map[string]string{"error": "not_found", "message": "no report"})
		case sub == "files" && r.Method == http.MethodGet:
			if strings.HasSuffix(r.URL.Query().Get("path"), "fetch.tgz") {
				_, _ = w.Write(n.archive)
				return
			}
			js(404, map[string]string{"error": "not_found", "message": "no file"})
		case sub == "exec" && r.Method == http.MethodPost:
			var body struct {
				Command string `json:"command"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			n.cmds = append(n.cmds, body.Command)
			w.Header().Set("Content-Type", "text/event-stream")
			ev := func(name string, v any) {
				b, _ := json.Marshal(v)
				fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, b)
				w.(http.Flusher).Flush()
			}
			cmd := body.Command
			switch {
			case strings.Contains(cmd, `printf %s "$HOME"`):
				ev("stdout", map[string]string{"text": "/home/box"})
				ev("exit", map[string]int{"exitCode": 0})
			case n.failGit != "" && strings.Contains(cmd, "'"+n.failGit+"'"):
				ev("stderr", map[string]string{"text": "fatal: nope\n"})
				ev("exit", map[string]int{"exitCode": 128})
			case strings.Contains(cmd, "'rev-parse'"):
				ev("stdout", map[string]string{"text": n.head + "\n"})
				ev("exit", map[string]int{"exitCode": 0})
			default:
				ev("exit", map[string]int{"exitCode": 0})
			}
		default:
			w.WriteHeader(404)
		}
	default:
		w.WriteHeader(404)
	}
}

func (n *boxFetchNode) state() (boxes, deleted int, cmds []string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.boxes), len(n.deleted), append([]string(nil), n.cmds...)
}

// fetchRun makes a run over a scripted node with its own observer folder.
func fetchRun(t *testing.T, n *boxFetchNode, repo, commit string) (*assessBoxRun, string) {
	t.Helper()
	obs := t.TempDir()
	if err := os.Chmod(obs, 0o700); err != nil {
		t.Fatal(err)
	}
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	t.Setenv("HOME", cache)
	c, err := sandhold.NewBox(n.srv.URL, boxFetchKey)
	if err != nil {
		t.Fatal(err)
	}
	cred := sandboxremote.Credential{Provider: sandboxremote.VendorSandHold, Endpoint: n.srv.URL, Fields: map[string]string{"api_key": boxFetchKey}}
	maker := &boxMaker{obsDir: obs, cfg: boxLimits{Provider: sandboxremote.VendorSandHold, DailyMinutes: 120, MaxRunMinutes: 30}, client: c, cred: cred, now: time.Now}
	r := &assessBoxRun{
		in:    dashapi.BoxRunIn{RunID: "3fa9c2d17b0e4a56", RepoURL: repo, Commit: commit, Steps: []string{"sast"}},
		maker: maker, now: time.Now, witnessJSON: map[string][]byte{},
	}
	return r, obs
}

func TestFetchTreeFetchesPinsUnpacksAndDeletesTheBox(t *testing.T) {
	commit := strings.Repeat("a", 40)
	n := newBoxFetchNode(t)
	n.head = commit
	n.archive = makeTarGz(t, []tarEntry{{name: "./app.py", body: "import os\n"}, {name: "./.git/config", body: "x"}, {name: "./l", typ: tar.TypeSymlink, link: "/etc/shadow"}})
	r, obs := fetchRun(t, n, "https://github.com/acme/app", commit)
	if reason := r.fetchTree(context.Background()); reason != "" {
		t.Fatalf("fetch: %q", reason)
	}
	defer removeBoxSrc(r.in.RunID)
	if b, err := os.ReadFile(filepath.Join(r.srcRoot, "app.py")); err != nil || string(b) != "import os\n" {
		t.Fatalf("app.py: %q %v", b, err)
	}
	for _, bad := range []string{".git", "l"} {
		if _, err := os.Lstat(filepath.Join(r.srcRoot, bad)); err == nil {
			t.Errorf("%s was unpacked", bad)
		}
	}
	if got := r.treeRoot(); got != r.srcRoot {
		t.Errorf("treeRoot %q", got)
	}
	boxes, deleted, cmds := n.state()
	if boxes != 0 || deleted != 1 {
		t.Errorf("boxes %d deleted %d", boxes, deleted)
	}
	if recs := hostedLoadRecords(obs); len(recs) != 0 {
		t.Errorf("records left: %+v", recs)
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{"core.hooksPath=/dev/null", "core.symlinks=false", "protocol.file.allow=never", "'--detach'", "'--depth'", "'--no-recurse-submodules'", "GIT_TERMINAL_PROMPT=0", "'--exclude=./.git'", commit, "https://github.com/acme/app"} {
		if !strings.Contains(joined, want) {
			t.Errorf("no %s in the box's commands:\n%s", want, joined)
		}
	}
	if len(r.witness) != 1 || r.witness[0].Box != "fetch" {
		t.Errorf("witness: %+v", r.witness)
	}
	// The fetch box carries the run's label with the fetch kind.
	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.labels) != 1 || n.labels[0][sandboxremote.LabelKey] != r.in.RunID+"-fetch" {
		t.Errorf("labels: %v", n.labels)
	}
}

func TestFetchTreeRefusesACommitThatIsNotTheOneAsked(t *testing.T) {
	n := newBoxFetchNode(t)
	n.head = strings.Repeat("b", 40) // the box says another commit is checked out
	n.archive = makeTarGz(t, []tarEntry{{name: "a.py", body: "x"}})
	r, _ := fetchRun(t, n, "https://github.com/acme/app", strings.Repeat("a", 40))
	if reason := r.fetchTree(context.Background()); reason != "fetch_failed" {
		t.Fatalf("reason %q", reason)
	}
	if r.srcRoot != "" {
		t.Errorf("a tree was kept: %s", r.srcRoot)
	}
	if boxes, deleted, _ := n.state(); boxes != 0 || deleted != 1 {
		t.Errorf("boxes %d deleted %d", boxes, deleted)
	}
}

func TestFetchTreeFailsClosedAndStillDeletesTheBox(t *testing.T) {
	commit := strings.Repeat("c", 40)
	for _, sub := range []string{"init", "fetch", "checkout"} {
		n := newBoxFetchNode(t)
		n.head, n.failGit = commit, sub
		n.archive = makeTarGz(t, []tarEntry{{name: "a.py", body: "x"}})
		r, _ := fetchRun(t, n, "https://github.com/acme/app", commit)
		if reason := r.fetchTree(context.Background()); reason != "fetch_failed" {
			t.Errorf("%s: reason %q", sub, reason)
		}
		if boxes, deleted, _ := n.state(); boxes != 0 || deleted != 1 {
			t.Errorf("%s: boxes %d deleted %d", sub, boxes, deleted)
		}
		if _, err := os.Stat(filepath.Join(os.Getenv("XDG_CACHE_HOME"), "superbased-observer", "box-src", r.in.RunID)); err == nil {
			t.Errorf("%s: a tree was kept", sub)
		}
	}
}

func TestFetchTreeRefusesABadArchiveAndKeepsNothing(t *testing.T) {
	commit := strings.Repeat("d", 40)
	n := newBoxFetchNode(t)
	n.head = commit
	n.archive = []byte("this is not a tar archive")
	r, _ := fetchRun(t, n, "https://github.com/acme/app", commit)
	if reason := r.fetchTree(context.Background()); reason != "fetch_failed" {
		t.Fatalf("reason %q", reason)
	}
	if r.srcRoot != "" {
		t.Errorf("tree kept: %s", r.srcRoot)
	}
}

func TestFetchTreeRefusesAnAddressWithACredential(t *testing.T) {
	commit := strings.Repeat("e", 40)
	n := newBoxFetchNode(t)
	n.head = commit
	for _, url := range []string{"https://user:tok@github.com/a/b", "http://github.com/a/b", "https://github.com/a/b?x=1", "ssh://git@github.com/a/b"} {
		r, _ := fetchRun(t, n, url, commit)
		if reason := r.fetchTree(context.Background()); reason != "fetch_failed" {
			t.Errorf("%s: reason %q", url, reason)
		}
	}
	for _, short := range []string{"abc", strings.Repeat("g", 40)[:39]} {
		r, _ := fetchRun(t, n, "https://github.com/a/b", short)
		if reason := r.fetchTree(context.Background()); reason != "fetch_failed" {
			t.Errorf("commit %q: reason %q", short, reason)
		}
	}
	_, _, cmds := n.state()
	for _, c := range cmds {
		if strings.Contains(c, "tok@") || strings.Contains(c, "'init'") {
			t.Errorf("a refused address reached the box: %s", c)
		}
	}
}

func TestBoxProfileOfReadsTheDerivedNetworkAndSecrets(t *testing.T) {
	p := sandhold.Profile{Name: "assess-fetch", Setup: sandhold.ProfileSetup{
		Network: &sandhold.CreateNetwork{Allow: []string{"github.com"}}, Size: &sandhold.ProfileSize{Memory: "1Gi"},
	}}
	if got := boxProfileOf(p); got.Network != "limited" || len(got.Hosts) != 1 || got.Hosts[0] != "github.com" || got.MemoryMiB != 1024 || got.Secrets != 0 {
		t.Errorf("own list: %+v", got)
	}
	// A node with secret hosts says the network a box gets: the profile's hosts plus
	// the bound secrets'.
	p.Network = &sandhold.ProfileNetwork{Mode: "limited", Allow: []string{"github.com", "api.vendor.example"}}
	p.SecretLinks = []sandhold.SecretLink{{Name: "TOKEN"}}
	got := boxProfileOf(p)
	if got.Network != "limited" || len(got.Hosts) != 2 || got.Secrets != 1 {
		t.Errorf("derived: %+v", got)
	}
	p.Network = &sandhold.ProfileNetwork{Open: true}
	if got := boxProfileOf(p); got.Network != "open" {
		t.Errorf("open: %+v", got)
	}
	if got := boxProfileOf(sandhold.Profile{}); got.Network != "none" || len(got.Hosts) != 0 {
		t.Errorf("none: %+v", got)
	}
}

func TestBoxRemoteCloneNeedsTheSwitchAndAListedHost(t *testing.T) {
	var cfg config.Config
	if boxRemoteCloneAllowed(cfg) {
		t.Error("allowed with the switch off")
	}
	cfg.Terminal.Sandbox.AllowRemoteClone = true
	if !boxRemoteCloneAllowed(cfg) {
		t.Error("refused with the switch on and the SandHold row offering remote_clone")
	}
	if boxRepoHostListed(cfg, "https://github.com/a/b") {
		t.Error("a host was listed with an empty list")
	}
	cfg.Terminal.Sandbox.RemoteAllowedHosts = []string{"github.com"}
	if !boxRepoHostListed(cfg, "https://github.com/a/b") {
		t.Error("a listed host was refused")
	}
	for _, u := range []string{"https://gitlab.com/a/b", "https://u:p@github.com/a/b", "http://github.com/a/b"} {
		if boxRepoHostListed(cfg, u) {
			t.Errorf("%s was accepted", u)
		}
	}
}

func ledgerEntry(t *testing.T, obs, recID string) (sandboxremote.LedgerEntry, bool) {
	t.Helper()
	var l sandboxremote.Ledger
	b, err := os.ReadFile(hostedLedgerPath(obs))
	if err != nil {
		return sandboxremote.LedgerEntry{}, false
	}
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		if e.RunID == recID {
			return e, true
		}
	}
	return sandboxremote.LedgerEntry{}, false
}

func TestBoxLifecycleReservesRecordsAndSettles(t *testing.T) {
	n := newBoxFetchNode(t)
	r, obs := fetchRun(t, n, "", "")
	spec := makeSpec{Kind: boxKindScan, Profile: "assess-scan", Minutes: 15, Tier: vocab.TierNone}
	b, err := r.maker.create(context.Background(), r.in.RunID, spec)
	if err != nil {
		t.Fatal(err)
	}
	recID := boxRecordID(r.in.RunID, boxKindScan)
	if e, ok := ledgerEntry(t, obs, recID); !ok || e.Minutes != 15 || e.Settled {
		t.Errorf("reserved: %+v %v", e, ok)
	}
	recs := hostedLoadRecords(obs)
	if len(recs) != 1 || recs[0].RunID != recID || recs[0].VendorID != b.id || recs[0].Extra[hostedHelperPIDKey] == "" {
		t.Fatalf("records: %+v", recs)
	}
	if !b.delete(context.Background()) {
		t.Fatal("the box was not confirmed gone")
	}
	if boxes, deleted, _ := n.state(); boxes != 0 || deleted != 1 {
		t.Errorf("node: %d %d", boxes, deleted)
	}
	if recs := hostedLoadRecords(obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if e, ok := ledgerEntry(t, obs, recID); !ok || !e.Settled || e.Minutes > 1 {
		t.Errorf("settled: %+v %v", e, ok)
	}
}

func TestBoxLifecycleARefusedCreateLeavesNothing(t *testing.T) {
	n := newBoxFetchNode(t)
	n.refuseCreate = true
	r, obs := fetchRun(t, n, "", "")
	if _, err := r.maker.create(context.Background(), r.in.RunID, makeSpec{Kind: boxKindRun, Profile: "assess-run", Minutes: 20, Tier: vocab.TierInternet}); err == nil {
		t.Fatal("a refused create succeeded")
	}
	if recs := hostedLoadRecords(obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if e, ok := ledgerEntry(t, obs, boxRecordID(r.in.RunID, boxKindRun)); ok && !e.Settled {
		t.Errorf("minutes still reserved: %+v", e)
	}
}

func TestBoxLifecycleALostCreateIsResolvedByLabel(t *testing.T) {
	n := newBoxFetchNode(t)
	n.dropCreate = true
	r, obs := fetchRun(t, n, "", "")
	_, err := r.maker.create(context.Background(), r.in.RunID, makeSpec{Kind: boxKindScan, Profile: "assess-scan", Minutes: 10, Tier: vocab.TierNone})
	if err == nil || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("err: %v", err)
	}
	if boxes, deleted, _ := n.state(); boxes != 0 || deleted != 1 {
		t.Errorf("the box made under the label was not deleted: %d %d", boxes, deleted)
	}
	if recs := hostedLoadRecords(obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
}

func TestBoxCleanupDeletesAllThreeKindsAndTheFetchedTree(t *testing.T) {
	n := newBoxFetchNode(t)
	t.Setenv("SANDHOLD_URL", n.srv.URL)
	t.Setenv("SANDHOLD_API_KEY", boxFetchKey)
	r, obs := fetchRun(t, n, "", "")
	ids := map[boxKind]string{}
	for _, k := range []boxKind{boxKindScan, boxKindRun, boxKindFetch} {
		tier := vocab.TierInternet
		if k == boxKindScan {
			tier = vocab.TierNone
		}
		b, err := r.maker.create(context.Background(), r.in.RunID, makeSpec{Kind: k, Profile: "assess-" + string(k), Minutes: 10, Tier: tier})
		if err != nil {
			t.Fatal(err)
		}
		ids[k] = b.id
	}
	// Another run's box is not touched.
	other, err := r.maker.create(context.Background(), "aaaaaaaaaaaaaaaa", makeSpec{Kind: boxKindScan, Profile: "assess-scan", Minutes: 10, Tier: vocab.TierNone})
	if err != nil {
		t.Fatal(err)
	}
	dir, _ := boxSrcDir(r.in.RunID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := boxCleanup(context.Background(), obs, r.in.RunID); err != nil {
		t.Fatal(err)
	}
	boxes, deleted, _ := n.state()
	if boxes != 1 || deleted != 3 {
		t.Errorf("node: %d live %d deleted", boxes, deleted)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("the fetched tree was left")
	}
	if recs := hostedLoadRecords(obs); len(recs) != 1 || recs[0].VendorID != other.id {
		t.Errorf("records: %+v", recs)
	}
}
