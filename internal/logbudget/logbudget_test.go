package logbudget

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

func TestDecideTable(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := &state{opts: Options{Limit: 2, Window: time.Minute}, keys: map[key]*entry{}}
	k := key{slog.LevelWarn, "x"}
	steps := []struct {
		at   time.Duration
		want decision
	}{
		{0, decision{write: true}},
		{time.Second, decision{write: true}},
		{2 * time.Second, decision{notice: true}},
		{3 * time.Second, decision{}},
		{59 * time.Second, decision{}},
		{60 * time.Second, decision{write: true, heldBefore: 3}},
		{61 * time.Second, decision{write: true}},
		{62 * time.Second, decision{notice: true}},
		{10 * time.Minute, decision{write: true, heldBefore: 1}},
		{20 * time.Minute, decision{write: true}},
	}
	for i, st := range steps {
		if got := s.decide(k, t0.Add(st.at)); got != st.want {
			t.Fatalf("step %d at %v: got %+v, want %+v", i, st.at, got, st.want)
		}
	}
}

func newTestLogger(buf *bytes.Buffer, opts Options) *slog.Logger {
	base := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})
	return slog.New(Wrap(base, opts))
}

// The flood of 2026-12-08 in miniature: the same warning with a different
// path each time.
func TestAFloodIsCappedAndCounted(t *testing.T) {
	now := time.Unix(1000, 0)
	var buf bytes.Buffer
	log := newTestLogger(&buf, Options{Limit: 3, Window: time.Minute, Now: func() time.Time { return now }})
	for i := 0; i < 1000; i++ {
		log.Warn("watcher.Watch: process failed", "path", i)
	}
	log.Warn("something else", "n", 1)
	out := buf.String()
	if n := strings.Count(out, `msg="watcher.Watch: process failed"`); n != 3 {
		t.Fatalf("the line was written %d times, want 3\n%s", n, out)
	}
	if n := strings.Count(out, "further repeats in this window are held back"); n != 1 {
		t.Fatalf("want one notice, got %d", n)
	}
	if !strings.Contains(out, `msg="something else"`) {
		t.Fatal("a different line must not be affected")
	}
	now = now.Add(2 * time.Minute)
	log.Warn("watcher.Watch: process failed", "path", "later")
	out = buf.String()
	if !strings.Contains(out, "held_back=997") {
		t.Fatalf("the count of held-back repeats is missing:\n%s", out)
	}
	if !strings.Contains(out, "path=later") {
		t.Fatal("the line itself is written again in a new window")
	}
}

func TestLevelsAreCountedApartAndDebugIsNeverHeld(t *testing.T) {
	now := time.Unix(1000, 0)
	var buf bytes.Buffer
	log := newTestLogger(&buf, Options{Limit: 1, Now: func() time.Time { return now }})
	for i := 0; i < 5; i++ {
		log.Debug("tick")
	}
	log.Info("same words")
	log.Error("same words")
	out := buf.String()
	if n := strings.Count(out, "msg=tick"); n != 5 {
		t.Fatalf("debug lines written %d times, want 5", n)
	}
	if n := strings.Count(out, `msg="same words"`); n != 2 {
		t.Fatalf("the same words at two levels are two lines, got %d", n)
	}
}

func TestChildLoggersShareTheCount(t *testing.T) {
	now := time.Unix(1000, 0)
	var buf bytes.Buffer
	log := newTestLogger(&buf, Options{Limit: 2, Now: func() time.Time { return now }})
	a, b := log.With("loop", "a"), log.WithGroup("g")
	a.Warn("x")
	b.Warn("x")
	log.Warn("x")
	if n := strings.Count(buf.String(), "msg=x"); n != 2 {
		t.Fatalf("want 2 lines across the logger and its children, got %d", n)
	}
}

func TestLimitZeroIsOff(t *testing.T) {
	base := slog.NewTextHandler(&bytes.Buffer{}, nil)
	if Wrap(base, Options{}) != slog.Handler(base) {
		t.Fatal("a zero limit must return the handler unchanged")
	}
}

// Two loggers built separately over one budget, as the daemon's loops are.
func TestOneBudgetAcrossSeparatelyBuiltLoggers(t *testing.T) {
	now := time.Unix(1000, 0)
	var buf bytes.Buffer
	b := New(Options{Limit: 2, Now: func() time.Time { return now }})
	mk := func() *slog.Logger { return slog.New(b.Wrap(slog.NewTextHandler(&buf, nil))) }
	l1, l2 := mk(), mk()
	for i := 0; i < 10; i++ {
		l1.Warn("x")
		l2.Warn("x")
	}
	if n := strings.Count(buf.String(), "msg=x"); n != 2 {
		t.Fatalf("want 2 lines across both loggers, got %d", n)
	}
	var nilBudget *Budget
	h := slog.NewTextHandler(&buf, nil)
	if nilBudget.Wrap(h) != slog.Handler(h) {
		t.Fatal("a nil budget must return the handler unchanged")
	}
}
