//go:build unix

package main

import (
	"bytes"
	"os"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/marmutapp/superbased-observer/internal/footprint"
)

// sampleFootprint reads the process's own CPU time (getrusage), memory and
// bytes written (/proc/self on Linux). A reading this system does not
// offer is negative, and the governor does not judge it.
func sampleFootprint(now time.Time) footprint.Sample {
	s := footprint.Sample{At: now, CPUSeconds: -1, RSSBytes: -1, WriteBytes: -1}
	var ru syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &ru) == nil {
		s.CPUSeconds = time.Duration(ru.Utime.Nano() + ru.Stime.Nano()).Seconds()
	}
	if b, err := os.ReadFile("/proc/self/statm"); err == nil {
		if f := bytes.Fields(b); len(f) > 1 {
			if pages, perr := strconv.ParseInt(string(f[1]), 10, 64); perr == nil {
				s.RSSBytes = pages * int64(os.Getpagesize())
			}
		}
	}
	if s.RSSBytes < 0 {
		// No /proc: what the Go runtime holds is the closest portable figure.
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		s.RSSBytes = int64(m.Sys - m.HeapReleased)
	}
	if b, err := os.ReadFile("/proc/self/io"); err == nil {
		for _, line := range bytes.Split(b, []byte("\n")) {
			if rest, ok := bytes.CutPrefix(line, []byte("write_bytes:")); ok {
				if n, perr := strconv.ParseInt(string(bytes.TrimSpace(rest)), 10, 64); perr == nil {
					s.WriteBytes = n
				}
			}
		}
	}
	return s
}
