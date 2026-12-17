package storehealth

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/marmutapp/superbased-observer/internal/statedir"
)

// State is how usable the store is.
type State string

// The states.
const (
	// Healthy: the database is where it was opened and answers.
	Healthy State = "healthy"
	// Degraded: the database is in place but store calls keep failing.
	// Work goes on; the fault is reported.
	Degraded State = "degraded"
	// Unavailable: the database this process opened is no longer at its
	// path. Store-dependent work is parked.
	Unavailable State = "unavailable"
)

// Cause says why the state is not healthy.
type Cause string

// The causes.
const (
	CauseNone Cause = ""
	// CauseStateDir: the directory holding the database cannot be used.
	CauseStateDir Cause = "state_dir"
	// CauseDatabaseMissing: the directory is there, the database file is not.
	CauseDatabaseMissing Cause = "database_missing"
	// CauseDatabaseReplaced: a different file now sits at the database path.
	CauseDatabaseReplaced Cause = "database_replaced"
	// CauseStoreErrors: the file is in place and store calls keep failing.
	CauseStoreErrors Cause = "store_errors"
)

// Facts is what one probe saw. Gathered by the daemon; Judge reads nothing.
type Facts struct {
	// DBPath is the database file's path, for the messages.
	DBPath string
	// Dir is the verdict on the directory that holds the database.
	Dir statedir.Report
	// DBExists: a file is at the database path.
	DBExists bool
	// IdentityKnown: this process recorded which file it opened at start.
	IdentityKnown bool
	// DBSameFile: the file at the path is the one opened at start. Only
	// meaningful when DBExists and IdentityKnown.
	DBSameFile bool
}

// Verdict is Judge's answer.
type Verdict struct {
	State State
	Cause Cause
}

// rule is one row of the table; the first row that matches wins.
type rule struct {
	name    string
	match   func(f Facts, streak, threshold int) bool
	verdict Verdict
}

// rules is walked top-down. The filesystem rows come first: when the file
// is gone, the run of errors it causes is a symptom and is not reported as
// a second fault.
var rules = []rule{
	{"the state directory cannot be used", func(f Facts, _, _ int) bool { return !f.Dir.Verdict.Usable() }, Verdict{Unavailable, CauseStateDir}},
	{"the database file is gone", func(f Facts, _, _ int) bool { return !f.DBExists }, Verdict{Unavailable, CauseDatabaseMissing}},
	{"another file is at the database path", func(f Facts, _, _ int) bool { return f.IdentityKnown && !f.DBSameFile }, Verdict{Unavailable, CauseDatabaseReplaced}},
	{"store calls keep failing", func(_ Facts, streak, threshold int) bool { return threshold > 0 && streak >= threshold }, Verdict{Degraded, CauseStoreErrors}},
	{"nothing is wrong", func(Facts, int, int) bool { return true }, Verdict{Healthy, CauseNone}},
}

// Judge returns the verdict for one probe and the current run of
// consecutive store errors. threshold is how long that run must be before
// it counts; zero or less means errors never degrade.
func Judge(f Facts, errorStreak, threshold int) Verdict {
	for _, r := range rules {
		if r.match(f, errorStreak, threshold) {
			return r.verdict
		}
	}
	return Verdict{Healthy, CauseNone}
}

// ErrorClass sorts a store error.
type ErrorClass int

// The classes.
const (
	// ErrorIgnored: not evidence about the store (nil, a cancelled context).
	ErrorIgnored ErrorClass = iota
	// ErrorContention: another connection holds a lock. Normal under load.
	ErrorContention
	// ErrorFailing: the database could not be opened, read or written.
	ErrorFailing
)

// SQLite primary result codes this package acts on.
const (
	sqliteBusy     = 5
	sqliteLocked   = 6
	sqliteReadOnly = 8
	sqliteIOErr    = 10
	sqliteCorrupt  = 11
	sqliteFull     = 13
	sqliteCantOpen = 14
	sqliteNotADB   = 26
)

// ClassifyError sorts err. It recognises a SQLite error by the Code method
// the driver's error type carries, so this package imports no driver.
func ClassifyError(err error) ErrorClass {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return ErrorIgnored
	}
	var coded interface{ Code() int }
	if !errors.As(err, &coded) {
		return ErrorIgnored
	}
	switch coded.Code() & 0xff {
	case sqliteBusy, sqliteLocked:
		return ErrorContention
	case sqliteReadOnly, sqliteIOErr, sqliteCorrupt, sqliteFull, sqliteCantOpen, sqliteNotADB:
		return ErrorFailing
	}
	return ErrorIgnored
}

// Snapshot is the monitor's current answer, safe to copy and to show.
type Snapshot struct {
	State State
	Cause Cause
	// Summary says what is wrong in one sentence; empty when healthy.
	Summary string
	// Since is when the current state began.
	Since time.Time
	// ErrorStreak is the current run of consecutive failing store calls.
	ErrorStreak int
	// LastError is the text of the most recent failing store call.
	LastError string
}

// Available reports whether store-dependent work may run.
func (s Snapshot) Available() bool { return s.State != Unavailable }

// Options configures a Monitor.
type Options struct {
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// ErrorThreshold is the run of consecutive failing store calls that
	// makes a healthy store degraded. Zero means DefaultErrorThreshold.
	ErrorThreshold int
}

// DefaultErrorThreshold is the run of failing store calls that counts.
const DefaultErrorThreshold = 5

// Monitor holds the store's current verdict. The zero value is not usable;
// call New. All methods are safe for concurrent use.
type Monitor struct {
	now       func() time.Time
	threshold int

	unavailable atomic.Bool

	mu        sync.Mutex
	cur       Snapshot
	facts     Facts
	haveFacts bool
	subs      []func(prev, cur Snapshot)
}

// New returns a Monitor that reports healthy until told otherwise.
func New(opts Options) *Monitor {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ErrorThreshold == 0 {
		opts.ErrorThreshold = DefaultErrorThreshold
	}
	m := &Monitor{now: opts.Now, threshold: opts.ErrorThreshold}
	m.cur = Snapshot{State: Healthy, Since: opts.Now()}
	return m
}

// Subscribe registers fn to be called, outside the monitor's lock, each
// time the state or the cause changes. It is not called for a repeat of the
// same verdict.
func (m *Monitor) Subscribe(fn func(prev, cur Snapshot)) {
	m.mu.Lock()
	m.subs = append(m.subs, fn)
	m.mu.Unlock()
}

// Available reports whether store-dependent work may run. One atomic load:
// cheap enough for a per-file check in the watcher. A nil Monitor is always
// available, so a command that has no monitor needs no special case.
func (m *Monitor) Available() bool {
	if m == nil {
		return true
	}
	return !m.unavailable.Load()
}

// Snapshot returns the current answer. A nil Monitor is healthy.
func (m *Monitor) Snapshot() Snapshot {
	if m == nil {
		return Snapshot{State: Healthy}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}

// ObserveProbe records what a probe saw and returns the resulting snapshot.
func (m *Monitor) ObserveProbe(f Facts) Snapshot {
	m.mu.Lock()
	m.facts, m.haveFacts = f, true
	prev, cur, changed := m.rejudgeLocked()
	subs := m.subs
	m.mu.Unlock()
	notify(subs, prev, cur, changed)
	return cur
}

// ObserveError records the outcome of one store call. It returns true when
// the error is evidence that the store is failing, which is the caller's
// cue to probe now and not wait for the next interval.
func (m *Monitor) ObserveError(err error) bool {
	if m == nil {
		return false
	}
	class := ClassifyError(err)
	if class != ErrorFailing {
		return false
	}
	m.mu.Lock()
	m.cur.ErrorStreak++
	m.cur.LastError = err.Error()
	prev, cur, changed := m.rejudgeLocked()
	subs := m.subs
	m.mu.Unlock()
	notify(subs, prev, cur, changed)
	return true
}

// ObserveSuccess records that a store call worked, which ends a run of
// errors.
func (m *Monitor) ObserveSuccess() {
	if m == nil {
		return
	}
	m.mu.Lock()
	if m.cur.ErrorStreak == 0 {
		m.mu.Unlock()
		return
	}
	m.cur.ErrorStreak = 0
	prev, cur, changed := m.rejudgeLocked()
	subs := m.subs
	m.mu.Unlock()
	notify(subs, prev, cur, changed)
}

// rejudgeLocked applies the rule table to the latest facts and error run.
// Until the first probe there are no facts, and only the error run counts.
func (m *Monitor) rejudgeLocked() (prev, cur Snapshot, changed bool) {
	prev = m.cur
	f := m.facts
	if !m.haveFacts {
		f = Facts{Dir: statedir.Report{Verdict: statedir.OK}, DBExists: true}
	}
	v := Judge(f, m.cur.ErrorStreak, m.threshold)
	if v.State == prev.State && v.Cause == prev.Cause {
		return prev, m.cur, false
	}
	m.cur.State, m.cur.Cause = v.State, v.Cause
	m.cur.Since = m.now()
	m.cur.Summary = summarize(v, f, m.cur.LastError)
	m.unavailable.Store(v.State == Unavailable)
	return prev, m.cur, true
}

func notify(subs []func(prev, cur Snapshot), prev, cur Snapshot, changed bool) {
	if !changed {
		return
	}
	for _, fn := range subs {
		fn(prev, cur)
	}
}

// summarize says what is wrong in one sentence.
func summarize(v Verdict, f Facts, lastErr string) string {
	switch v.Cause {
	case CauseStateDir:
		return fmt.Sprintf("Observer's state directory is gone while the daemon is running: %s", f.Dir.Summary())
	case CauseDatabaseMissing:
		return fmt.Sprintf("Observer's database %s was deleted while the daemon is running", f.DBPath)
	case CauseDatabaseReplaced:
		return fmt.Sprintf("the file at %s is not the database this daemon opened: it was replaced while the daemon is running", f.DBPath)
	case CauseStoreErrors:
		return fmt.Sprintf("Observer's database keeps failing: %s", lastErr)
	}
	return ""
}
