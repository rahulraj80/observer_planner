package approvals

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/testsupport/importpin"
)

func TestPackageImports(t *testing.T) {
	t.Parallel()
	importpin.Check(t, importpin.Spec{
		Forbidden: []string{"database/sql", "net/http"},
		Reason:    "approvals is the pure approvals core; HTTP and SQL are its callers' (doc.go)",
	})
}

func TestIDsAndResolve(t *testing.T) {
	a, err := NewID(PrefixHeld)
	if err != nil || !strings.HasPrefix(a, "h-") || len(a) != 2+32 {
		t.Fatalf("NewID = %q, %v", a, err)
	}
	if got := Short(a); got != a[:2+ShortLen] {
		t.Fatalf("Short = %q", got)
	}
	ids := []string{"h-3f2a9c11aa", "h-3f2a9d22bb", "e-0011223344"}
	cases := []struct {
		typed, want string
		err         error
	}{
		{"h-3f2a9c", "h-3f2a9c11aa", nil},
		{"H-3F2A9C", "h-3f2a9c11aa", nil},
		{"h-3f2a9", "", ErrTooShort},
		{"h-3f2a9", "", ErrTooShort},
		{"h-3f2a9c11aa", "h-3f2a9c11aa", nil},
		{"h-ffffff", "", ErrNotFound},
		{"3f2a9c", "", ErrNotFound},
		{"e-001122", "e-0011223344", nil},
	}
	for _, c := range cases {
		got, err := Resolve(c.typed, ids)
		if got != c.want || err != c.err {
			t.Errorf("Resolve(%q) = %q, %v; want %q, %v", c.typed, got, err, c.want, c.err)
		}
	}
	if _, err := Resolve("h-3f2a9", append(ids, "h-3f2a9e")); err != ErrTooShort {
		t.Errorf("short prefix: %v", err)
	}
	if _, err := Resolve("h-3f2a9c", []string{"h-3f2a9c1", "h-3f2a9c2"}); err != ErrAmbiguous {
		t.Errorf("ambiguous: %v", err)
	}
}

func TestSpans(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		in      string
		span    Span
		lasting bool
		until   time.Time
	}{
		{"", SpanOnce, false, time.Time{}},
		{"once", SpanOnce, false, time.Time{}},
		{"1h", SpanHour, true, now.Add(time.Hour)},
		{"8H", SpanShift, true, now.Add(8 * time.Hour)},
		{"7d", SpanWeek, true, now.Add(7 * 24 * time.Hour)},
		{"always", SpanAlways, true, time.Time{}},
		{"project", SpanProject, true, time.Time{}},
	} {
		sp, err := ParseSpan(c.in)
		if err != nil || sp != c.span || sp.Lasting() != c.lasting || !sp.Until(now).Equal(c.until) || sp.Label() == "" {
			t.Errorf("ParseSpan(%q) = %q (%v) lasting %v until %v", c.in, sp, err, sp.Lasting(), sp.Until(now))
		}
	}
	if _, err := ParseSpan("forever"); err == nil {
		t.Error("an unknown span parsed")
	}
}

func TestExceptionsCoverRemoveAndPersist(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	s, err := Open(path, clock)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddException(Exception{Kind: "k", Span: SpanOnce}); err == nil {
		t.Fatal("a once span made an exception")
	}
	e, err := s.AddException(Exception{Kind: "k", KindLabel: "Connect", Subject: "node=https://n", Span: SpanHour, RequestID: "h-1", DecidedBy: "you", Via: "web"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Covering("k", "node=https://other", "", nil); ok {
		t.Fatal("covered another subject")
	}
	if _, ok := s.Covering("k", "node=https://n", "", []Detail{{Label: "x", Value: "y", Warn: true}}); ok {
		t.Fatal("covered a request with a warn detail")
	}
	got, ok := s.Covering("k", "node=https://n", "", nil)
	if !ok || got.ID != e.ID || got.Uses != 1 {
		t.Fatalf("Covering = %+v, %v", got, ok)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("register file: %v %v", fi, err)
	}
	// Reopened, the exception is still there; an hour later it has ended.
	s2, err := Open(path, func() time.Time { return now.Add(61 * time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s2.Covering("k", "node=https://n", "", nil); ok {
		t.Fatal("an ended exception covered")
	}
	// Always, removed by a prefix of its id.
	a, _ := s.AddException(Exception{Kind: "k2", Span: SpanAlways})
	if _, ok := s.Covering("k2", "", "", nil); !ok {
		t.Fatal("always did not cover")
	}
	if _, err := s.RemoveException(a.ID[:2+MinPrefix]); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Covering("k2", "", "", nil); ok {
		t.Fatal("a removed exception covered")
	}
	if _, err := s.RemoveException(a.ID); err == nil {
		t.Fatal("removed twice")
	}
	ex := s.Exceptions()
	if len(ex) != 2 || !ex[0].Active(now) {
		t.Fatalf("Exceptions = %+v", ex)
	}
}

func TestHistoryAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	s, _ := Open(path, func() time.Time { return now })
	_ = s.Opened(Record{ID: "h-a", Kind: "k", What: "Connect", Details: []Detail{{Label: "node", Value: "n"}}})
	_ = s.Opened(Record{ID: "h-b", Kind: "k", What: "Use"})
	_ = s.Opened(Record{ID: "h-c", Kind: "k", What: "Open"})
	if err := s.Closed(Record{ID: "h-a", State: StateApproved, DecidedBy: "you", Via: "web"}); err != nil {
		t.Fatal(err)
	}
	r, ok := s.Get("h-a")
	if !ok || r.State != StateApproved || r.What != "Connect" || len(r.Details) != 1 || r.ClosedAt == nil {
		t.Fatalf("Get = %+v", r)
	}
	s.Expire(map[string]bool{"h-b": true})
	if r, _ := s.Get("h-c"); r.State != StateExpired {
		t.Fatalf("h-c = %q, want expired", r.State)
	}
	if w := s.Waiting(); len(w) != 1 || w[0].ID != "h-b" {
		t.Fatalf("Waiting = %+v", w)
	}
	// A restart: the hold of h-b died with the daemon.
	s2, err := Open(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := s2.Get("h-b"); r.State != StateRestarted || StateLabel(r.State) != "Expired: Observer restarted" {
		t.Fatalf("after restart h-b = %+v", r)
	}
	if h := s2.History(); len(h) != 3 {
		t.Fatalf("History = %d rows", len(h))
	}
	// Old history ages out.
	s3, _ := Open(path, func() time.Time { return now.Add(HistoryAge + time.Hour) })
	_ = s3.Opened(Record{ID: "h-d", What: "x"})
	if h := s3.History(); len(h) != 0 {
		t.Fatalf("aged History = %+v", h)
	}
}

func TestSubjectOf(t *testing.T) {
	if got := SubjectOf([2]string{"tool", "claude"}, [2]string{"folder", ""}, [2]string{"sandbox", "sandhold"}); got != "tool=claude · sandbox=sandhold" {
		t.Fatalf("SubjectOf = %q", got)
	}
}

func TestProjectBoundExceptions(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	s, _ := Open("", func() time.Time { return now })
	if _, err := s.AddException(Exception{Kind: "k", Span: SpanProject}); err == nil {
		t.Fatal("a project span without a project made an exception")
	}
	if _, err := s.AddException(Exception{Kind: "k", Subject: "tool=claude", Project: "/w/a", Span: SpanProject}); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Covering("k", "tool=claude", "/w/b", nil); ok {
		t.Fatal("a project exception covered another project")
	}
	if _, ok := s.Covering("k", "tool=claude", "/w/a", nil); !ok {
		t.Fatal("a project exception did not cover its project")
	}
	// A timed span is bound to the project too; always covers every one.
	_, _ = s.AddException(Exception{Kind: "t", Project: "/w/a", Span: SpanHour})
	if _, ok := s.Covering("t", "", "/w/b", nil); ok {
		t.Fatal("a timed exception covered another project")
	}
	a, _ := s.AddException(Exception{Kind: "a", Project: "/w/a", Span: SpanAlways})
	if a.Project != "" {
		t.Fatalf("always kept project %q", a.Project)
	}
	if _, ok := s.Covering("a", "", "/w/z", nil); !ok {
		t.Fatal("always did not cover another project")
	}
}
