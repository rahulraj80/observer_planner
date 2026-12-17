//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// security_assess_box_folder_test.go pins the folder inside a project: the root and hash
// a folder resolves to, the upload plan cut to that folder (its files, its exclusions, its
// scope key, the folders that are refused), and the secrets step that reads only that
// folder.

func folderGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.test", "-c", "commit.gpgsign=false"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git %v: %v: %s", args, err, out)
	}
}

func folderWrite(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for rel, body := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// A folder named inside a project is the project's by its root and hash, and the path
// below the root says which folder the run is about.
func TestBoxRootHashNamesTheFolderInsideTheProject(t *testing.T) {
	root := t.TempDir()
	folderGit(t, root, "init", "-q")
	folderWrite(t, root, map[string]string{"crates/app/src/main.rs": "fn main() {}\n"})
	real, _ := filepath.EvalSymlinks(root)
	for dir, want := range map[string]string{".": "", "crates": "crates", "crates/app/src": "crates/app/src"} {
		r, sub, hash, err := boxRootHash(filepath.Join(root, dir))
		if err != nil || (filepath.Clean(r) != filepath.Clean(root) && filepath.Clean(r) != filepath.Clean(real)) || sub != want || hash == "" {
			t.Errorf("%s: %q %q %q %v", dir, r, sub, hash, err)
		}
	}
	_, _, h1, _ := boxRootHash(root)
	_, _, h2, _ := boxRootHash(filepath.Join(root, "crates", "app"))
	if h1 != h2 {
		t.Errorf("the project's hash changed with the folder: %s %s", h1, h2)
	}
	plain := t.TempDir()
	if r, sub, _, err := boxRootHash(plain); err != nil || sub != "" || filepath.Clean(r) != filepath.Clean(plain) {
		t.Errorf("a folder that is no repository: %q %q %v", r, sub, err)
	}
}

// The upload plan of a folder is the project's own listing cut to the folder: paths are
// relative to it, a sibling that merely starts with its name is not in it, the project's
// ignore rules and the credential-shaped exclusion still apply, no exclusion outside it
// is reported, and the scope key names the folder.
func TestBoxPlanManifestSubHonoursTheFolder(t *testing.T) {
	root := t.TempDir()
	folderGit(t, root, "init", "-q")
	folderWrite(t, root, map[string]string{
		".gitignore":                   "*.log\n",
		"README.md":                    "# repo\n",
		"crates/app/src/main.rs":       "fn main() {}\n",
		"crates/app/src/lib/util.rs":   "pub fn u() {}\n",
		"crates/app/Cargo.toml":        "[package]\nname = \"app\"\n",
		"crates/app/debug.log":         "ignored\n",
		"crates/app/id_rsa":            "-----BEGIN OPENSSH " + "PRIVATE KEY-----\n",
		"crates/other/src/main.rs":     "fn main() {}\n",
		"crates/appendix/src/other.rs": "pub fn x() {}\n",
	})
	folderGit(t, root, "add", "-A")
	folderGit(t, root, "commit", "-qm", "one")
	cfg := config.Default()
	ctx := context.Background()
	whole, _, err := boxPlanManifestSub(ctx, root, "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	sub, subRoot, err := boxPlanManifestSub(ctx, root, "crates/app", cfg)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range sub.Files {
		got = append(got, f.Path)
	}
	if strings.Join(got, ",") != "Cargo.toml,src/lib/util.rs,src/main.rs" {
		t.Errorf("the folder's files: %v", got)
	}
	if want, _ := filepath.EvalSymlinks(filepath.Join(root, "crates", "app")); subRoot != want {
		t.Errorf("the real folder the paths are relative to = %q, want %q", subRoot, want)
	}
	if sub.Count != 3 || sub.Count >= whole.Count {
		t.Errorf("counts: folder %d, whole %d", sub.Count, whole.Count)
	}
	keptOut := false
	for _, e := range sub.Excluded {
		if strings.HasPrefix(e.Path, "crates/") || e.Path == "README.md" {
			t.Errorf("an exclusion outside the folder: %+v", e)
		}
		keptOut = keptOut || e.Path == "id_rsa"
	}
	if !keptOut {
		t.Errorf("the credential-shaped file inside the folder was not kept out: %+v", sub.Excluded)
	}
	if sub.ScopeKey == "" || sub.ScopeKey == whole.ScopeKey {
		t.Errorf("scope keys: folder %q whole %q", sub.ScopeKey, whole.ScopeKey)
	}
	// What is not a folder inside the project is refused, not planned as something else.
	for name, bad := range map[string]string{"missing": "crates/nope", "climbs out": "../x", "a file": "crates/app/Cargo.toml", "git's own folder": ".git", "absolute": "/etc"} {
		if _, _, err := boxPlanManifestSub(ctx, root, bad, cfg); err == nil {
			t.Errorf("%s: %q was planned", name, bad)
		}
	}
	// A link that leaves the project is not a folder inside it.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "crates", "escape")); err != nil {
		t.Skipf("symlinks are not available here: %v", err)
	}
	if _, _, err := boxPlanManifestSub(ctx, root, "crates/escape", cfg); err == nil {
		t.Error("a link out of the project was planned")
	}
}

// A folder of a directory that is no git repository is planned as a project of its own
// while [terminal.sandbox.hosted] upload_non_git is on (its default), and refused with the
// settings' word when it is off: the setting is honoured, never forced on.
func TestBoxPlanManifestSubOfAFolderThatIsNotARepository(t *testing.T) {
	root := t.TempDir()
	folderWrite(t, root, map[string]string{"a/x.py": "x = 1\n", "b/y.py": "y = 2\n", "top.py": "t = 3\n"})
	cfg := config.Default()
	if !cfg.Terminal.Sandbox.Hosted.UploadNonGit {
		t.Fatal("the default no longer lists a plain folder")
	}
	m, _, err := boxPlanManifestSub(context.Background(), root, "a", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "x.py" {
		t.Errorf("%+v", m.Files)
	}
	cfg.Terminal.Sandbox.Hosted.UploadNonGit = false
	if _, _, err := boxPlanManifestSub(context.Background(), root, "a", cfg); err == nil {
		t.Error("a plain folder was listed with upload_non_git off")
	}
}

// The secrets step reads only the folder it was given: a secret outside it is neither
// scanned nor reported, one inside is reported at a path relative to the folder, and the
// count is the folder's. A folder that is gone by the time the run plans never falls
// back to the whole project.
func TestSecretsStepReadsOnlyTheFolderItWasGiven(t *testing.T) {
	root := t.TempDir()
	folderGit(t, root, "init", "-q")
	tok := "ghp_" + strings.Repeat("aB3dE5gH7j", 3) + "abcdef"
	folderWrite(t, root, map[string]string{
		"crates/app/main.py":  "TOKEN = \"" + tok + "\"\n",
		"crates/app/other.py": "x = 1\n",
		"crates/elsewhere.py": "TOKEN = \"" + tok + "\"\n",
		"top.py":              "TOKEN = \"" + tok + "\"\n",
	})
	folderGit(t, root, "add", "-A")
	folderGit(t, root, "commit", "-qm", "one")
	cfg := config.Default()
	ctx := context.Background()
	runOf := func(sub string) dashapi.BoxStepRaw {
		t.Helper()
		m, real, err := boxPlanManifestSub(ctx, root, sub, cfg)
		if err != nil {
			t.Fatal(err)
		}
		r := &assessBoxRun{root: real, m: m}
		r.in.Nonce = boxSecretsTestNonce
		return r.runSecrets(ctx)
	}
	raw := runOf("crates/app")
	if !raw.Ran || raw.Files != 2 || len(raw.Findings) != 1 || raw.Findings[0].Path != "main.py" {
		t.Errorf("the folder: %+v", raw)
	}
	if whole := runOf(""); len(whole.Findings) != 3 {
		t.Errorf("the whole project: %+v", whole.Findings)
	}
	if _, _, err := boxPlanManifestSub(ctx, root, "crates/gone", cfg); err == nil {
		t.Error("a folder that is gone planned as the whole project")
	}
}
