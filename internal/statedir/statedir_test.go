package statedir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

func TestClassifyTable(t *testing.T) {
	cases := []struct {
		name string
		f    Facts
		want Verdict
	}{
		{"nothing exists", Facts{}, Missing},
		{"wanted is a directory", Facts{Exists: true, IsWanted: true, TargetExists: true, TargetIsDir: true}, OK},
		{"wanted is a symlink to a directory", Facts{Exists: true, IsWanted: true, IsSymlink: true, TargetExists: true, TargetIsDir: true}, OK},
		{"wanted is a dangling symlink", Facts{Exists: true, IsWanted: true, IsSymlink: true}, DanglingSymlink},
		{"ancestor is a dangling symlink", Facts{Exists: true, IsSymlink: true}, DanglingSymlink},
		{"wanted is a file", Facts{Exists: true, IsWanted: true, TargetExists: true}, NotDirectory},
		{"ancestor is a file", Facts{Exists: true, TargetExists: true}, NotDirectory},
		{"wanted is a symlink to a file", Facts{Exists: true, IsWanted: true, IsSymlink: true, TargetExists: true}, NotDirectory},
		{"ancestor directory exists", Facts{Exists: true, TargetExists: true, TargetIsDir: true}, Missing},
		{"permission error", Facts{Err: fs.ErrPermission}, NotPermitted},
		{"read-only error", Facts{Err: syscall.EROFS}, ReadOnly},
		{"unnamed error", Facts{Err: errors.New("boom")}, Unknown},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Classify(c.f); got != c.want {
				t.Fatalf("Classify(%+v) = %q, want %q", c.f, got, c.want)
			}
		})
	}
}

func TestClassifyError(t *testing.T) {
	cases := []struct {
		err  error
		want Verdict
	}{
		{nil, OK},
		{syscall.EROFS, ReadOnly},
		{syscall.ENOSPC, NoSpace},
		{syscall.EDQUOT, NoSpace},
		{fmt.Errorf("wrapped: %w", syscall.EACCES), NotPermitted},
		{syscall.ENOTDIR, NotDirectory},
		{&fs.PathError{Op: "open", Path: "x", Err: syscall.ENOENT}, Missing},
		{errors.New("other"), Unknown},
	}
	for _, c := range cases {
		if got := ClassifyError(c.err); got != c.want {
			t.Errorf("ClassifyError(%v) = %q, want %q", c.err, got, c.want)
		}
	}
}

// Every verdict a caller cannot proceed on must come with a remedy, and the
// two it can proceed on must not nag.
func TestEveryBlockingVerdictHasARemedy(t *testing.T) {
	all := []Verdict{OK, Missing, DanglingSymlink, NotDirectory, NotPermitted, ReadOnly, NoSpace, Unknown}
	for _, v := range all {
		r := Report{Wanted: "/w", At: "/w", Verdict: v, LinkTarget: "/t"}
		if r.Summary() == "" {
			t.Errorf("%s: empty summary", v)
		}
		blocking := v != OK && v != Missing
		if blocking && r.Remedy() == "" {
			t.Errorf("%s: a blocking verdict needs a remedy", v)
		}
		if !blocking && r.Remedy() != "" {
			t.Errorf("%s: a usable verdict must not carry a remedy", v)
		}
	}
}

func symlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks need a privilege on Windows: %v", err)
		}
		t.Fatal(err)
	}
}

func TestInspectAndEnsure(t *testing.T) {
	t.Run("existing directory", func(t *testing.T) {
		d := t.TempDir()
		if r := Inspect(d); r.Verdict != OK {
			t.Fatalf("verdict = %q", r.Verdict)
		}
		if err := Ensure(d, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing nested directory is created", func(t *testing.T) {
		d := filepath.Join(t.TempDir(), "a", "b")
		if r := Inspect(d); r.Verdict != Missing {
			t.Fatalf("verdict = %q", r.Verdict)
		}
		if err := Ensure(d, 0o700); err != nil {
			t.Fatal(err)
		}
		if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
			t.Fatalf("not created: %v", err)
		}
	})
	// The 2026-12-08 incident: the state directory is a symlink and its
	// target was deleted.
	t.Run("dangling symlink is refused with the target named", func(t *testing.T) {
		base := t.TempDir()
		target := filepath.Join(base, "home_tmp", ".observer")
		link := filepath.Join(base, ".observer")
		symlinkOrSkip(t, target, link)
		r := Inspect(link)
		if r.Verdict != DanglingSymlink || r.At != link || r.LinkTarget != target {
			t.Fatalf("report = %+v", r)
		}
		err := Ensure(link, 0o700)
		e, ok := AsError(err)
		if !ok {
			t.Fatalf("want *Error, got %v", err)
		}
		msg := e.Error()
		for _, want := range []string{link, target, "does not exist", "rm "} {
			if !strings.Contains(msg, want) {
				t.Errorf("message %q lacks %q", msg, want)
			}
		}
		if strings.Contains(msg, "file exists") {
			t.Errorf("message must not repeat mkdir's misleading text: %q", msg)
		}
		if _, lerr := os.Lstat(target); !errors.Is(lerr, fs.ErrNotExist) {
			t.Fatalf("Ensure must not create the link's target: %v", lerr)
		}
	})
	t.Run("dangling symlink in an ancestor", func(t *testing.T) {
		base := t.TempDir()
		link := filepath.Join(base, "state")
		symlinkOrSkip(t, filepath.Join(base, "gone"), link)
		r := Inspect(filepath.Join(link, "sub", "dir"))
		if r.Verdict != DanglingSymlink || r.At != link {
			t.Fatalf("report = %+v", r)
		}
	})
	t.Run("symlink to a live directory is fine", func(t *testing.T) {
		base := t.TempDir()
		real := filepath.Join(base, "real")
		if err := os.Mkdir(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		symlinkOrSkip(t, real, link)
		if err := Ensure(link, 0o700); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a file in the way", func(t *testing.T) {
		base := t.TempDir()
		f := filepath.Join(base, "state")
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if r := Inspect(f); r.Verdict != NotDirectory {
			t.Fatalf("verdict = %q", r.Verdict)
		}
		r := Inspect(filepath.Join(f, "sub"))
		if r.Verdict != NotDirectory || r.At != f {
			t.Fatalf("report = %+v", r)
		}
		if err := Ensure(filepath.Join(f, "sub"), 0o700); err == nil {
			t.Fatal("want an error")
		}
	})
	t.Run("a directory this user may not write to", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs POSIX permissions and a non-root user")
		}
		base := t.TempDir()
		locked := filepath.Join(base, "locked")
		if err := os.Mkdir(locked, 0o500); err != nil {
			t.Fatal(err)
		}
		err := Ensure(filepath.Join(locked, "state"), 0o700)
		e, ok := AsError(err)
		if !ok || e.Report.Verdict != NotPermitted {
			t.Fatalf("want NotPermitted, got %v", err)
		}
		if !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("the cause must stay reachable: %v", err)
		}
	})
}

func TestDisposableSegment(t *testing.T) {
	cases := []struct {
		path string
		seg  string
		ok   bool
	}{
		{"/home/u/.observer", "", false},
		{"/home/u/scripts/home_tmp/u/.observer", "home_tmp", true},
		{"/tmp/observer", "tmp", true},
		{"/var/TEMP/x", "TEMP", true},
		{"/home/u/tmp-build/state", "tmp-build", true},
		{"/home/u/my.tmp/state", "my.tmp", true},
		{"/home/u/attempt/template/state", "", false},
		{"/home/u/.local/state/observer", "", false},
	}
	for _, c := range cases {
		seg, ok := DisposableSegment(c.path)
		if seg != c.seg || ok != c.ok {
			t.Errorf("DisposableSegment(%q) = %q, %v; want %q, %v", c.path, seg, ok, c.seg, c.ok)
		}
	}
}
