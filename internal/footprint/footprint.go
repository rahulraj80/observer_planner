package footprint

import (
	"fmt"
	"time"
)

// Sample is one reading of the process's own use. A negative value means
// the reading is not available on this system.
type Sample struct {
	At time.Time
	// CPUSeconds is the process's total CPU time so far.
	CPUSeconds float64
	// RSSBytes is the memory the process holds now.
	RSSBytes int64
	// WriteBytes is the total the process has written to disk so far.
	WriteBytes int64
}

// Budgets are the limits. A zero limit is not checked.
type Budgets struct {
	// CPUPercent is the average CPU use allowed over Window, in percent of
	// one core.
	CPUPercent float64
	// MemoryBytes is the memory allowed.
	MemoryBytes int64
	// WriteBytesPerHour is what the process may write to disk in any hour.
	WriteBytesPerHour int64
	// Window is how long CPU use must stay over its limit to count. Zero
	// means DefaultWindow.
	Window time.Duration
	// Grace is how long after start CPU and disk use are not judged: a
	// daemon that was stopped for a while has real catching up to do. Zero
	// means DefaultGrace.
	Grace time.Duration
	// EscalateAfter is how long a level is given to work before the next
	// one is taken. Zero means DefaultEscalateAfter.
	EscalateAfter time.Duration
	// CalmAfter is how long use must stay under every limit before a level
	// is stepped down. Zero means DefaultCalmAfter.
	CalmAfter time.Duration
}

// Defaults.
const (
	DefaultWindow        = 10 * time.Minute
	DefaultGrace         = 15 * time.Minute
	DefaultEscalateAfter = 10 * time.Minute
	DefaultCalmAfter     = 30 * time.Minute
	// Once the governor has stepped up, use must come well under a limit
	// before it counts as back to normal: polite caps the process at one
	// core, and a loop still pegging that core is still a runaway. A
	// healthy daemon uses a fraction of these.
	elevatedCPUFactor    = 0.5
	elevatedMemoryFactor = 0.8
	elevatedWriteFactor  = 0.5
	// memorySustain is how many consecutive samples memory must be over.
	memorySustain = 3
	// keep is how much history is kept; the disk budget looks back an hour.
	keep = time.Hour + 5*time.Minute
)

func (b Budgets) withDefaults() Budgets {
	if b.Window <= 0 {
		b.Window = DefaultWindow
	}
	if b.Grace <= 0 {
		b.Grace = DefaultGrace
	}
	if b.EscalateAfter <= 0 {
		b.EscalateAfter = DefaultEscalateAfter
	}
	if b.CalmAfter <= 0 {
		b.CalmAfter = DefaultCalmAfter
	}
	return b
}

// Resource is what a finding is about.
type Resource string

// The resources.
const (
	CPU        Resource = "cpu"
	Memory     Resource = "memory"
	DiskWrites Resource = "disk_writes"
)

// Finding is one limit that is exceeded.
type Finding struct {
	Resource Resource
	Used     float64
	Limit    float64
	// Summary says it in one sentence.
	Summary string
}

// Level is a step of the ladder.
type Level int

// The levels, in order.
const (
	Normal Level = iota
	Polite
	SafeMode
	Restart
)

// String names the level.
func (l Level) String() string {
	switch l {
	case Normal:
		return "normal"
	case Polite:
		return "polite"
	case SafeMode:
		return "safe_mode"
	case Restart:
		return "restart"
	}
	return "unknown"
}

// Usage is the process's use as the governor last computed it. A negative
// value means not known yet.
type Usage struct {
	// CPUPercent is the average over the window, in percent of one core.
	CPUPercent float64
	// RSSBytes is the latest memory reading.
	RSSBytes int64
	// WriteBytesLastHour is what was written in the last hour of samples.
	WriteBytesLastHour int64
}

// Decision is the governor's answer to one sample.
type Decision struct {
	Level Level
	// Changed is true when Level differs from the previous decision.
	Changed bool
	// Previous is the level before this decision.
	Previous Level
	// Findings are the limits exceeded now.
	Findings []Finding
	Usage    Usage
}

// Governor holds the history and the current level. It is not safe for
// concurrent use; one loop owns it.
type Governor struct {
	b       Budgets
	start   time.Time
	samples []Sample
	level   Level
	// since is when the current level was entered.
	since time.Time
	// calmSince is when use last came under every limit; zero while over.
	calmSince time.Time
	memOver   int
}

// New returns a governor for a process that started at start.
func New(b Budgets, start time.Time) *Governor {
	return &Governor{b: b.withDefaults(), start: start, since: start}
}

// Level returns the current level.
func (g *Governor) Level() Level { return g.level }

// Observe takes one sample and returns what to do.
func (g *Governor) Observe(s Sample) Decision {
	g.samples = append(g.samples, s)
	cut := 0
	for cut < len(g.samples)-1 && s.At.Sub(g.samples[cut].At) > keep {
		cut++
	}
	g.samples = g.samples[cut:]

	usage, findings := g.judge(s)
	prev := g.level
	g.level = g.next(s.At, findings)
	if g.level != prev {
		g.since = s.At
	}
	return Decision{Level: g.level, Changed: g.level != prev, Previous: prev, Findings: findings, Usage: usage}
}

// judge computes use and the limits exceeded.
func (g *Governor) judge(s Sample) (Usage, []Finding) {
	u := Usage{CPUPercent: -1, RSSBytes: s.RSSBytes, WriteBytesLastHour: -1}
	var out []Finding
	inGrace := s.At.Sub(g.start) < g.b.Grace
	cpuLimit, memLimit, writeLimit := g.b.CPUPercent, float64(g.b.MemoryBytes), float64(g.b.WriteBytesPerHour)
	if g.level > Normal {
		cpuLimit *= elevatedCPUFactor
		memLimit *= elevatedMemoryFactor
		writeLimit *= elevatedWriteFactor
	}

	// CPU: the average over the window, judged only once a whole window of
	// samples exists, so a short burst is never a finding.
	if base, ok := g.sampleAtOrBefore(s.At.Add(-g.b.Window)); ok && s.CPUSeconds >= 0 && base.CPUSeconds >= 0 {
		if el := s.At.Sub(base.At).Seconds(); el > 0 {
			u.CPUPercent = (s.CPUSeconds - base.CPUSeconds) / el * 100
			if g.b.CPUPercent > 0 && !inGrace && u.CPUPercent > cpuLimit {
				out = append(out, Finding{
					CPU, u.CPUPercent, g.b.CPUPercent,
					fmt.Sprintf("CPU use averaged %.0f%% of one core over the last %s; the limit is %.0f%%", u.CPUPercent, g.b.Window, g.b.CPUPercent),
				})
			}
		}
	}

	// Memory: over the limit on several samples in a row.
	if g.b.MemoryBytes > 0 && s.RSSBytes >= 0 {
		if float64(s.RSSBytes) > memLimit {
			g.memOver++
		} else {
			g.memOver = 0
		}
		if g.memOver >= memorySustain {
			out = append(out, Finding{
				Memory, float64(s.RSSBytes), float64(g.b.MemoryBytes),
				fmt.Sprintf("memory use is %d MB; the limit is %d MB", s.RSSBytes>>20, g.b.MemoryBytes>>20),
			})
		}
	}

	// Disk: what was written since the oldest sample of the last hour.
	if s.WriteBytes >= 0 {
		base := g.oldestWithin(s.At.Add(-time.Hour))
		if base.WriteBytes >= 0 && s.WriteBytes >= base.WriteBytes {
			u.WriteBytesLastHour = s.WriteBytes - base.WriteBytes
			if g.b.WriteBytesPerHour > 0 && !inGrace && float64(u.WriteBytesLastHour) > writeLimit {
				out = append(out, Finding{
					DiskWrites, float64(u.WriteBytesLastHour), float64(g.b.WriteBytesPerHour),
					fmt.Sprintf("%d MB written to disk in the last %s; the limit is %d MB an hour", u.WriteBytesLastHour>>20, s.At.Sub(base.At).Round(time.Minute), g.b.WriteBytesPerHour>>20),
				})
			}
		}
	}
	return u, out
}

// sampleAtOrBefore returns the newest sample taken at or before t.
func (g *Governor) sampleAtOrBefore(t time.Time) (Sample, bool) {
	for i := len(g.samples) - 1; i >= 0; i-- {
		if !g.samples[i].At.After(t) {
			return g.samples[i], true
		}
	}
	return Sample{}, false
}

// oldestWithin returns the oldest sample taken at or after t.
func (g *Governor) oldestWithin(t time.Time) Sample {
	for _, s := range g.samples {
		if !s.At.Before(t) {
			return s
		}
	}
	return g.samples[len(g.samples)-1]
}

// ladderRule is one row of the ladder; the first row that matches decides
// the next level.
type ladderRule struct {
	name string
	when func(g *Governor, now time.Time, over, memOver bool) bool
	to   func(cur Level) Level
}

var ladder = []ladderRule{
	{
		"over a limit at normal: be polite at once",
		func(g *Governor, _ time.Time, over, _ bool) bool { return over && g.level == Normal },
		func(Level) Level { return Polite },
	},
	{
		"still over after polite had its time: safe mode",
		func(g *Governor, now time.Time, over, _ bool) bool {
			return over && g.level == Polite && now.Sub(g.since) >= g.b.EscalateAfter
		},
		func(Level) Level { return SafeMode },
	},
	{
		"memory still over after safe mode had its time: restart",
		func(g *Governor, now time.Time, _, memOver bool) bool {
			return memOver && g.level == SafeMode && now.Sub(g.since) >= g.b.EscalateAfter
		},
		func(Level) Level { return Restart },
	},
	{
		"calm for long enough: one step down",
		func(g *Governor, now time.Time, over, _ bool) bool {
			return !over && g.level > Normal && !g.calmSince.IsZero() && now.Sub(g.calmSince) >= g.b.CalmAfter
		},
		func(cur Level) Level {
			if cur == Restart {
				return Normal // the restart happened, or could not; start over
			}
			return cur - 1
		},
	},
}

// next walks the ladder.
func (g *Governor) next(now time.Time, findings []Finding) Level {
	over := len(findings) > 0
	memOver := false
	for _, f := range findings {
		if f.Resource == Memory {
			memOver = true
		}
	}
	if over {
		g.calmSince = time.Time{}
	} else if g.calmSince.IsZero() {
		g.calmSince = now
	}
	for _, r := range ladder {
		if r.when(g, now, over, memOver) {
			to := r.to(g.level)
			if to < g.level {
				// A step down starts a new calm period for the next one.
				g.calmSince = now
			}
			return to
		}
	}
	return g.level
}
