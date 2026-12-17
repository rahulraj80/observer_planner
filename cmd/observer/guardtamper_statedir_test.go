package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/guardposture"
	"github.com/marmutapp/superbased-observer/internal/statedir"
)

// TestGuardWriterDoesNotCallALostStateDirTamper is the 2026-12-08 incident:
// the state directory was a symlink and its target was deleted under the
// running daemon. The posture writer then queued "guard-org-lock.json was
// changed or removed outside the daemon" every 15 seconds, when the truth
// was that its own directory was gone. It must report the directory and
// queue no tamper.
func TestGuardWriterDoesNotCallALostStateDirTamper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need a privilege on Windows")
	}
	base := t.TempDir()
	real := filepath.Join(base, "home_tmp", ".observer")
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, ".observer")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	cp := filepath.Join(link, "config.toml")
	w := &guardPostureWriter{}
	if _, err := w.publish(cp, guardposture.Posture{OrgLock: true, WrittenAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	lock := guardposture.OrgLock{Managed: true, Floor: guardposture.GuardFloor{Enabled: true, Mode: "enforce"}, WrittenAt: time.Now()}
	if _, err := w.publishLock(cp, lock); err != nil {
		t.Fatal(err)
	}

	// Another program deletes the link's target.
	if err := os.RemoveAll(filepath.Join(base, "home_tmp")); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 3; i++ {
		_, perr := w.publish(cp, guardposture.Posture{OrgLock: true, WrittenAt: time.Now()})
		_, lerr := w.publishLock(cp, lock)
		for name, err := range map[string]error{"publish": perr, "publishLock": lerr} {
			e, ok := statedir.AsError(err)
			if !ok || e.Report.Verdict != statedir.DanglingSymlink {
				t.Fatalf("%s: want a dangling-symlink state directory error, got %v", name, err)
			}
			if !strings.Contains(err.Error(), real) {
				t.Fatalf("%s: the error must name the deleted target %s: %v", name, real, err)
			}
		}
	}
	if got := w.takeTampers(); len(got) != 0 {
		t.Fatalf("posture tampers queued for a lost directory: %v", got)
	}
	if got := w.takeExtraTampers(); len(got) != 0 {
		t.Fatalf("org lock tampers queued for a lost directory: %v", got)
	}

	// The directory comes back empty (the person recreated the target): now
	// the files really are missing, which the writer repairs and reports,
	// as it always did.
	if err := os.MkdirAll(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := w.publish(cp, guardposture.Posture{OrgLock: true, WrittenAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := w.takeTampers(); len(got) == 0 {
		t.Fatal("files missing from a usable directory must still be reported and repaired")
	}
}
