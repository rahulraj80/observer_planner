package footprint

import (
	"fmt"
	"sort"
	"strings"
)

// Busy is one part of the program found working in the stack dumps.
type Busy struct {
	// Where is the function, shortened to package and name.
	Where string
	// Share is the fraction of all busy goroutine sightings it accounts
	// for, 0 to 1.
	Share float64
	// Sightings is how many times a goroutine was seen working there.
	Sightings int
}

// Diagnosis is what a set of stack dumps says about where the process is
// working.
type Diagnosis struct {
	// Dumps is how many dumps were read.
	Dumps int
	// Goroutines is the goroutine count in the last dump.
	Goroutines int
	// Busy is the busiest places, most first.
	Busy []Busy
}

// Summary says it in one sentence.
func (d Diagnosis) Summary() string {
	if len(d.Busy) == 0 {
		return fmt.Sprintf("no goroutine was seen working in %d looks (%d goroutines exist); the use may be in bursts between looks", d.Dumps, d.Goroutines)
	}
	parts := make([]string, 0, len(d.Busy))
	for _, b := range d.Busy {
		parts = append(parts, fmt.Sprintf("%s (%.0f%%)", b.Where, b.Share*100))
	}
	return fmt.Sprintf("busiest in %d looks: %s; %d goroutines exist", d.Dumps, strings.Join(parts, ", "), d.Goroutines)
}

// busyStates are the goroutine states that use CPU.
var busyStates = map[string]bool{"running": true, "runnable": true, "syscall": true}

// Diagnose reads goroutine dumps in the text form runtime.Stack writes and
// reports where goroutines were seen working. A goroutine is charged to
// the innermost function of its stack that belongs to modulePrefix, or,
// when none does, to the function of that module which started it, so the
// answer names a part of Observer and not a library call. Goroutines whose
// stack contains ignore (the code taking the dumps) are skipped. top bounds
// the list.
func Diagnose(dumps []string, modulePrefix, ignore string, top int) Diagnosis {
	d := Diagnosis{Dumps: len(dumps)}
	counts := map[string]int{}
	total := 0
	for i, dump := range dumps {
		blocks := strings.Split(strings.ReplaceAll(dump, "\r\n", "\n"), "\n\n")
		n := 0
		for _, blk := range blocks {
			lines := strings.Split(strings.TrimSpace(blk), "\n")
			if len(lines) == 0 || !strings.HasPrefix(lines[0], "goroutine ") {
				continue
			}
			n++
			state := goroutineState(lines[0])
			if !busyStates[state] {
				continue
			}
			if ignore != "" && strings.Contains(blk, ignore) {
				continue
			}
			counts[attribute(lines[1:], modulePrefix)]++
			total++
		}
		if i == len(dumps)-1 {
			d.Goroutines = n
		}
	}
	for where, c := range counts {
		d.Busy = append(d.Busy, Busy{Where: where, Sightings: c, Share: float64(c) / float64(total)})
	}
	sort.Slice(d.Busy, func(i, j int) bool {
		if d.Busy[i].Sightings != d.Busy[j].Sightings {
			return d.Busy[i].Sightings > d.Busy[j].Sightings
		}
		return d.Busy[i].Where < d.Busy[j].Where
	})
	if top > 0 && len(d.Busy) > top {
		d.Busy = d.Busy[:top]
	}
	return d
}

// goroutineState reads the state out of "goroutine 12 [chan receive, 3 minutes]:".
func goroutineState(header string) string {
	open := strings.IndexByte(header, '[')
	if open < 0 {
		return ""
	}
	rest := header[open+1:]
	if end := strings.IndexAny(rest, ",]"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

// attribute picks the function a goroutine's work is charged to.
func attribute(lines []string, modulePrefix string) string {
	first, creator := "", ""
	for _, ln := range lines {
		if strings.HasPrefix(ln, "\t") || ln == "" {
			continue // a file:line row
		}
		if rest, ok := strings.CutPrefix(ln, "created by "); ok {
			if i := strings.Index(rest, " in goroutine"); i >= 0 {
				rest = rest[:i]
			}
			creator = rest
			continue
		}
		fn := ln
		if i := strings.LastIndexByte(fn, '('); i > 0 {
			fn = fn[:i]
		}
		if first == "" {
			first = fn
		}
		if strings.HasPrefix(fn, modulePrefix) {
			return shorten(fn, modulePrefix)
		}
	}
	if strings.HasPrefix(creator, modulePrefix) {
		return shorten(creator, modulePrefix) + " (in " + first + ")"
	}
	if first == "" {
		return "unknown"
	}
	return first
}

func shorten(fn, modulePrefix string) string {
	return strings.TrimPrefix(strings.TrimPrefix(fn, modulePrefix), "/")
}
