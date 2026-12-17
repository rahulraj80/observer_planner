package main

import (
	"runtime"
	"syscall"
	"time"

	"github.com/marmutapp/superbased-observer/internal/footprint"
)

// sampleFootprint reads the process's own CPU time (GetProcessTimes) and
// the memory the Go runtime holds. Bytes written are not read here, so the
// disk limit is not judged on this system.
func sampleFootprint(now time.Time) footprint.Sample {
	s := footprint.Sample{At: now, CPUSeconds: -1, RSSBytes: -1, WriteBytes: -1}
	if h, err := syscall.GetCurrentProcess(); err == nil {
		var creation, exit, kernel, user syscall.Filetime
		if syscall.GetProcessTimes(h, &creation, &exit, &kernel, &user) == nil {
			// Process times are lengths in units of 100 nanoseconds.
			ticks := func(ft syscall.Filetime) int64 { return int64(ft.HighDateTime)<<32 | int64(ft.LowDateTime) }
			s.CPUSeconds = float64(ticks(kernel)+ticks(user)) / 1e7
		}
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	s.RSSBytes = int64(m.Sys - m.HeapReleased)
	return s
}
