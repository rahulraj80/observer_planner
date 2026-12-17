package footprint

import (
	"strings"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)

// run feeds one sample a minute. cpu is percent of one core used during
// each minute, rss the reading, wrote the bytes written during each minute.
type minute struct {
	cpu   float64
	rss   int64
	wrote int64
}

func feed(g *Governor, startAt time.Duration, mins []minute) []Decision {
	var out []Decision
	cpu, written := 0.0, int64(0)
	for i, m := range mins {
		cpu += m.cpu / 100 * 60
		written += m.wrote
		out = append(out, g.Observe(Sample{At: t0.Add(startAt + time.Duration(i+1)*time.Minute), CPUSeconds: cpu, RSSBytes: m.rss, WriteBytes: written}))
	}
	return out
}

func repeat(m minute, n int) []minute {
	out := make([]minute, n)
	for i := range out {
		out[i] = m
	}
	return out
}

const mb = int64(1) << 20

var budgets = Budgets{CPUPercent: 100, MemoryBytes: 1024 * mb, WriteBytesPerHour: 2048 * mb}

func levels(ds []Decision) string {
	var b strings.Builder
	last := Level(-1)
	for _, d := range ds {
		if d.Level != last {
			if b.Len() > 0 {
				b.WriteString(">")
			}
			b.WriteString(d.Level.String())
			last = d.Level
		}
	}
	return b.String()
}

func TestGovernorLadder(t *testing.T) {
	calm := minute{cpu: 15, rss: 240 * mb, wrote: 7 * mb}
	hot := minute{cpu: 195, rss: 240 * mb, wrote: 7 * mb}
	fat := minute{cpu: 15, rss: 3000 * mb, wrote: 7 * mb}
	wordy := minute{cpu: 15, rss: 240 * mb, wrote: 400 * mb}
	cases := []struct {
		name string
		mins []minute
		want string
	}{
		{"a calm daemon stays normal", repeat(calm, 180), "normal"},
		{
			"start-up catch-up inside the grace period is not a finding",
			append(repeat(minute{cpu: 171, rss: 240 * mb, wrote: 350 * mb}, 4), repeat(calm, 120)...), "normal",
		},
		{
			"a short burst is not a finding",
			append(append(repeat(calm, 40), repeat(hot, 3)...), repeat(calm, 60)...), "normal",
		},
		{
			"the incident: two cores for hours goes polite, then safe mode, and stays",
			append(repeat(calm, 30), repeat(hot, 120)...), "normal>polite>safe_mode",
		},
		{
			"use that comes back under the limit steps down one level at a time",
			append(append(repeat(calm, 30), repeat(hot, 40)...), repeat(calm, 120)...), "normal>polite>safe_mode>polite>normal",
		},
		{
			"polite was enough: back to normal without safe mode",
			append(append(repeat(calm, 30), repeat(hot, 6)...), repeat(calm, 90)...), "normal>polite>normal",
		},
		{
			"one core still pegged after polite is still a runaway: safe mode, and it stays",
			append(append(repeat(calm, 30), repeat(hot, 8)...), repeat(minute{cpu: 100, rss: 240 * mb, wrote: 7 * mb}, 120)...), "normal>polite>safe_mode",
		},
		{
			"memory that stays over goes all the way to restart",
			append(repeat(calm, 30), repeat(fat, 60)...), "normal>polite>safe_mode>restart",
		},
		{
			"heavy disk writes are a finding",
			append(repeat(calm, 30), repeat(wordy, 30)...), "normal>polite>safe_mode",
		},
	}
	for _, c := range cases {
		g := New(budgets, t0)
		if got := levels(feed(g, 0, c.mins)); got != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
}

func TestGovernorFindingsSayWhatAndHowMuch(t *testing.T) {
	g := New(budgets, t0)
	ds := feed(g, 0, append(repeat(minute{cpu: 15, rss: 240 * mb}, 30), repeat(minute{cpu: 195, rss: 240 * mb}, 15)...))
	last := ds[len(ds)-1]
	if len(last.Findings) != 1 || last.Findings[0].Resource != CPU {
		t.Fatalf("findings = %+v", last.Findings)
	}
	if !strings.Contains(last.Findings[0].Summary, "195% of one core") || !strings.Contains(last.Findings[0].Summary, "limit is 100%") {
		t.Fatalf("summary = %q", last.Findings[0].Summary)
	}
	if last.Usage.CPUPercent < 190 || last.Usage.RSSBytes != 240*mb {
		t.Fatalf("usage = %+v", last.Usage)
	}
}

func TestGovernorWithNoLimitsNeverActs(t *testing.T) {
	g := New(Budgets{}, t0)
	if got := levels(feed(g, 0, repeat(minute{cpu: 400, rss: 9000 * mb, wrote: 900 * mb}, 120))); got != "normal" {
		t.Fatalf("levels = %s", got)
	}
}

func TestGovernorUnknownReadingsAreNotFindings(t *testing.T) {
	g := New(budgets, t0)
	for i := 1; i <= 120; i++ {
		d := g.Observe(Sample{At: t0.Add(time.Duration(i) * time.Minute), CPUSeconds: -1, RSSBytes: -1, WriteBytes: -1})
		if d.Level != Normal || len(d.Findings) != 0 {
			t.Fatalf("minute %d: %+v", i, d)
		}
	}
}

const dump = `goroutine 1 [running]:
github.com/marmutapp/superbased-observer/cmd/observer.takeDumps(...)
	/src/cmd/observer/footprint_wire.go:10 +0x1

goroutine 7 [runnable]:
modernc.org/sqlite/lib.Xsqlite3_step(0x1, 0x2)
	/mod/sqlite/lib.go:1 +0x1
github.com/marmutapp/superbased-observer/internal/store.(*Store).Ingest(0x1, {0x2, 0x3})
	/src/internal/store/ingest.go:40 +0x1
github.com/marmutapp/superbased-observer/internal/watcher.(*Watcher).processFile(0x1)
	/src/internal/watcher/watcher.go:900 +0x1
created by github.com/marmutapp/superbased-observer/internal/watcher.(*Watcher).Watch in goroutine 3
	/src/internal/watcher/watcher.go:500 +0x1

goroutine 8 [running]:
crypto/sha256.block(0x1)
	/go/src/crypto/sha256/block.go:1 +0x1
created by github.com/marmutapp/superbased-observer/internal/guard.(*Posture).loop in goroutine 1
	/src/internal/guard/posture.go:10 +0x1

goroutine 9 [chan receive, 12 minutes]:
github.com/marmutapp/superbased-observer/internal/proxy.(*Proxy).serve(0x1)
	/src/internal/proxy/proxy.go:1 +0x1

goroutine 10 [IO wait]:
net/http.(*conn).serve(0x1)
	/go/src/net/http/server.go:1 +0x1
`

func TestDiagnoseNamesTheBusyPartOfObserver(t *testing.T) {
	d := Diagnose([]string{dump, dump, dump}, "github.com/marmutapp/superbased-observer", "takeDumps", 5)
	if d.Dumps != 3 || d.Goroutines != 5 {
		t.Fatalf("diagnosis = %+v", d)
	}
	if len(d.Busy) != 2 {
		t.Fatalf("busy = %+v", d.Busy)
	}
	want := map[string]bool{
		"internal/store.(*Store).Ingest":                          true,
		"internal/guard.(*Posture).loop (in crypto/sha256.block)": true,
	}
	for _, b := range d.Busy {
		if !want[b.Where] || b.Sightings != 3 || b.Share != 0.5 {
			t.Errorf("unexpected entry %+v", b)
		}
	}
	if s := d.Summary(); !strings.Contains(s, "internal/store.(*Store).Ingest (50%)") || !strings.Contains(s, "5 goroutines") {
		t.Fatalf("summary = %q", s)
	}
}

func TestDiagnoseWithNothingBusySaysSo(t *testing.T) {
	d := Diagnose([]string{"goroutine 9 [chan receive]:\nmain.x()\n\t/a.go:1 +0x1\n"}, "github.com/marmutapp/superbased-observer", "", 5)
	if len(d.Busy) != 0 || !strings.Contains(d.Summary(), "no goroutine was seen working") {
		t.Fatalf("diagnosis = %+v, %q", d, d.Summary())
	}
}
