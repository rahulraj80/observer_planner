//go:build !sbo_omit_security

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/localipc"
	"github.com/marmutapp/superbased-observer/internal/policy"
	"github.com/marmutapp/superbased-observer/internal/secipc"
)

// TestHookEnsuresMissingPostureOverSecIPC verifies that when a live daemon
// serves KindEnsurePosture on secipc, an active or cross-session repo whose
// posture file has not been signed yet is signed on demand instead of failing
// with S-794 (unknown); if the daemon refuses the root, S-794 still asks.
func TestHookEnsuresMissingPostureOverSecIPC(t *testing.T) {
	if !localipc.Supported() {
		t.Skip("no owner-only IPC transport on this platform")
	}
	n := newGate5Repos(t)
	n.writePostureFor(t, n.root, nil)

	ln, _, err := secipc.Listen(n.layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	allowed := true
	go func() {
		_ = secipc.ServeWith(ctx, ln, nil, secipc.Options{
			AllowRoot: func(r string) bool { return allowed && r == n.other },
			EnsurePosture: func(_ context.Context, r string) error {
				n.writePostureFor(t, r, nil)
				return nil
			},
		})
	}()

	line := "cd " + shPath(n.other) + " && git commit -m wip"
	pe := shellCommit(line, n.root, "")
	v := n.evaluate(t, pe)
	if v.RuleID == "S-794" || pe.Security.Posture == policy.SecurityPostureUnknown {
		t.Fatalf("with live EnsurePosture: verdict %+v (security %+v), want posture signed (not S-794 unknown)", v, pe.Security)
	}
	if v.RuleID != "S-793" {
		t.Fatalf("with live EnsurePosture: verdict %+v, want S-793 (cross-repo dirty)", v)
	}

	// Remove the posture file and refuse the root: must fail closed with S-794.
	allowed = false
	_ = os.Remove(n.layout.PosturePath(filepath.Base(n.layout.PosturePath("0000000000000000000000000000000000000000000000000000000000000000"))))
	n2 := newGate5Repos(t)
	n2.writePostureFor(t, n2.root, nil)
	pe2 := shellCommit("cd "+shPath(n2.other)+" && git commit -m wip", n2.root, "")
	if v2 := n2.evaluate(t, pe2); v2.RuleID != "S-794" {
		t.Fatalf("without EnsurePosture server: verdict %+v, want S-794 fail-closed", v2)
	}
}


// TestHookCrossRepoCommitPushAndRebaseContinueQuickScan verifies end-to-end
// that with a live daemon serving both EnsurePosture and QuickScan on secipc:
//   - single-target cross-repo commits (`cd /other && git commit`, `git -C /other commit`),
//     same-line `git add` + `git commit`, paused `git rebase --continue`, and
//     `git pull --ff-only` proceed with 0 S-794 and 0 S-793 prompts when clean;
//   - untracked or staged secrets in `/other` still block with S-793 (QuickScanBlocking);
//   - mutating non-git pre-commands (`python3 gen.py && git commit`) stay opaque (S-793).
func TestHookCrossRepoCommitPushAndRebaseContinueQuickScan(t *testing.T) {
	if !localipc.Supported() {
		t.Skip("no owner-only IPC transport on this platform")
	}
	n := newGate5Repos(t)
	n.writePostureFor(t, n.root, nil)
	// Seed an initial commit in n.other (and deliberately do NOT write n.other's
	// posture file yet so EnsurePosture must sign it on demand!).
	if err := os.WriteFile(filepath.Join(n.other, "base.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "add", "base.txt")
	gitIn(t, n.other, "commit", "-q", "-m", "base")

	ln, _, err := secipc.Listen(n.layout.Dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	scanner := securityQuickScanner(n.layout, newSecurityQuickScanEngine(func(string, string) string { return "" }))
	go func() {
		_ = secipc.ServeWith(ctx, ln, scanner, secipc.Options{
			AllowRoot: func(r string) bool { return hookSamePath(r, n.other) || hookSamePath(r, n.root) },
			EnsurePosture: func(_ context.Context, r string) error {
				n.writePostureFor(t, r, nil)
				return nil
			},
		})
	}()

	// 1. Clean staged file in n.other -> `cd` and `-C` both proceed cleanly.
	if err := os.WriteFile(filepath.Join(n.other, "ok.md"), []byte("clean\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "add", "ok.md")
	for name, cmd := range map[string]string{
		"cd commit":     "cd " + shPath(n.other) + " && git commit -m wip",
		"dash-C commit": "git -C " + shPath(n.other) + " commit -m wip",
	} {
		pe := shellCommit(cmd, n.root, "")
		v := n.evaluate(t, pe)
		if v.RuleID != "" || pe.Security == nil || pe.Security.QuickScan != policy.QuickScanClean {
			t.Fatalf("%s: verdict %+v (security %+v), want clean allow", name, v, pe.Security)
		}
	}

	// 2. Same-line `git add` of an untracked clean file proceeds; untracked secret blocks!
	if err := os.WriteFile(filepath.Join(n.other, "notes.md"), []byte("docs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n.other, "secret.py"), []byte(secretLine), 0o600); err != nil {
		t.Fatal(err)
	}
	peCleanAdd := shellCommit("cd "+shPath(n.other)+" && git add notes.md && git commit -m docs", n.root, "")
	if v := n.evaluate(t, peCleanAdd); v.RuleID != "" || peCleanAdd.Security.QuickScan != policy.QuickScanClean {
		t.Fatalf("clean untracked git add && commit: verdict %+v (security %+v), want allow", v, peCleanAdd.Security)
	}
	peSecretAdd := shellCommit("cd "+shPath(n.other)+" && git add secret.py && git commit -m leak", n.root, "")
	if v := n.evaluate(t, peSecretAdd); v.RuleID != "S-793" || peSecretAdd.Security.QuickScan != policy.QuickScanBlocking {
		t.Fatalf("secret untracked git add && commit: verdict %+v (security %+v), want S-793 blocking", v, peSecretAdd.Security)
	}
	_ = os.Remove(filepath.Join(n.other, "secret.py"))

	// 3. `git -C <other> pull --ff-only` is non-commit fast-forward -> proceeds.
	peFF := shellCommit("git -C "+shPath(n.other)+" pull --ff-only", n.root, "")
	if v := n.evaluate(t, peFF); v.RuleID != "" {
		t.Fatalf("pull --ff-only: verdict %+v, want allow", v)
	}

	// 4. Non-git mutating pre-command stays opaque -> S-793 unknown.
	peOpaque := shellCommit("cd "+shPath(n.other)+" && python3 gen.py && git commit -m wip", n.root, "")
	if v := n.evaluate(t, peOpaque); v.RuleID != "S-793" || peOpaque.Security.QuickScan != policy.QuickScanUnknown {
		t.Fatalf("python3 before commit: verdict %+v (security %+v), want S-793 unknown", v, peOpaque.Security)
	}

	// 5. Paused rebase in n.other -> clean resolution proceeds, secret blocks.
	gitIn(t, n.other, "commit", "-q", "-m", "ok")
	gitIn(t, n.other, "checkout", "-q", "-b", "topic")
	if err := os.WriteFile(filepath.Join(n.other, "base.txt"), []byte("topic\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "commit", "-q", "-am", "topic")
	gitIn(t, n.other, "checkout", "-q", "-")
	if err := os.WriteFile(filepath.Join(n.other, "base.txt"), []byte("main\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "commit", "-q", "-am", "main")
	gitIn(t, n.other, "checkout", "-q", "topic")
	cmd := exec.Command("git", "rebase", "HEAD@{1}")
	cmd.Dir = n.other
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	if err := cmd.Run(); err == nil {
		t.Fatal("expected rebase conflict in n.other")
	}
	if err := os.WriteFile(filepath.Join(n.other, "base.txt"), []byte("resolved\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "add", "base.txt")
	peRebaseClean := shellCommit("cd "+shPath(n.other)+" && GIT_EDITOR=true git rebase --continue", n.root, "")
	if v := n.evaluate(t, peRebaseClean); v.RuleID != "" || peRebaseClean.Security.QuickScan != policy.QuickScanClean {
		t.Fatalf("clean rebase --continue: verdict %+v (security %+v), want allow", v, peRebaseClean.Security)
	}

	if err := os.WriteFile(filepath.Join(n.other, "base.txt"), []byte(secretLine), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, n.other, "add", "base.txt")
	peRebaseSecret := shellCommit("cd "+shPath(n.other)+" && GIT_EDITOR=true git rebase --continue", n.root, "")
	if v := n.evaluate(t, peRebaseSecret); v.RuleID != "S-793" || peRebaseSecret.Security.QuickScan != policy.QuickScanBlocking {
		t.Fatalf("secret rebase --continue: verdict %+v (security %+v), want S-793 blocking", v, peRebaseSecret.Security)
	}
}
