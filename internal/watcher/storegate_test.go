package watcher

import (
	"errors"
	"testing"
	"time"
)

func TestBackoffDelayTable(t *testing.T) {
	cases := []struct {
		n    int
		want time.Duration
	}{
		{0, 0},
		{1, 5 * time.Second},
		{2, 10 * time.Second},
		{3, 20 * time.Second},
		{6, 160 * time.Second},
		{7, 5 * time.Minute},
		{50, 5 * time.Minute},
	}
	for _, c := range cases {
		if got := backoffDelay(c.n); got != c.want {
			t.Errorf("backoffDelay(%d) = %v, want %v", c.n, got, c.want)
		}
	}
}

func TestFailBackoff(t *testing.T) {
	var b failBackoff
	now := time.Unix(1000, 0)
	if b.blocked("/f", now) {
		t.Fatal("a file with no failures is not blocked")
	}
	if d := b.failed("/f", now); d != 5*time.Second {
		t.Fatalf("first delay = %v", d)
	}
	if !b.blocked("/f", now.Add(4*time.Second)) {
		t.Fatal("blocked inside the delay")
	}
	if b.blocked("/f", now.Add(5*time.Second)) {
		t.Fatal("free once the delay has passed")
	}
	if d := b.failed("/f", now.Add(5*time.Second)); d != 10*time.Second {
		t.Fatalf("second delay = %v", d)
	}
	if b.blocked("/other", now) {
		t.Fatal("another file is not affected")
	}
	b.succeeded("/f")
	if b.blocked("/f", now.Add(6*time.Second)) {
		t.Fatal("a success clears the delay")
	}
	if d := b.failed("/f", now); d != 5*time.Second {
		t.Fatalf("the count restarts after a success, got %v", d)
	}
}

func TestQuietSkip(t *testing.T) {
	if !quietSkip(ErrStoreParked) || !quietSkip(ErrBackingOff) {
		t.Fatal("both deliberate skips are quiet")
	}
	if quietSkip(nil) {
		t.Fatal("nil is not a skip")
	}
}

// A file whose pass keeps failing is read once per retry delay, not once
// per tick. On 2026-12-08 the same bytes were parsed on every tick for six
// days because nothing remembered that the last pass had failed.
func TestProcessFileBacksOffAFailingFile(t *testing.T) {
	root := t.TempDir()
	a := &budgetFakeAdapter{name: "fake", root: root, mode: budgetFakeError}
	w, _ := newBudgetCaptureTestWatcher(t, Options{}, a)
	path := writeBudgetSource(t, root, "x")
	var faults int
	w.SetStoreGate(StoreGate{Fault: func(error) { faults++ }})

	ctx := t.Context()
	if err := w.processFile(ctx, a, path, false); err == nil || quietSkip(err) {
		t.Fatalf("the first pass must fail loudly, got %v", err)
	}
	for i := 0; i < 100; i++ {
		if err := w.processFile(ctx, a, path, false); !errors.Is(err, ErrBackingOff) {
			t.Fatalf("pass %d: want ErrBackingOff, got %v", i, err)
		}
	}
	if a.parseCalls != 1 {
		t.Fatalf("the file was parsed %d times in 101 passes, want 1", a.parseCalls)
	}
	if faults != 1 {
		t.Fatalf("the store-health owner was told %d times, want 1", faults)
	}
	// A person asking for this file now is not made to wait.
	if err := w.processFile(ctx, a, path, true); err == nil || quietSkip(err) {
		t.Fatalf("a forced pass must run, got %v", err)
	}
	if a.parseCalls != 2 {
		t.Fatalf("forced pass did not parse: %d", a.parseCalls)
	}
}

func TestProcessFileReadsNothingWhileTheStoreIsParked(t *testing.T) {
	root := t.TempDir()
	a := &budgetFakeAdapter{name: "fake", root: root}
	w, _ := newBudgetCaptureTestWatcher(t, Options{}, a)
	path := writeBudgetSource(t, root, "x")
	parked := true
	w.SetStoreGate(StoreGate{Parked: func() bool { return parked }})

	ctx := t.Context()
	for _, force := range []bool{false, true} {
		if err := w.processFile(ctx, a, path, force); !errors.Is(err, ErrStoreParked) {
			t.Fatalf("force=%v: want ErrStoreParked, got %v", force, err)
		}
	}
	if a.parseCalls != 0 {
		t.Fatalf("a parked store must not cost a parse, got %d", a.parseCalls)
	}
	// The store comes back: the file is read from where its cursor was.
	parked = false
	if err := w.processFile(ctx, a, path, false); err != nil {
		t.Fatal(err)
	}
	if a.parseCalls != 1 || a.lastOffset != 0 {
		t.Fatalf("after the store is back: parseCalls=%d offset=%d", a.parseCalls, a.lastOffset)
	}
}
