package storehealth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/statedir"
)

func okDir() statedir.Report { return statedir.Report{Verdict: statedir.OK} }

func TestJudgeTable(t *testing.T) {
	good := Facts{Dir: okDir(), DBExists: true, IdentityKnown: true, DBSameFile: true}
	cases := []struct {
		name   string
		f      Facts
		streak int
		want   Verdict
	}{
		{"all well", good, 0, Verdict{Healthy, CauseNone}},
		{"directory is a dangling symlink", Facts{Dir: statedir.Report{Verdict: statedir.DanglingSymlink}}, 0, Verdict{Unavailable, CauseStateDir}},
		{"directory was removed", Facts{Dir: statedir.Report{Verdict: statedir.Missing}}, 0, Verdict{Unavailable, CauseStateDir}},
		{"database file removed", Facts{Dir: okDir()}, 0, Verdict{Unavailable, CauseDatabaseMissing}},
		{"database file replaced", Facts{Dir: okDir(), DBExists: true, IdentityKnown: true}, 0, Verdict{Unavailable, CauseDatabaseReplaced}},
		{"identity unknown is not a replacement", Facts{Dir: okDir(), DBExists: true}, 0, Verdict{Healthy, CauseNone}},
		{"errors below the threshold", good, 2, Verdict{Healthy, CauseNone}},
		{"errors at the threshold", good, 3, Verdict{Degraded, CauseStoreErrors}},
		{"a missing file outranks its own errors", Facts{Dir: okDir()}, 50, Verdict{Unavailable, CauseDatabaseMissing}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := Judge(c.f, c.streak, 3); got != c.want {
				t.Fatalf("Judge = %+v, want %+v", got, c.want)
			}
		})
	}
}

type sqliteErr struct{ code int }

func (e sqliteErr) Error() string { return fmt.Sprintf("sqlite (%d)", e.code) }
func (e sqliteErr) Code() int     { return e.code }

func TestClassifyError(t *testing.T) {
	cases := []struct {
		err  error
		want ErrorClass
	}{
		{nil, ErrorIgnored},
		{context.Canceled, ErrorIgnored},
		{fmt.Errorf("store.GetCursor: %w", context.DeadlineExceeded), ErrorIgnored},
		{errors.New("plain"), ErrorIgnored},
		{sqliteErr{5}, ErrorContention},
		{sqliteErr{6}, ErrorContention},
		{sqliteErr{5 | 1<<8}, ErrorContention},
		{fmt.Errorf("store.GetCursor: %w", sqliteErr{14}), ErrorFailing},
		{sqliteErr{8}, ErrorFailing},
		{sqliteErr{10 | 6<<8}, ErrorFailing},
		{sqliteErr{13}, ErrorFailing},
		{sqliteErr{1}, ErrorIgnored},
	}
	for _, c := range cases {
		if got := ClassifyError(c.err); got != c.want {
			t.Errorf("ClassifyError(%v) = %d, want %d", c.err, got, c.want)
		}
	}
}

// One fault is one notification, however many probes and errors repeat it.
func TestMonitorReportsEachChangeOnce(t *testing.T) {
	clock := time.Unix(1000, 0)
	m := New(Options{Now: func() time.Time { return clock }, ErrorThreshold: 3})
	var changes []string
	m.Subscribe(func(prev, cur Snapshot) {
		changes = append(changes, string(prev.State)+"->"+string(cur.State)+":"+string(cur.Cause))
	})
	good := Facts{DBPath: "/s/observer.db", Dir: okDir(), DBExists: true, IdentityKnown: true, DBSameFile: true}
	gone := Facts{DBPath: "/s/observer.db", Dir: statedir.Report{Wanted: "/s", At: "/s", Verdict: statedir.DanglingSymlink, LinkTarget: "/t"}}

	m.ObserveProbe(good)
	if !m.Available() || len(changes) != 0 {
		t.Fatalf("healthy start: available=%v changes=%v", m.Available(), changes)
	}
	for i := 0; i < 5; i++ {
		clock = clock.Add(time.Second)
		m.ObserveProbe(gone)
		m.ObserveError(sqliteErr{14})
	}
	if m.Available() {
		t.Fatal("a lost state directory must park the store")
	}
	snap := m.Snapshot()
	if snap.Cause != CauseStateDir || !strings.Contains(snap.Summary, "/t") {
		t.Fatalf("snapshot = %+v", snap)
	}
	if !snap.Since.Equal(time.Unix(1001, 0)) {
		t.Fatalf("Since must be the first sighting, got %v", snap.Since)
	}
	clock = clock.Add(time.Second)
	m.ObserveSuccess()
	m.ObserveProbe(good)
	m.ObserveProbe(good)
	want := []string{"healthy->unavailable:state_dir", "unavailable->healthy:"}
	if strings.Join(changes, ",") != strings.Join(want, ",") {
		t.Fatalf("changes = %v, want %v", changes, want)
	}
	if !m.Available() {
		t.Fatal("the store must come back when the probe is clean")
	}
}

func TestMonitorDegradesOnARunOfErrorsAndRecovers(t *testing.T) {
	m := New(Options{ErrorThreshold: 3})
	m.ObserveProbe(Facts{Dir: okDir(), DBExists: true})
	if m.ObserveError(sqliteErr{5}) {
		t.Fatal("lock contention is not evidence that the store is failing")
	}
	for i := 0; i < 3; i++ {
		if !m.ObserveError(sqliteErr{10}) {
			t.Fatal("an I/O error is evidence")
		}
	}
	if s := m.Snapshot(); s.State != Degraded || !m.Available() {
		t.Fatalf("want degraded and still available, got %+v", s)
	}
	m.ObserveSuccess()
	if s := m.Snapshot(); s.State != Healthy || s.ErrorStreak != 0 {
		t.Fatalf("one success ends the run: %+v", s)
	}
}

func TestNilMonitorIsHealthy(t *testing.T) {
	var m *Monitor
	if !m.Available() || m.Snapshot().State != Healthy || m.ObserveError(sqliteErr{14}) {
		t.Fatal("a nil monitor must read as healthy and ignore reports")
	}
	m.ObserveSuccess()
}
