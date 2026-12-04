//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// security_assess_box_hosts.go is the cmd side of a box assessment's extra hosts
// (Q2, secassess/box_hosts.go): whether the tree is a Go project that fetches
// modules, which extra hosts a box the node made can reach, and the ones the run's
// boxes reached, for the report.

// boxGoModMax bounds the go.mod read.
const boxGoModMax = 1 << 20

// boxExtraNames are the extra hosts of one box ("run" or "fetch").
func boxExtraNames(box string) []string {
	var out []string
	for _, e := range secassess.BoxExtraHosts() {
		if e.Box == box {
			out = append(out, e.Host)
		}
	}
	return out
}

// boxGoModulesAt says whether dir is a Go project whose tests fetch modules: a
// go.mod (a regular file, read up to 1 MiB) that requires a module, and no
// vendor/modules.txt. A link is not followed.
func boxGoModulesAt(dir string) bool {
	if dir == "" {
		return false
	}
	p := filepath.Join(dir, "go.mod")
	fi, err := os.Lstat(p) //nolint:gosec // G703: the project's own folder, from the daemon's project row; Lstat follows no link
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(p) //nolint:gosec // G304: the project's own go.mod, a regular file checked above
	if err != nil {
		return false
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, boxGoModMax))
	if err != nil {
		return false
	}
	_, verr := os.Lstat(filepath.Join(dir, "vendor", "modules.txt")) //nolint:gosec // G703: as above, only whether it exists is read
	return secassess.BoxGoNeedsModules(b, verr == nil || !errors.Is(verr, os.ErrNotExist))
}

// boxReaches says the box may reach every host named. A box the node said nothing
// about reads as reaching them (it cannot be told; the node's own list still holds).
func boxReaches(b *madeBox, hosts []string) bool {
	if b == nil {
		return false
	}
	if b.allow == nil {
		return true
	}
	for _, h := range hosts {
		if !slices.ContainsFunc(b.allow, func(a string) bool { return strings.EqualFold(a, h) }) {
			return false
		}
	}
	return true
}

// extraHostsReached are the extra hosts the node said the run's boxes may reach.
func (r *assessBoxRun) extraHostsReached() []string {
	lists := [][]string{r.fetchAllow}
	for _, b := range r.boxes {
		lists = append(lists, b.allow)
	}
	var out []string
	for _, l := range lists {
		for _, h := range l {
			if _, ok := secassess.BoxExtraHostOf(h); ok && !slices.Contains(out, strings.ToLower(h)) {
				out = append(out, strings.ToLower(h))
			}
		}
	}
	return out
}
