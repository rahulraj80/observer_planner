package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/statedir"
	"github.com/marmutapp/superbased-observer/internal/storehealth"
	"github.com/marmutapp/superbased-observer/internal/watcher"
)

// storehealth_wire.go: the daemon's one answer to "is my database still
// there?" (internal/storehealth; incident
// notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md).
//
// A probe looks at the state directory and at the database file every
// storeHealthInterval, and at once when a store call fails in a way that
// says the store itself is failing. While the verdict is "unavailable" the
// store-dependent loops that ask daemonStoreHealth.Available() do nothing:
// they neither read transcripts nor write files nor log. The proxy is not
// asked and keeps forwarding, because the daemon is the proxy on :8820 and a
// session routed through it must keep working (owner's ruling 2026-12-14:
// keep running, complain loudly, take steps).
//
// One change of verdict is one log line. That line is the complaint; the
// loops stay quiet so it is not buried.

// storeHealthInterval is how often the probe runs. A probe is a handful of
// stat calls and writes nothing.
const storeHealthInterval = 15 * time.Second

// daemonStoreHealth is the process's store-health monitor. Nothing feeds it
// outside `observer start`, so in every other command it reads as healthy.
var daemonStoreHealth = storehealth.New(storehealth.Options{})

// storeHealthKick asks the probe loop to look now. Buffered by one: a
// second request while one is waiting adds nothing.
var storeHealthKick = make(chan struct{}, 1)

// noteStoreFault tells the monitor about a failed store call, and wakes the
// probe when the error says the store itself is failing.
func noteStoreFault(err error) {
	if daemonStoreHealth.ObserveError(err) {
		select {
		case storeHealthKick <- struct{}{}:
		default:
		}
	}
}

// captureParked reports whether capture and backups must wait:
// the store is unavailable, or the daemon is in safe mode because its own
// use of the machine stayed over a limit (footprint_wire.go). The proxy
// never asks.
func captureParked() bool {
	return !daemonStoreHealth.Available() || daemonFootprintParked.Load()
}

// watcherStoreGate is the watcher's view of store health (one seam,
// watcher.SetStoreGate).
func watcherStoreGate() watcher.StoreGate {
	return watcher.StoreGate{
		Parked: captureParked,
		Fault:  noteStoreFault,
	}
}

// storeIdentity is the database file this process opened, recorded once at
// start so a later probe can tell "the same file" from "a file at the same
// path".
type storeIdentity struct {
	path string
	info os.FileInfo
}

// captureStoreIdentity records the file at dbPath. A nil info (the file
// could not be read) means the identity is unknown, and the probe then only
// checks that a file is there.
func captureStoreIdentity(dbPath string) storeIdentity {
	id := storeIdentity{path: dbPath}
	if fi, err := os.Stat(dbPath); err == nil {
		id.info = fi
	}
	return id
}

// gatherStoreFacts is one probe. It reads only metadata and writes nothing.
func gatherStoreFacts(id storeIdentity) storehealth.Facts {
	f := storehealth.Facts{
		DBPath:        id.path,
		Dir:           statedir.Inspect(filepath.Dir(id.path)),
		IdentityKnown: id.info != nil,
	}
	if !f.Dir.Verdict.Usable() {
		return f
	}
	fi, err := os.Stat(id.path)
	if err != nil {
		return f
	}
	f.DBExists = true
	if id.info != nil {
		f.DBSameFile = os.SameFile(id.info, fi)
	}
	return f
}

// logStoreHealthChange writes the one line a change of verdict gets.
func logStoreHealthChange(logger *slog.Logger, prev, cur storehealth.Snapshot) {
	switch cur.State {
	case storehealth.Unavailable:
		logger.Error("STORE UNAVAILABLE: "+cur.Summary+". Capture, scoring and the guard's records are paused until the database is back; the proxy keeps forwarding. This line is not repeated.",
			"cause", string(cur.Cause), "since", cur.Since.UTC().Format(time.RFC3339))
	case storehealth.Degraded:
		logger.Warn("store degraded: "+cur.Summary+". Work continues; this line is not repeated.",
			"cause", string(cur.Cause), "consecutive_errors", cur.ErrorStreak)
	case storehealth.Healthy:
		logger.Info("store healthy again", "was", string(prev.State), "cause_was", string(prev.Cause),
			"after", cur.Since.Sub(prev.Since).Round(time.Second).String())
	}
}

// storeHealthLoop runs the probe until ctx ends, and, with [protect]
// recover on, repairs a lost store once (protect_wire.go). restart restarts
// the daemon in place; nil means it cannot. P1 like every sibling loop: it
// never returns an error and never stops the proxy, the watcher or the
// dashboard.
func storeHealthLoop(ctx context.Context, configPath string, restart func() error) {
	cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
	if err != nil {
		return
	}
	logger := newLogger(cfg.Observer.LogLevel)
	daemonStoreHealth.Subscribe(func(prev, cur storehealth.Snapshot) { logStoreHealthChange(logger, prev, cur) })
	id := captureStoreIdentity(cfg.Observer.DBPath)
	var rec *storeRecoverer
	if cfg.Protect.Recover {
		rec = &storeRecoverer{cfg: cfg, logger: logger, restart: restart}
		// The handle that keeps the database reachable if its file name is
		// deleted. Without it recovery can still repair the directory.
		if l, lerr := db.OpenLifeline(ctx, cfg.Observer.DBPath); lerr == nil {
			rec.lifeline = l
			defer func() { _ = l.Close() }()
		} else {
			logger.Warn("store health: could not keep a recovery handle on the database; a deleted database file will not be recoverable from this process", "err", lerr)
		}
	}
	probe := func() {
		daemonStoreHealth.ObserveProbe(gatherStoreFacts(id))
		if rec != nil {
			rec.onProbe(ctx, daemonStoreHealth.Snapshot())
		}
	}
	probe()
	t := time.NewTicker(storeHealthInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			probe()
		case <-storeHealthKick:
			probe()
		}
	}
}
