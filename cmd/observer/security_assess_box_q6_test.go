//go:build linux && !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// Q6 batch tests: the host's reason kept without the key (Q6a), the review's file choice on a
// fixture tree (Q6b), the end line's true file count (Q6c) and a folder inside the project as
// the scan root (Q6d).

func q6Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not on PATH")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@e", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@e",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func q6Write(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// ---- Q6a ----

// The host's refusal is kept as its own words, and a body that echoes the real key, a masked form of it and
// the placeholder gives back none of them: not in the step, not in what the box got or returned.
func TestReviewKeepsTheHostsReasonAndNeverTheKeyItEchoed(t *testing.T) {
	n := newReviewNode(t)
	echo := `{"error":{"message":"Incorrect API key provided: ` + reviewRealKey + `. Sent as Bearer ` + reviewRealKey + ` (masked: nvapi-REAL***...stuv); the box held ` + reviewPlaceholder + `.","type":"invalid_request_error","code":"invalid_api_key"}}`
	n.answers = []modelAnswer{{401, echo}}
	r, _ := reviewRun(t, n, reviewFiles)
	raw := r.runReview(context.Background())
	r.deleteAll(context.Background())
	if !raw.Ran || raw.EngineReason != "model_key_refused" || raw.Review == nil || raw.Review.HTTP != 401 {
		t.Fatalf("%+v", raw)
	}
	m := raw.Review.HostMessage
	if !strings.Contains(m, "Incorrect API key provided") || !strings.Contains(m, "invalid_api_key") {
		t.Errorf("the reason was not kept: %q", m)
	}
	data, _ := json.Marshal(raw)
	for _, bad := range []string{reviewRealKey, "REALKEY", "0123456789abcdefghij", reviewPlaceholder, "sandhold-ph-", "0000aaaa1111", "REAL***", "stuv"} {
		if strings.Contains(m, bad) || strings.Contains(string(data), bad) {
			t.Errorf("%q survived in the step's message or its record: %q", bad, m)
		}
	}
	if len([]rune(m)) > secassess.BoxHostMessageMax {
		t.Errorf("the message is %d characters", len([]rune(m)))
	}
}

// A refusal with a body that is not JSON, one that is empty, and a gateway page.
func TestReviewHostMessageForOtherBodies(t *testing.T) {
	for name, c := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"nvidia problem body": {403, `{"status":403,"title":"Forbidden","detail":"Authorization failed"}`, "Forbidden: Authorization failed"},
		"plain text":          {401, "invalid credentials\n", "invalid credentials"},
		"html gateway":        {503, "<html><body><h1>Bad gateway</h1></body></html>", "Bad gateway"},
		"empty":               {401, "", ""},
	} {
		n := newReviewNode(t)
		n.answers = []modelAnswer{{c.status, c.body}}
		r, _ := reviewRun(t, n, reviewFiles)
		raw := r.runReview(context.Background())
		r.deleteAll(context.Background())
		if raw.Review == nil || raw.Review.HostMessage != c.want || raw.Review.HTTP != c.status {
			t.Errorf("%s: %+v", name, raw.Review)
		}
	}
	// A reply that was accepted keeps no host message.
	n := newReviewNode(t)
	n.answers = []modelAnswer{{200, reviewGoodReply}}
	r, _ := reviewRun(t, n, reviewFiles)
	raw := r.runReview(context.Background())
	r.deleteAll(context.Background())
	if raw.Review == nil || raw.Review.HostMessage != "" {
		t.Errorf("%+v", raw.Review)
	}
}

// ---- Q6b ----

// reviewFixtureProject writes a project that looks like a real repository: near-empty YAML fixtures,
// SQL migrations and tests around source that is bigger than the review's budget.
func reviewFixtureProject(t *testing.T) (root string, source []string) {
	t.Helper()
	root = t.TempDir()
	files := map[string]string{}
	for i := 0; i < 70; i++ {
		files[fmt.Sprintf("testdata/fixtures/case%02d.yaml", i)] = fmt.Sprintf("name: c%d\n", i)
	}
	for i := 0; i < 30; i++ {
		files[fmt.Sprintf("migrations/%04d_change.sql", i)] = fmt.Sprintf("ALTER TABLE t%d ADD COLUMN c int;\n", i)
	}
	for i := 0; i < 10; i++ {
		files[fmt.Sprintf("server/thing%02d_test.go", i)] = "package server\n\nfunc TestX(t *testing.T) {}\n" + strings.Repeat("// padding line of a test\n", 40)
	}
	body := func(i int) string {
		return fmt.Sprintf("package server\n\n// handler %d\nfunc Handle%d(w http.ResponseWriter, r *http.Request) {\n\tcmd := exec.Command(\"sh\", \"-c\", r.FormValue(\"c\"))\n\t_ = cmd\n}\n", i, i) +
			strings.Repeat("// more of the same handler, a line of text to give it size\n", 100)
	}
	for i := 0; i < 24; i++ {
		name := fmt.Sprintf("server/handlers/handler%02d.go", i)
		files[name] = body(i)
		source = append(source, name)
	}
	files["main.go"] = "package main\n\nfunc main() {}\n" + strings.Repeat("// entry point text\n", 60)
	source = append(source, "main.go")
	q6Write(t, root, files)
	return root, source
}

func TestReviewChoosesRealSourceOverFixturesAndFillsTheBudget(t *testing.T) {
	root, source := reviewFixtureProject(t)
	n := newReviewNode(t)
	r, _ := reviewRun(t, n, nil)
	r.in.Root = root
	m, err := boxPlanManifest(context.Background(), root, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	choice, _ := secassess.BoxParseReviewModel("nvidia:nvidia/nemotron-3.5-lightning-30b-a3b")
	prep, err := r.prepareReview(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	isSource := map[string]bool{}
	for _, s := range source {
		isSource[s] = true
	}
	for _, s := range prep.seen {
		if !isSource[s.Path] {
			t.Errorf("the model was shown a support file while source was left out: %s", s.Path)
		}
	}
	if len(prep.seen) < 8 {
		t.Errorf("only %d files were shown", len(prep.seen))
	}
	// The old rule sent the smallest files and used 12% of the budget.
	if prep.bytes < secassess.BoxReviewMaxBytes*7/10 {
		t.Errorf("only %d of %d bytes were used", prep.bytes, secassess.BoxReviewMaxBytes)
	}
	if prep.skipped[secassess.SkipOverBudget] == 0 {
		t.Errorf("nothing was left out although the source is larger than the budget: %v", prep.skipped)
	}
}

// A flagged secret file is still held back, and a file the secrets step reported is never chosen.
func TestReviewChoiceStillHoldsBackFlaggedAndVendoredFiles(t *testing.T) {
	root, _ := reviewFixtureProject(t)
	q6Write(t, root, map[string]string{
		"server/handlers/auth_token.go": "package server\n\nconst GithubToken = \"ghp_" + strings.Repeat("aB3dE5gH7j", 3) + "abcdef\"\n" + strings.Repeat("// padding for size of the file\n", 80),
		"vendor/lib/handler.go":         "package lib\n" + strings.Repeat("// vendored code\n", 200),
	})
	n := newReviewNode(t)
	r, _ := reviewRun(t, n, nil)
	r.in.Root = root
	m, err := boxPlanManifest(context.Background(), root, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	// The secrets step ran and reported the token file: it is withheld.
	raw := r.runSecrets(context.Background())
	r.noteFindings("secrets", raw)
	if !r.withheld["server/handlers/auth_token.go"] {
		t.Fatalf("the secrets step did not report the planted token: %+v", raw.Findings)
	}
	choice, _ := secassess.BoxParseReviewModel("nvidia:nvidia/nemotron-3.5-lightning-30b-a3b")
	prep, err := r.prepareReview(context.Background(), choice)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range prep.seen {
		if s.Path == "server/handlers/auth_token.go" || strings.HasPrefix(s.Path, "vendor/") {
			t.Errorf("a held-back file was chosen: %s", s.Path)
		}
	}
	if prep.skipped[secassess.SkipWithheld] != 1 || prep.skipped[secassess.SkipVendored] != 1 {
		t.Errorf("skipped %v", prep.skipped)
	}
}

func TestBoxRecentFilesReadsGitAndNothingElse(t *testing.T) {
	root := t.TempDir()
	if got := boxRecentFiles(context.Background(), root, 10); len(got) != 0 {
		t.Errorf("a folder that is not a repository: %v", got)
	}
	q6Git(t, root, "init", "-q")
	q6Write(t, root, map[string]string{"old.go": "package a\n", "sub/mid.go": "package a\n"})
	q6Git(t, root, "add", "-A")
	q6Git(t, root, "commit", "-qm", "one")
	q6Write(t, root, map[string]string{"sub/new.go": "package a\n"})
	q6Git(t, root, "add", "-A")
	q6Git(t, root, "commit", "-qm", "two")
	got := boxRecentFiles(context.Background(), root, 1)
	if !got["sub/new.go"] || got["old.go"] || got["sub/mid.go"] {
		t.Errorf("the last commit only: %v", got)
	}
	if got := boxRecentFiles(context.Background(), root, 10); !got["old.go"] || !got["sub/new.go"] || !got["sub/mid.go"] {
		t.Errorf("both commits: %v", got)
	}
	// Run in a folder of the repository, the paths are relative to that folder.
	if got := boxRecentFiles(context.Background(), filepath.Join(root, "sub"), 10); !got["new.go"] || !got["mid.go"] || got["old.go"] {
		t.Errorf("a folder inside: %v", got)
	}
}

func TestReviewCandidatesCarryRecencyAndSignals(t *testing.T) {
	root := t.TempDir()
	q6Git(t, root, "init", "-q")
	q6Write(t, root, map[string]string{
		"a.go": "package a\n\nfunc One() {}\n" + strings.Repeat("// text\n", 80),
		"b.go": "package a\n\nfunc Two() { exec.Command(\"ls\") }\n" + strings.Repeat("// text\n", 80),
	})
	q6Git(t, root, "add", "-A")
	q6Git(t, root, "commit", "-qm", "one")
	n := newReviewNode(t)
	r, _ := reviewRun(t, n, nil)
	r.in.Root = root
	m, err := boxPlanManifest(context.Background(), root, config.Default())
	if err != nil {
		t.Fatal(err)
	}
	r.m = m
	by := map[string]secassess.BoxReviewCand{}
	for _, c := range r.reviewCandidates(context.Background()) {
		by[c.Path] = c
	}
	if !by["a.go"].Recent || !by["b.go"].Recent {
		t.Errorf("recency: %+v", by)
	}
	if by["a.go"].Signals != 0 || by["b.go"].Signals < 1 {
		t.Errorf("signals: %+v", by)
	}
}

// ---- Q6c ----

func TestBoxEndLineSaysTheTrueFileCount(t *testing.T) {
	for name, c := range map[string]struct {
		n    boxFileCounts
		want string
	}{
		"scanned here, none copied": {boxFileCounts{Scanned: 2179}, "Run r1 ended; 2179 files were scanned on this machine and none was copied into a box; boxes deleted: true."},
		"copied and scanned":        {boxFileCounts{Copied: 120, Scanned: 120}, "Run r1 ended; 120 files were copied into a box and scanned; boxes deleted: true."},
		"copied, steps read fewer":  {boxFileCounts{Copied: 120, Scanned: 100}, "Run r1 ended; 120 files were copied into a box (the steps read up to 100); boxes deleted: true."},
		"copied, no count":          {boxFileCounts{Copied: 5}, "Run r1 ended; 5 files were copied into a box and scanned; boxes deleted: true."},
		"nothing":                   {boxFileCounts{}, "Run r1 ended; no file was copied into a box and no step read the files; boxes deleted: true."},
	} {
		if got := boxEndLine("r1", c.n, true); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
	if got := boxEndLine("r1", boxFileCounts{}, false); !strings.HasSuffix(got, "boxes deleted: false.") {
		t.Errorf("%q", got)
	}
}

// The end of a run, as the CLI prints it from the daemon's run list.
func TestPrintBoxResultShowsFilesAndTheHostsWords(t *testing.T) {
	var out bytes.Buffer
	rows := []boxResultRow{
		{Step: "secrets", Words: "no findings reported", Files: 2179},
		{Step: "review", Words: "unknown: the model's host refused the key", Files: 14, HostWords: "The host answered HTTP 403 and said: Forbidden"},
	}
	lines := captureBoxLines(&out, rows)
	for _, want := range []string{"secrets  no findings reported (2179 files read)", "review   unknown: the model's host refused the key (14 files went to the model)", "The host answered HTTP 403 and said: Forbidden"} {
		if !strings.Contains(lines, want) {
			t.Errorf("the result lacks %q:\n%s", want, lines)
		}
	}
}

// captureBoxLines prints the step rows the way printBoxResult does (the daemon call after them needs a daemon).
func captureBoxLines(out *bytes.Buffer, rows []boxResultRow) string {
	printBoxRows(out, rows)
	return out.String()
}

func TestPrintBoxPlanSaysWhatTheFilesDo(t *testing.T) {
	var p boxPlanAnswer
	p.OK = true
	p.Box.Upload.Files, p.Box.Upload.Bytes, p.Box.Upload.Excluded = 2179, 9_000_000, 12
	var b bytes.Buffer
	printBoxPlan(&b, "/p/repo", "", p)
	if !strings.Contains(b.String(), "files in scope: 2179 files") || strings.Contains(b.String(), "upload:") || !strings.Contains(b.String(), "no file is copied into a scan or run box") {
		t.Errorf("no scan box:\n%s", b.String())
	}
	b.Reset()
	p.Box.ScanBox = true
	printBoxPlan(&b, "/p/repo", "crates/app", p)
	if !strings.Contains(b.String(), "upload: 2179 files") || !strings.Contains(b.String(), "the folder /p/repo/crates/app inside the project /p/repo") || !strings.Contains(b.String(), "only that folder is scanned") {
		t.Errorf("a scan box and a folder:\n%s", b.String())
	}
}

// ---- Q6d ----

func TestBoxRootHashNamesTheFolderInsideTheProject(t *testing.T) {
	root := t.TempDir()
	q6Git(t, root, "init", "-q")
	q6Write(t, root, map[string]string{"crates/app/src/main.rs": "fn main() {}\n"})
	real, _ := filepath.EvalSymlinks(root)
	for dir, want := range map[string]string{".": "", "crates": "crates", "crates/app/src": "crates/app/src"} {
		r, sub, hash, err := boxRootHash(filepath.Join(root, dir))
		if err != nil || filepath.Clean(r) != filepath.Clean(root) && filepath.Clean(r) != filepath.Clean(real) || sub != want || hash == "" {
			t.Errorf("%s: %q %q %q %v", dir, r, sub, hash, err)
		}
	}
	// The hash is the project's, whichever folder was named.
	_, _, h1, _ := boxRootHash(root)
	_, _, h2, _ := boxRootHash(filepath.Join(root, "crates", "app"))
	if h1 != h2 {
		t.Errorf("the project's hash changed with the folder: %s %s", h1, h2)
	}
	// A folder that is not in a repository is its own project.
	plain := t.TempDir()
	if r, sub, _, err := boxRootHash(plain); err != nil || sub != "" || filepath.Clean(r) != filepath.Clean(plain) {
		t.Errorf("%q %q %v", r, sub, err)
	}
}

func TestBoxPlanManifestSubHonoursTheFolder(t *testing.T) {
	root := t.TempDir()
	q6Git(t, root, "init", "-q")
	q6Write(t, root, map[string]string{
		".gitignore":                   "*.log\n",
		"README.md":                    "# repo\n",
		"crates/app/src/main.rs":       "fn main() {}\n",
		"crates/app/src/lib/util.rs":   "pub fn u() {}\n",
		"crates/app/Cargo.toml":        "[package]\nname = \"app\"\n",
		"crates/app/debug.log":         "ignored\n",
		"crates/app/id_rsa":            "-----BEGIN OPENSSH PRIVATE KEY-----\n",
		"crates/other/src/main.rs":     "fn main() {}\n",
		"crates/appendix/src/other.rs": "pub fn x() {}\n", // a sibling whose name starts with the folder's
	})
	q6Git(t, root, "add", "-A")
	q6Git(t, root, "commit", "-qm", "one")
	cfg := config.Default()
	whole, err := boxPlanManifestSub(context.Background(), root, "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	sub, err := boxPlanManifestSub(context.Background(), root, "crates/app", cfg)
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
	if sub.Count != 3 || sub.Count >= whole.Count {
		t.Errorf("counts: folder %d, whole %d", sub.Count, whole.Count)
	}
	for _, e := range sub.Excluded {
		if strings.HasPrefix(e.Path, "crates/") || e.Path == "README.md" {
			t.Errorf("an exclusion outside the folder: %+v", e)
		}
	}
	if !func() bool {
		for _, e := range sub.Excluded {
			if e.Path == "id_rsa" {
				return true
			}
		}
		return false
	}() {
		t.Errorf("the credential-shaped file inside the folder was not kept out: %+v", sub.Excluded)
	}
	// The scope key names the folder: the whole project's confirmation does not cover it, nor the reverse.
	if sub.ScopeKey == "" || sub.ScopeKey == whole.ScopeKey {
		t.Errorf("scope keys: %q %q", sub.ScopeKey, whole.ScopeKey)
	}
	// A folder that is too large for the caps only when taken whole still plans as itself.
	for name, bad := range map[string]string{"missing": "crates/nope", "climbs out": "../x", "a file": "crates/app/Cargo.toml", "dot git": ".git", "absolute": "/etc"} {
		if _, err := boxPlanManifestSub(context.Background(), root, bad, cfg); err == nil {
			t.Errorf("%s: %q was planned", name, bad)
		}
	}
	// A link that leaves the project is not a folder inside it.
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "crates", "escape")); err != nil {
		t.Fatal(err)
	}
	if _, err := boxPlanManifestSub(context.Background(), root, "crates/escape", cfg); err == nil {
		t.Error("a link out of the project was planned")
	}
}

func TestBoxPlanManifestSubOfAFolderThatIsNotARepository(t *testing.T) {
	root := t.TempDir()
	q6Write(t, root, map[string]string{"a/x.py": "x = 1\n", "b/y.py": "y = 2\n", "top.py": "t = 3\n"})
	m, err := boxPlanManifestSub(context.Background(), root, "a", config.Default())
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Files) != 1 || m.Files[0].Path != "x.py" {
		t.Errorf("%+v", m.Files)
	}
}

// The steps read the folder only: a secret outside it is not scanned or reported, one inside is
// reported at a path relative to the folder, and the count is the folder's.
func TestSecretsStepReadsOnlyTheFolderItWasGiven(t *testing.T) {
	root := t.TempDir()
	q6Git(t, root, "init", "-q")
	tok := "ghp_" + strings.Repeat("aB3dE5gH7j", 3) + "abcdef"
	q6Write(t, root, map[string]string{
		"crates/app/main.py":  "TOKEN = \"" + tok + "\"\n",
		"crates/app/other.py": "x = 1\n",
		"crates/elsewhere.py": "TOKEN = \"" + tok + "\"\n",
		"top.py":              "TOKEN = \"" + tok + "\"\n",
	})
	q6Git(t, root, "add", "-A")
	q6Git(t, root, "commit", "-qm", "one")
	r := &assessBoxRun{w: &boxWire{cfg: config.Default()}, in: dashapi.BoxRunIn{Root: root, Subdir: "crates/app", Steps: []string{"secrets"}, Nonce: "0123456789abcdef"}}
	r.planUpload(context.Background(), nil, "")
	if r.scan.code != "" || r.m.Count != 2 {
		t.Fatalf("plan: %q count %d", r.scan.code, r.m.Count)
	}
	raw := r.runSecrets(context.Background())
	if !raw.Ran || raw.Files != 2 || len(raw.Findings) != 1 || raw.Findings[0].Path != "main.py" {
		t.Errorf("%+v", raw)
	}
	// Without the folder the same project reports all three.
	r2 := &assessBoxRun{w: &boxWire{cfg: config.Default()}, in: dashapi.BoxRunIn{Root: root, Steps: []string{"secrets"}, Nonce: "0123456789abcdef"}}
	r2.planUpload(context.Background(), nil, "")
	if raw2 := r2.runSecrets(context.Background()); len(raw2.Findings) != 3 {
		t.Errorf("the whole project: %+v", raw2.Findings)
	}
	// A folder that is gone by the time the run reads it never falls back to the whole project.
	r3 := &assessBoxRun{w: &boxWire{cfg: config.Default()}, in: dashapi.BoxRunIn{Root: root, Subdir: "crates/gone"}}
	if tr := r3.treeRoot(); strings.TrimSuffix(tr, string(filepath.Separator)) == root || !strings.HasPrefix(tr, root) {
		t.Errorf("tree root %q", tr)
	}
}
