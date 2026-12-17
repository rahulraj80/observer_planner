//go:build !unix && !windows

package main

import (
	"runtime"
	"time"

	"github.com/marmutapp/superbased-observer/internal/footprint"
)

// sampleFootprint reads only the memory the Go runtime holds; CPU time and
// bytes written are not read on this system, so those limits are not
// judged.
func sampleFootprint(now time.Time) footprint.Sample {
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return footprint.Sample{At: now, CPUSeconds: -1, RSSBytes: int64(m.Sys - m.HeapReleased), WriteBytes: -1}
}
