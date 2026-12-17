package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/footprint"
)

func TestSampleFootprintReadsThisProcess(t *testing.T) {
	a := sampleFootprint(time.Now())
	if a.RSSBytes <= 0 {
		t.Fatalf("memory reading = %d", a.RSSBytes)
	}
	if runtime.GOOS != "linux" {
		return
	}
	// Burn a little CPU and write a little, and see both counters move.
	deadline := time.Now().Add(120 * time.Millisecond)
	x := 0
	for time.Now().Before(deadline) {
		x++
	}
	_ = x
	b := sampleFootprint(time.Now())
	if a.CPUSeconds < 0 || b.CPUSeconds <= a.CPUSeconds {
		t.Fatalf("CPU seconds did not advance: %v -> %v", a.CPUSeconds, b.CPUSeconds)
	}
	if b.WriteBytes < 0 {
		t.Fatalf("bytes written = %d on Linux", b.WriteBytes)
	}
}

func TestFootprintBudgetsFromConfig(t *testing.T) {
	b := footprintBudgets(config.Default().Protect)
	if b.CPUPercent != 100 || b.MemoryBytes != 2048<<20 || b.WriteBytesPerHour != 3072<<20 {
		t.Fatalf("budgets = %+v", b)
	}
}

func TestFootprintActorLevels(t *testing.T) {
	dir := t.TempDir()
	before := runtime.GOMAXPROCS(0)
	if before < 2 {
		runtime.GOMAXPROCS(2)
		before = 2
	}
	t.Cleanup(func() { runtime.GOMAXPROCS(before); daemonFootprintParked.Store(false) })
	restarts := 0
	a := &footprintActor{stateDir: dir, restart: func() error { restarts++; return nil }}
	now := time.Now()

	a.apply(footprint.Polite, false, now)
	if runtime.GOMAXPROCS(0) != 1 || daemonFootprintParked.Load() {
		t.Fatalf("polite: procs=%d parked=%v", runtime.GOMAXPROCS(0), daemonFootprintParked.Load())
	}
	a.apply(footprint.SafeMode, false, now)
	if !daemonFootprintParked.Load() || !captureParked() {
		t.Fatal("safe mode must park capture")
	}
	if why := a.apply(footprint.Restart, true, now); why != "" || restarts != 1 {
		t.Fatalf("restart: why=%q restarts=%d", why, restarts)
	}
	// A second restart soon after is held back, and says why.
	if why := a.apply(footprint.Restart, true, now.Add(time.Hour)); !strings.Contains(why, "in a loop") || restarts != 1 {
		t.Fatalf("second restart: why=%q restarts=%d", why, restarts)
	}
	a.apply(footprint.Polite, false, now)
	if daemonFootprintParked.Load() || runtime.GOMAXPROCS(0) != 1 {
		t.Fatal("stepping down to polite must resume capture and stay on one core")
	}
	a.apply(footprint.Normal, false, now)
	if runtime.GOMAXPROCS(0) != before {
		t.Fatalf("normal must give the cores back: %d, want %d", runtime.GOMAXPROCS(0), before)
	}
}

func TestFootprintRestartWaitsForOpenTerminals(t *testing.T) {
	live := func() int { return 2 }
	storeRecoveryLiveTerminals.Store(&live)
	t.Cleanup(func() {
		storeRecoveryLiveTerminals.Store(nil)
		daemonFootprintParked.Store(false)
		runtime.GOMAXPROCS(runtime.NumCPU())
	})
	restarts := 0
	a := &footprintActor{stateDir: t.TempDir(), restart: func() error { restarts++; return nil }}
	if why := a.apply(footprint.Restart, true, time.Now()); !strings.Contains(why, "terminals") || restarts != 0 {
		t.Fatalf("why=%q restarts=%d", why, restarts)
	}
}

func TestFootprintStatusRoundTripAndDiagnosisPrune(t *testing.T) {
	dir := t.TempDir()
	writeFootprintStatus(dir, footprintStatus{At: time.Now(), Level: "polite", Acting: true, Findings: []string{"x"}})
	if st, ok := readFootprintStatus(dir); !ok || st.Level != "polite" || len(st.Findings) != 1 {
		t.Fatalf("status = %+v, %v", st, ok)
	}
	root := filepath.Join(dir, "footprint-diagnosis")
	for _, n := range []string{"20261201T000000Z", "20261202T000000Z", "20261203T000000Z", "20261204T000000Z"} {
		if err := os.MkdirAll(filepath.Join(root, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pruneFootprintDiagnoses(root, 2)
	left, _ := os.ReadDir(root)
	if len(left) != 2 || left[0].Name() != "20261203T000000Z" {
		t.Fatalf("left = %v", left)
	}
}

func TestTakeFootprintDumpsSeesGoroutines(t *testing.T) {
	dumps := takeFootprintDumps(t.Context(), 2, time.Millisecond)
	if len(dumps) != 2 || !strings.Contains(dumps[0], "goroutine ") {
		t.Fatalf("dumps = %d", len(dumps))
	}
	d := footprint.Diagnose(dumps, observerModule, "takeFootprintDumps", 3)
	if d.Goroutines == 0 {
		t.Fatalf("diagnosis = %+v", d)
	}
}

// The weekly database copy is a write the daemon makes on purpose; it does
// not count against the limit on what the daemon writes in an hour.
func TestPlannedWritesAreNotJudged(t *testing.T) {
	before := footprintPlannedWriteBytes.Load()
	t.Cleanup(func() { footprintPlannedWriteBytes.Store(before) })
	footprintPlannedWriteBytes.Store(0)

	// A copy made through snapshotAsPlannedWrite is recorded at the size of
	// the file it wrote.
	pf := newProtectFixture(t, "")
	dest := filepath.Join(pf.base, "copy.db")
	if err := snapshotAsPlannedWrite(context.Background(), pf.lifeline, dest); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dest)
	if err != nil {
		t.Fatal(err)
	}
	if got := footprintPlannedWriteBytes.Load(); got != fi.Size() || got == 0 {
		t.Fatalf("planned bytes = %d, want the copy's size %d", got, fi.Size())
	}
	footprintPlannedWriteBytes.Store(4096)
	for _, c := range []struct{ in, want int64 }{{10000, 5904}, {4096, 0}, {100, 0}, {-1, -1}} {
		if got := withoutPlannedWrites(footprint.Sample{WriteBytes: c.in}).WriteBytes; got != c.want {
			t.Errorf("withoutPlannedWrites(%d) = %d, want %d", c.in, got, c.want)
		}
	}

	// A governor that sees a 4 GB copy inside one hour, with the copy taken
	// out, stays at normal.
	const gb = int64(1) << 30
	footprintPlannedWriteBytes.Store(4 * gb)
	start := time.Unix(1_800_000_000, 0)
	gov := footprint.New(footprint.Budgets{WriteBytesPerHour: 3 * gb}, start)
	for i := 0; i <= 40; i++ {
		raw := int64(i) * (10 << 20) // ordinary writes: 10 MB a minute
		if i >= 20 {
			raw += 4 * gb // the copy lands at minute 20
		}
		s := footprint.Sample{At: start.Add(time.Duration(i) * time.Minute), CPUSeconds: -1, RSSBytes: -1, WriteBytes: raw}
		if i < 20 {
			// Before the copy is recorded nothing is taken out.
			footprintPlannedWriteBytes.Store(0)
		} else {
			footprintPlannedWriteBytes.Store(4 * gb)
		}
		if d := gov.Observe(withoutPlannedWrites(s)); d.Level != footprint.Normal {
			t.Fatalf("minute %d: level %s, findings %+v", i, d.Level, d.Findings)
		}
	}
}
