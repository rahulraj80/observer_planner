package watcher

import (
	"context"
	"errors"
	"sync"
	"time"
)

// storegate.go: two brakes on the per-file pass, both added after the
// 2026-12-08 incident
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md), where the
// database was deleted under the daemon and the watcher read a file's
// cursor, parsed the file, failed to store the result, left the cursor
// where it was and parsed the same bytes again on every tick for six days.
//
//   - The store gate: while the daemon says its store is unavailable, no
//     file is read at all. Nothing is lost: cursors do not move, so the
//     bytes are read once the store is back.
//   - The failure backoff: a file whose pass failed is left alone for a
//     delay that doubles with each failure in a row. It needs no diagnosis
//     of why the pass failed, so it also covers faults nobody has predicted.

// ErrStoreParked is returned for a file that was not read because the
// daemon's store is unavailable.
var ErrStoreParked = errors.New("watcher: the store is unavailable, file not read")

// ErrBackingOff is returned for a file that was not read because its last
// pass failed and its retry delay has not passed.
var ErrBackingOff = errors.New("watcher: the last pass of this file failed, waiting before the next")

// quietSkip reports whether err is one of the two "not read on purpose"
// answers, which a caller counts and does not log: the cause was logged
// once, where it was found.
func quietSkip(err error) bool {
	return errors.Is(err, ErrStoreParked) || errors.Is(err, ErrBackingOff)
}

// StoreGate is the daemon's store-health seam. Both funcs are optional.
type StoreGate struct {
	// Parked reports that the store is unavailable right now.
	Parked func() bool
	// Fault is told about every failed per-file pass, so the owner of store
	// health can look at the store now instead of at its next interval.
	Fault func(error)
}

// SetStoreGate installs the store-health seam. Install it before Watch.
// The zero StoreGate removes it.
func (w *Watcher) SetStoreGate(g StoreGate) {
	w.storeGate.Store(&g)
}

func (w *Watcher) storeParked() bool {
	g := w.storeGate.Load()
	return g != nil && g.Parked != nil && g.Parked()
}

func (w *Watcher) storeFault(err error) {
	if g := w.storeGate.Load(); g != nil && g.Fault != nil {
		g.Fault(err)
	}
}

// The retry delay after n failures in a row is failBackoffBase doubled n-1
// times, capped at failBackoffCap.
const (
	failBackoffBase = 5 * time.Second
	failBackoffCap  = 5 * time.Minute
	// failBackoffMaxFiles bounds the memo. Dropping it costs one early retry
	// per file.
	failBackoffMaxFiles = 4096
)

// backoffDelay returns how long to leave a file alone after its nth
// consecutive failed pass.
func backoffDelay(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	d := failBackoffBase
	for i := 1; i < n; i++ {
		d *= 2
		if d >= failBackoffCap {
			return failBackoffCap
		}
	}
	return d
}

// failBackoff remembers, per file, how many passes in a row failed and when
// the next one may run. The zero value is ready to use.
type failBackoff struct {
	mu sync.Mutex
	m  map[string]failEntry
}

type failEntry struct {
	n     int
	until time.Time
}

// blocked reports whether path is inside its retry delay.
func (b *failBackoff) blocked(path string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.m[path]
	return ok && now.Before(e.until)
}

// failed records one more failed pass and returns the delay it earned.
func (b *failBackoff) failed(path string, now time.Time) time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil || len(b.m) >= failBackoffMaxFiles {
		b.m = map[string]failEntry{}
	}
	e := b.m[path]
	e.n++
	d := backoffDelay(e.n)
	e.until = now.Add(d)
	b.m[path] = e
	return d
}

// succeeded forgets path.
func (b *failBackoff) succeeded(path string) {
	b.mu.Lock()
	delete(b.m, path)
	b.mu.Unlock()
}

// noteOutcome feeds one finished per-file pass to the two brakes.
func (w *Watcher) noteOutcome(ctx context.Context, path string, err error) {
	if err == nil {
		w.failures.succeeded(path)
		return
	}
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		// Shutdown, not a fault of the file or the store.
		return
	}
	w.failures.failed(path, time.Now())
	w.storeFault(err)
}
