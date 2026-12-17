package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"sync/atomic"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/footprint"
)

// footprint_wire.go: the daemon watching its own use of the machine
// (internal/footprint; owner's ruling 2026-12-14; incident
// notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md).
//
// Once a minute the loop reads the process's own CPU time, memory and
// bytes written, and hands them to the governor. When the governor changes
// level the loop says so in the log (one line a change), writes what it
// found to footprint.json in the state directory for `observer doctor`,
// and, with [protect] arrest on, carries the level out:
//
//	polite     runtime.GOMAXPROCS(1): at most one CPU core. When memory is
//	           what is over, the Go runtime is also told to stay under the
//	           limit and to hand freed memory back.
//	safe mode  capture and backups wait (captureParked); the proxy
//	           and the dashboard keep running.
//	restart    an in-place restart, once no dashboard terminal is open and
//	           not more than once in footprintRestartEvery.
//
// The loop itself costs three small reads a minute.

// footprintInterval is how often the daemon samples itself.
const footprintInterval = time.Minute

// footprintRestartEvery bounds how often the daemon restarts itself for
// memory. A daemon that needs more than its limit to do honest work must
// not restart in a loop; it stays in safe mode and says so.
const footprintRestartEvery = 6 * time.Hour

// footprintStatusName is the status file in the state directory.
const footprintStatusName = "footprint.json"

// footprintRestartStamp records the last memory restart.
const footprintRestartStamp = "footprint-restart.stamp"

// observerModule is this program's import path, for the diagnosis.
const observerModule = "github.com/marmutapp/superbased-observer"

// daemonFootprintParked is true while the daemon is in safe mode.
var daemonFootprintParked atomic.Bool

// footprintStatus is what the daemon last concluded about its own use.
type footprintStatus struct {
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	// Acting is false when [protect] arrest is off: the level is then what
	// the daemon would be at, and nothing was changed.
	Acting bool `json:"acting"`
	// Findings are the limits exceeded, in sentences.
	Findings []string `json:"findings,omitempty"`
	// Diagnosis is where the daemon was seen working when the level last
	// went up.
	Diagnosis          string  `json:"diagnosis,omitempty"`
	CPUPercent         float64 `json:"cpu_percent"`
	MemoryMB           int64   `json:"memory_mb"`
	WrittenMBLastHour  int64   `json:"written_mb_last_hour"`
	DiagnosisFilesIn   string  `json:"diagnosis_files_in,omitempty"`
	RestartHeldBackWhy string  `json:"restart_held_back_why,omitempty"`
}

// footprintBudgets maps [protect] onto the governor's limits.
func footprintBudgets(p config.ProtectConfig) footprint.Budgets {
	return footprint.Budgets{
		CPUPercent:        float64(p.CPUPercentLimit),
		MemoryBytes:       int64(p.MemoryMBLimit) << 20,
		WriteBytesPerHour: int64(p.DiskWriteMBPerHourLimit) << 20,
	}
}

// takeFootprintDumps looks at every goroutine n times, gap apart.
func takeFootprintDumps(ctx context.Context, n int, gap time.Duration) []string {
	out := make([]string, 0, n)
	buf := make([]byte, 4<<20)
	for i := 0; i < n; i++ {
		out = append(out, string(buf[:runtime.Stack(buf, true)]))
		select {
		case <-ctx.Done():
			return out
		case <-time.After(gap):
		}
	}
	return out
}

// diagnoseFootprint finds where the daemon is working and saves the
// evidence under dir: the last goroutine dump and a ten-second CPU profile.
// It returns the diagnosis sentence and the folder (empty when nothing
// could be saved).
func diagnoseFootprint(ctx context.Context, dir string, now time.Time) (string, string) {
	dumps := takeFootprintDumps(ctx, 25, 40*time.Millisecond)
	diag := footprint.Diagnose(dumps, observerModule, "takeFootprintDumps", 4)
	folder := filepath.Join(dir, "footprint-diagnosis", now.UTC().Format("20060102T150405Z"))
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return diag.Summary(), ""
	}
	if len(dumps) > 0 {
		_ = os.WriteFile(filepath.Join(folder, "goroutines.txt"), []byte(dumps[len(dumps)-1]), 0o600)
	}
	if f, err := os.OpenFile(filepath.Join(folder, "cpu.pprof"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil {
		if pprof.StartCPUProfile(f) == nil {
			select {
			case <-ctx.Done():
			case <-time.After(10 * time.Second):
			}
			pprof.StopCPUProfile()
		}
		_ = f.Close()
	}
	pruneFootprintDiagnoses(filepath.Join(dir, "footprint-diagnosis"), 5)
	return diag.Summary(), folder
}

// pruneFootprintDiagnoses keeps the newest keep diagnosis folders.
func pruneFootprintDiagnoses(root string, keep int) {
	entries, err := os.ReadDir(root)
	if err != nil || len(entries) <= keep {
		return
	}
	// Names are timestamps, so directory order is age order.
	for _, e := range entries[:len(entries)-keep] {
		if e.IsDir() && len(e.Name()) == len("20060102T150405Z") {
			_ = os.RemoveAll(filepath.Join(root, e.Name())) //nolint:gosec // a timestamp-named folder ReadDir listed in Observer's own diagnosis directory
		}
	}
}

// footprintActor carries the levels out.
type footprintActor struct {
	logger   *slog.Logger
	stateDir string
	// restart restarts the daemon in place; nil means it cannot.
	restart func() error
	// memoryLimit is [protect] memory_mb_limit in bytes; zero when off.
	memoryLimit int64
	// prevProcs is GOMAXPROCS before polite lowered it; zero when not
	// lowered.
	prevProcs int
	// memCapped is true while the Go runtime's own memory limit is set.
	memCapped bool
}

// apply makes the process match level. memOver says memory is one of the
// limits exceeded. It returns why a restart was held back, when one was.
func (a *footprintActor) apply(level footprint.Level, memOver bool, now time.Time) string {
	if level >= footprint.Polite && a.prevProcs == 0 {
		a.prevProcs = runtime.GOMAXPROCS(1)
	}
	if level < footprint.Polite && a.prevProcs != 0 {
		runtime.GOMAXPROCS(a.prevProcs)
		a.prevProcs = 0
	}
	// For memory, polite also has the Go runtime collect harder to stay
	// under the limit and hand freed memory back to the system now.
	if level >= footprint.Polite && memOver && a.memoryLimit > 0 && !a.memCapped {
		debug.SetMemoryLimit(a.memoryLimit)
		debug.FreeOSMemory()
		a.memCapped = true
	}
	if level < footprint.Polite && a.memCapped {
		debug.SetMemoryLimit(math.MaxInt64)
		a.memCapped = false
	}
	daemonFootprintParked.Store(level >= footprint.SafeMode)
	if level != footprint.Restart {
		return ""
	}
	stamp := filepath.Join(a.stateDir, footprintRestartStamp)
	switch fi, err := os.Stat(stamp); {
	case err == nil && now.Sub(fi.ModTime()) < footprintRestartEvery:
		return "the daemon already restarted itself for memory less than " + footprintRestartEvery.String() + " ago; it stays in safe mode instead of restarting in a loop"
	case a.restart == nil:
		return "this daemon cannot restart itself in place"
	case liveTerminalsNow() > 0:
		return "a restart would end the dashboard terminals that are open"
	}
	_ = os.WriteFile(stamp, []byte(now.UTC().Format(time.RFC3339)+"\n"), 0o600)
	if err := a.restart(); err != nil {
		return "the in-place restart was refused: " + err.Error()
	}
	return ""
}

// logFootprintChange writes the one line a change of level gets.
func logFootprintChange(logger *slog.Logger, d footprint.Decision, st footprintStatus) {
	attrs := []any{"level", st.Level, "was", d.Previous.String(), "cpu_percent", int(st.CPUPercent), "memory_mb", st.MemoryMB, "written_mb_last_hour", st.WrittenMBLastHour}
	if st.Diagnosis != "" {
		attrs = append(attrs, "diagnosis", st.Diagnosis)
	}
	if st.DiagnosisFilesIn != "" {
		attrs = append(attrs, "evidence", st.DiagnosisFilesIn)
	}
	if d.Level < d.Previous {
		logger.Info("footprint: Observer's own use of this machine is back under its limits; stepping down", attrs...)
		return
	}
	what := "Observer is using more of this machine than it should"
	for _, f := range st.Findings {
		what += ": " + f
	}
	var doing string
	switch {
	case !st.Acting:
		doing = "[protect] arrest is off, so nothing is changed."
	case d.Level == footprint.Polite:
		doing = "It now limits itself to one CPU core."
	case d.Level == footprint.SafeMode:
		doing = "Limiting itself to one core did not help, so capture and backups are stopped. The proxy and the dashboard keep running."
	case st.RestartHeldBackWhy != "":
		doing = "Memory is still over its limit with everything stopped, but " + st.RestartHeldBackWhy + "."
	default:
		doing = "Memory is still over its limit with everything stopped, so it restarts itself in place; the proxy port keeps answering."
	}
	logger.Error("FOOTPRINT: "+what+". "+doing+" This line is not repeated.", attrs...)
}

// writeFootprintStatus saves st for `observer doctor`. Best effort.
func writeFootprintStatus(stateDir string, st footprintStatus) {
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return
	}
	tmp := filepath.Join(stateDir, footprintStatusName+".tmp")
	if os.WriteFile(tmp, append(b, '\n'), 0o600) == nil {
		_ = os.Rename(tmp, filepath.Join(stateDir, footprintStatusName))
	}
}

// readFootprintStatus returns the last status in stateDir, if there is one.
func readFootprintStatus(stateDir string) (footprintStatus, bool) {
	var st footprintStatus
	b, err := os.ReadFile(filepath.Join(stateDir, footprintStatusName))
	if err != nil || json.Unmarshal(b, &st) != nil {
		return st, false
	}
	return st, true
}

// footprintLoop samples the process until ctx ends. P1 like every sibling
// loop: it never returns an error and never stops the proxy, the watcher
// or the dashboard.
// footprintPlannedWriteBytes is what the daemon wrote to disk on purpose
// in one piece: a full copy of the database for the weekly backup or for a
// recovery. Those writes have their own schedule and their own free-space
// check, and one of them alone is larger than an hour's limit on a large
// database (live on sup, 2026-12-14: a 3.4 GB copy against a 3 GB limit),
// so they are taken out of what the footprint limit judges.
var footprintPlannedWriteBytes atomic.Int64

// snapshotAsPlannedWrite writes a full copy of the database behind l to
// dest and records it as a planned write. The database's size is recorded
// before the copy starts, so a sample taken while the copy runs does not
// read as a runaway, and corrected to the size of the file once it is
// written.
func snapshotAsPlannedWrite(ctx context.Context, l *db.Lifeline, dest string) error {
	planned, err := l.Bytes(ctx)
	if err != nil {
		planned = 0
	}
	footprintPlannedWriteBytes.Add(planned)
	if err := l.SnapshotInto(ctx, dest); err != nil {
		return err
	}
	if fi, serr := os.Stat(dest); serr == nil { //nolint:gosec // the copy this function just wrote
		footprintPlannedWriteBytes.Add(fi.Size() - planned)
	}
	return nil
}

// withoutPlannedWrites takes the planned writes out of a sample's running
// total. A reading that is unknown stays unknown.
func withoutPlannedWrites(s footprint.Sample) footprint.Sample {
	if s.WriteBytes < 0 {
		return s
	}
	s.WriteBytes -= footprintPlannedWriteBytes.Load()
	if s.WriteBytes < 0 {
		s.WriteBytes = 0
	}
	return s
}

func footprintLoop(ctx context.Context, configPath string, restart func() error) {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
	if err != nil {
		return
	}
	logger := newLogger(cfg.Observer.LogLevel)
	stateDir := filepath.Dir(cfg.Observer.DBPath)
	gov := footprint.New(footprintBudgets(cfg.Protect), time.Now())
	actor := &footprintActor{logger: logger, stateDir: stateDir, restart: restart, memoryLimit: int64(cfg.Protect.MemoryMBLimit) << 20}
	defer daemonFootprintParked.Store(false)
	t := time.NewTicker(footprintInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			d := gov.Observe(withoutPlannedWrites(sampleFootprint(now)))
			if !d.Changed {
				continue
			}
			st := footprintStatus{
				At: now, Level: d.Level.String(), Acting: cfg.Protect.Arrest,
				CPUPercent: d.Usage.CPUPercent, MemoryMB: d.Usage.RSSBytes >> 20, WrittenMBLastHour: d.Usage.WriteBytesLastHour >> 20,
			}
			for _, f := range d.Findings {
				st.Findings = append(st.Findings, f.Summary)
			}
			if d.Level > d.Previous {
				// Look before acting: once capture is stopped the evidence
				// of what was busy is gone.
				st.Diagnosis, st.DiagnosisFilesIn = diagnoseFootprint(ctx, stateDir, now)
			}
			if cfg.Protect.Arrest {
				memOver := false
				for _, f := range d.Findings {
					memOver = memOver || f.Resource == footprint.Memory
				}
				st.RestartHeldBackWhy = actor.apply(d.Level, memOver, now)
			}
			logFootprintChange(logger, d, st)
			writeFootprintStatus(stateDir, st)
		}
	}
}
