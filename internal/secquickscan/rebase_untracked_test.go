package secquickscan

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/gitview"
	"github.com/marmutapp/superbased-observer/internal/hookctx"
	"github.com/marmutapp/superbased-observer/internal/policy"
	"github.com/marmutapp/superbased-observer/internal/secpostwrite"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return string(out)
}

func syntheticToken() string {
	return "token = \"ghp_" + strings.Repeat("a", 36) + "\"\n"
}

func testEngineWithReadFile() *Engine {
	return &Engine{
		Git: gitview.RunReadOnlyNoLazyFetch,
		ReadFile: func(root, rel string, maxBytes int) ([]byte, bool, error) {
			b, err := secpostwrite.ReadFile(root, rel, maxBytes)
			if err == secpostwrite.ErrTooLarge {
				return nil, true, nil
			}
			return b, false, err
		},
	}
}

func TestQuickScanRebaseContinue(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "f.txt")
	runGitTest(t, dir, "commit", "-q", "-m", "base")

	eng := testEngineWithReadFile()
	qs := eng.QuickScanner()

	// No rebase in progress -> must fail closed as unmodelled.
	noRebase, err := qs(context.Background(), hookctx.QuickScanRequest{
		ProjectRoot: dir,
		DirtySeen:   5,
		Form:        policy.GitWrite{Form: policy.GitWriteRebase, RebaseContinue: true},
	})
	if err != nil || noRebase.Verdict != hookctx.QuickScanUnknown || noRebase.Detail.Reason != string(ReasonUnmodelled) {
		t.Fatalf("without REBASE_HEAD: got (%+v, %v), want unknown/form_not_modelled", noRebase, err)
	}

	// Create a real rebase conflict.
	runGitTest(t, dir, "checkout", "-q", "-b", "topic")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("topic change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "commit", "-q", "-am", "topic")
	runGitTest(t, dir, "checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("main change\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "commit", "-q", "-am", "main")
	runGitTest(t, dir, "checkout", "-q", "topic")
	cmd := exec.Command("git", "rebase", "main")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid",
		"GIT_CONFIG_NOSYSTEM=1", "HOME="+dir)
	if err := cmd.Run(); err == nil {
		t.Fatal("expected rebase conflict")
	}

	// Clean resolution staged -> VerdictClean, CoveredDirty == 0.
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte("resolved cleanly\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "f.txt")
	clean, err := qs(context.Background(), hookctx.QuickScanRequest{
		ProjectRoot: dir,
		DirtySeen:   5,
		Form:        policy.GitWrite{Form: policy.GitWriteRebase, RebaseContinue: true},
	})
	if err != nil || clean.Verdict != hookctx.QuickScanClean || clean.DirtyCovered != 0 {
		t.Fatalf("clean rebase --continue: got (%+v, %v), want clean with DirtyCovered=0", clean, err)
	}

	// Secret staged in resolution -> VerdictBlocking.
	if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(syntheticToken()), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "f.txt")
	blocked, err := qs(context.Background(), hookctx.QuickScanRequest{
		ProjectRoot: dir,
		DirtySeen:   5,
		Form:        policy.GitWrite{Form: policy.GitWriteRebase, RebaseContinue: true},
	})
	if err != nil || blocked.Verdict != hookctx.QuickScanBlocking {
		t.Fatalf("secret in rebase --continue: got (%+v, %v), want blocking", blocked, err)
	}
}

func TestQuickScanUntrackedAndAddPaths(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(dir, "base.txt"), []byte("ok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, dir, "add", "base.txt")
	runGitTest(t, dir, "commit", "-q", "-m", "base")

	if err := os.WriteFile(filepath.Join(dir, "notes.md"), []byte("clean notes\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "leak.py"), []byte(syntheticToken()), 0o600); err != nil {
		t.Fatal(err)
	}

	eng := testEngineWithReadFile()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Scanning only clean untracked path passes.
	rClean := eng.Scan(ctx, Request{
		Root: dir,
		Form: Form{Untracked: true, AddPaths: []string{"notes.md"}},
	})
	if rClean.Verdict != VerdictClean {
		t.Fatalf("clean untracked AddPaths: got %+v, want clean", rClean)
	}

	// Scanning untracked secret path catches it before `git add` runs.
	rLeak := eng.Scan(ctx, Request{
		Root: dir,
		Form: Form{Untracked: true, AddPaths: []string{"leak.py"}},
	})
	if rLeak.Verdict != VerdictBlocking {
		t.Fatalf("secret untracked AddPaths: got %+v, want blocking", rLeak)
	}

	// Without ReadFile, untracked files must fail closed to ReasonUnmodelled.
	noReader := &Engine{Git: gitview.RunReadOnlyNoLazyFetch}
	rUnmod := noReader.Scan(ctx, Request{
		Root: dir,
		Form: Form{Untracked: true, AddPaths: []string{"notes.md"}},
	})
	if rUnmod.Verdict != VerdictUnknown || rUnmod.Reason != ReasonUnmodelled {
		t.Fatalf("missing ReadFile with untracked file: got %+v, want unknown/form_not_modelled", rUnmod)
	}
}
