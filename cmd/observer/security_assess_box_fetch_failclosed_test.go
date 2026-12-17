//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"archive/tar"
	"context"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// security_assess_box_fetch_failclosed_test.go pins the repository source of a box
// assessment where it must fail closed: the git commands the fetch box is given, every
// way the fetch can go wrong (each one deletes the box, keeps no tree on this machine and
// makes no scan box), and an address or a commit the run refuses before any command
// reaches a box.

// fetchScript is the node's answers to the commands of a fetch: it records every command,
// answers git (rev-parse says head), packs the archive on tar and can fail one command.
type fetchScript struct {
	mu      sync.Mutex
	node    *boxNode
	t       *testing.T
	cmds    []string
	head    string
	archive []byte
	// fail is the quoted git subcommand (or "tar") whose command exits 128.
	fail string
	// noArchive makes the tar command succeed without leaving the archive.
	noArchive bool
}

func (f *fetchScript) script(b *fakeBox, argv []string) (string, int, bool) {
	if len(argv) < 3 || argv[0] != "/bin/sh" || !strings.Contains(argv[2], "env -i") {
		return "", 0, false
	}
	cmd := argv[2]
	f.mu.Lock()
	f.cmds = append(f.cmds, cmd)
	f.mu.Unlock()
	switch {
	case f.fail != "" && strings.Contains(cmd, "'"+f.fail+"'"):
		return "", 128, true
	case strings.Contains(cmd, "'rev-parse'"):
		return f.head + "\n", 0, true
	case strings.Contains(cmd, "'/bin/tar'"):
		if !f.noArchive {
			f.node.mu.Lock()
			b.files[path.Join("/home/box", "fetch.tgz")] = f.archive
			f.node.mu.Unlock()
		}
		return "", 0, true
	case strings.Contains(cmd, "'/usr/bin/git'"):
		return "", 0, true
	}
	return "", 0, false
}

func (f *fetchScript) commands() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.cmds, "\n")
}

// newFetchE2E is a machine whose settings let a box clone from GitHub.
func newFetchE2E(t *testing.T, f *fetchScript) *boxE2E {
	t.Helper()
	setup := &e2eSetup{facts: e2eProfileFacts()}
	cfg := "box_enabled = true\nbox_steps = [\"sast\"]\n\n[terminal.sandbox]\nallow_remote_clone = true\nremote_allowed_hosts = [\"github.com\"]\n"
	e := newBoxE2E(t, cfg, e2eSetupRows(setup))
	f.node, f.t = e.node, t
	e.node.script = f.script
	return e
}

// launchRepo plans and launches a run of a repository with consent and waits for it.
func (e *boxE2E) launchRepo(repo, commit string) (e2eStepPlan, e2eRun) {
	e.t.Helper()
	p := e.stepPlan("&repo_url=" + url.QueryEscape(repo) + "&commit=" + commit)
	if !p.OK {
		e.t.Fatalf("plan = %+v", p)
	}
	req := secassess.BoxRequest{Steps: []string{"sast"}, RepoURL: repo, Commit: commit, Consent: true}
	if code, raw := e.launchWith(p.RunID, p.Box.Scope, req); code != http.StatusOK {
		e.t.Fatalf("launch = %d %s", code, raw)
	}
	return p, e.waitEnded(p.RunID)
}

// A fetch box runs git with no hook, no filesystem monitor, no symlink, no submodule and
// no file protocol, in a bare environment with no prompt; it fetches the commit the plan
// showed, and the archive it packs leaves git's own folder out. What this machine
// unpacks has no .git and no link, and the box carries the run's label with the fetch
// kind so a lost create can be found again.
func TestBoxAssessmentE2EFetchBoxRunsGitHardenedAndWhatComesBackIsRechecked(t *testing.T) {
	f := &fetchScript{head: e2eCommit, archive: makeTarGz(t, []tarEntry{
		{name: "./main.py", body: "import os\nvalue = eval(os.environ['X'])\n"},
		{name: "./.git/config", body: "[core]\n"},
		{name: "./link", typ: tar.TypeSymlink, link: "/etc/shadow"},
	})}
	e := newFetchE2E(t, f)
	p, run := e.launchRepo("https://github.com/acme/widgets", e2eCommit)
	if run.Box.StopWhy != "" || !run.Box.BoxesGone {
		t.Fatalf("box view = %+v", run.Box)
	}
	cmds := f.commands()
	for _, want := range []string{
		"core.hooksPath=/dev/null", "core.fsmonitor=false", "core.symlinks=false", "protocol.file.allow=never", "protocol.ext.allow=never",
		"submodule.recurse=false", "'--detach'", "'--depth'", "'--no-tags'", "'--no-recurse-submodules'", "GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_ASKPASS=/bin/false", "env -i", "'--exclude=./.git'",
		e2eCommit, "https://github.com/acme/widgets",
	} {
		if !strings.Contains(cmds, want) {
			t.Errorf("no %s in the box's commands:\n%s", want, cmds)
		}
	}
	fetch, scan := e.node.boxesOf(p.RunID, boxKindFetch), e.node.boxesOf(p.RunID, boxKindScan)
	if len(fetch) != 1 || len(scan) != 1 || !fetch[0].deleted || !scan[0].deleted {
		t.Fatalf("fetch boxes %d, scan boxes %d", len(fetch), len(scan))
	}
	if got := fetch[0].spec.Labels[sandboxremote.LabelKey]; got != p.RunID+"-fetch" {
		t.Errorf("the fetch box's label = %q, want the run id and the fetch kind", got)
	}
	if _, ok := scan[0].files["/home/box/assess-src/main.py"]; !ok {
		t.Fatalf("the scan box did not get the fetched file: %v", len(scan[0].files))
	}
	for name := range scan[0].files {
		if strings.Contains(name, ".git") || strings.HasSuffix(name, "/link") {
			t.Errorf("the scan box holds %s", name)
		}
	}
}

// Every way the fetch can go wrong ends the run with the fetch's own reason: the box is
// deleted, this machine keeps no tree, no scan box is made and no step reads as a
// result.
func TestBoxAssessmentE2EFetchFailsClosedAndStillDeletesTheBox(t *testing.T) {
	good := makeTarGz(t, []tarEntry{{name: "./main.py", body: "x = 1\n"}})
	cases := []struct {
		name string
		mut  func(*fetchScript)
	}{
		{"git init fails", func(f *fetchScript) { f.fail = "init" }},
		{"adding the remote fails", func(f *fetchScript) { f.fail = "remote" }},
		{"both fetches fail", func(f *fetchScript) { f.fail = "fetch" }},
		{"the checkout fails", func(f *fetchScript) { f.fail = "checkout" }},
		{"the box checked out another commit", func(f *fetchScript) { f.head = strings.Repeat("b", 40) }},
		{"the box cannot say what is checked out", func(f *fetchScript) { f.fail = "rev-parse" }},
		{"packing the archive fails", func(f *fetchScript) { f.fail = "/bin/tar" }},
		{"the archive is not there", func(f *fetchScript) { f.noArchive = true }},
		{"the archive is not an archive", func(f *fetchScript) { f.archive = []byte("this is not a tar archive") }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := &fetchScript{head: e2eCommit, archive: good}
			c.mut(f)
			e := newFetchE2E(t, f)
			p, run := e.launchRepo("https://github.com/acme/widgets", e2eCommit)
			if !run.Box.BoxesGone || run.Box.BoxLeftover {
				t.Fatalf("box view = %+v", run.Box)
			}
			if status, reason, _ := run.step(t, "sast"); status == "found" || status == "none_reported" || reason != "fetch_failed" {
				t.Errorf("sast = %s / %q after a failed fetch", status, reason)
			}
			fetch := e.node.boxesOf(p.RunID, boxKindFetch)
			if len(fetch) != 1 || !fetch[0].deleted {
				t.Fatalf("fetch boxes: %d (deleted: %v)", len(fetch), len(fetch) == 1 && fetch[0].deleted)
			}
			if scan := e.node.boxesOf(p.RunID, boxKindScan); len(scan) != 0 {
				t.Errorf("a scan box was made after a failed fetch: %d", len(scan))
			}
			dir, err := boxSrcDir(p.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(dir); err == nil {
				t.Errorf("a tree was kept at %s", dir)
			}
			if recs := hostedLoadRecords(e.obs); len(recs) != 0 {
				t.Errorf("teardown records left: %+v", recs)
			}
		})
	}
}

// fetchCommit itself refuses an address with a credential, a plain http or ssh address, a
// query and a commit that is not a full id, before any command reaches the box: the plan
// refuses them too, and this is the second line.
func TestFetchCommitRefusesWhatThePlanShouldAlreadyHaveRefusedBeforeAnyCommand(t *testing.T) {
	f := &fetchScript{head: e2eCommit}
	setup := &e2eSetup{facts: e2eProfileFacts()}
	e := newBoxE2E(t, "box_enabled = true\n", e2eSetupRows(setup))
	f.node, f.t = e.node, t
	e.node.script = f.script
	ctx := context.Background()
	info, err := e.node.Create(ctx, sandboxremote.BoxSpec{Labels: map[string]string{sandboxremote.LabelKey: "x-fetch"}})
	if err != nil {
		t.Fatal(err)
	}
	s, err := newBoxSession(ctx, e.node, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	asks := []struct{ repo, commit string }{
		{"https://user:tok@github.com/a/b", e2eCommit},
		{"http://github.com/a/b", e2eCommit},
		{"ssh://git@github.com/a/b", e2eCommit},
		{"https://github.com/a/b?x=1", e2eCommit},
		{"https://github.com/a/b", "abc"},
		{"https://github.com/a/b", strings.Repeat("a", 39)},
		{"https://github.com/a/b", "main"},
		{"https://github.com/a/b", strings.ToUpper(e2eCommit)},
	}
	for _, a := range asks {
		r := &assessBoxRun{in: dashapi.BoxRunIn{RunID: "r1", RepoURL: a.repo, Commit: a.commit}}
		if reason := r.fetchCommit(ctx, s, "/home/box/fetch-src"); reason != "fetch_failed" {
			t.Errorf("%s @ %s: reason %q", a.repo, a.commit, reason)
		}
	}
	if cmds := f.commands(); cmds != "" {
		t.Errorf("a refused ask reached the box:\n%s", cmds)
	}
	// The same code, asked for something it may fetch, does reach the box.
	r := &assessBoxRun{in: dashapi.BoxRunIn{RunID: "r1", RepoURL: "https://github.com/a/b", Commit: e2eCommit}}
	if reason := r.fetchCommit(ctx, s, "/home/box/fetch-src"); reason != "" {
		t.Fatalf("a good ask: %q", reason)
	}
	if cmds := f.commands(); !strings.Contains(cmds, "'init'") || strings.Contains(cmds, "tok@") {
		t.Errorf("commands:\n%s", cmds)
	}
}
