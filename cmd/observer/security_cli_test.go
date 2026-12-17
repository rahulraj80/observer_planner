//go:build !sbo_omit_security

package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/secposture"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/store"
)

// TestPrintSecurityStatusShortHash: a project hash shorter than the
// 12-character prefix prints whole instead of panicking (audit P-002
// finding 10).
func TestPrintSecurityStatusShortHash(t *testing.T) {
	var b bytes.Buffer
	printSecurityStatus(&b, securityStatusReport{Module: "active", RulePack: "x", Projects: []securityProjectState{
		{ProjectRootHash: "abc", State: "unknown", Reason: "posture_missing"},
		{ProjectRootHash: strings.Repeat("f", 64), State: "blocking", Reason: "blocking_findings", Blocking: 2},
	}})
	out := b.String()
	if !strings.Contains(out, "  abc  unknown") || !strings.Contains(out, "  ffffffffffff  blocking (blocking_findings), 2 blocking") {
		t.Fatalf("status text:\n%s", out)
	}
}

// TestSecurityDirtyDetail: doctor's dirty-marker line for a missing
// directory, a healthy one and one with an unreadable marker.
func TestSecurityDirtyDetail(t *testing.T) {
	l := secposture.Layout{Dir: filepath.Join(t.TempDir(), secposture.DirName)}
	now := time.Now()
	if line, warn := securityDirtyDetail(l, now); warn || !strings.Contains(line, "none yet") {
		t.Fatalf("missing: %q %v", line, warn)
	}
	if err := secposture.RaiseDirty(l, secposture.ProjectRootHash("/p")); err != nil {
		t.Fatal(err)
	}
	if line, warn := securityDirtyDetail(l, now); warn || line != "dirty markers: 1 (1 raised in the last 24 h)" {
		t.Fatalf("healthy: %q %v", line, warn)
	}
	if err := os.Mkdir(l.DirtyPath(secposture.ProjectRootHash("/q")), 0o700); err != nil {
		t.Fatal(err)
	}
	if line, warn := securityDirtyDetail(l, now); !warn || !strings.Contains(line, "1 not a readable counter") {
		t.Fatalf("unreadable: %q %v", line, warn)
	}
}

func TestReadSecurityStatusIncludesDiskOnlyPosture(t *testing.T) {
	n := newGate5Repos(t)
	n.writePostureFor(t, n.other, func(f *secposture.File) {
		f.QuickScanAvailable = true
	})
	database, err := db.Open(context.Background(), db.Options{Path: filepath.Join(t.TempDir(), "observer.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	rep, err := readSecurityStatus(context.Background(), n.cfgPath, store.New(database))
	if err != nil {
		t.Fatal(err)
	}
	wantHash := secposture.ProjectRootHash(n.other)
	found := false
	for _, p := range rep.Projects {
		if p.ProjectRootHash == wantHash && p.State == "clean" {
			found = true
		}
	}
	if !found {
		t.Fatalf("disk-only posture %s not found in readSecurityStatus: %+v", wantHash, rep.Projects)
	}
	if !rep.quickScanReady {
		t.Fatalf("rep.quickScanReady = false, want true when signed posture has QuickScanAvailable")
	}
}
