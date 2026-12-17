package diag

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/statedir"
)

// checkStateDir reports on the directory that holds the node database. It
// fails when the directory cannot be used and warns about the two shapes
// that lost a machine its state on 2026-12-08
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md): the
// directory is a symbolic link, so deleting the link's target somewhere else
// takes Observer's state with it, or it sits under a path whose name says
// "temporary", which people and cleanup tools delete by name.
func checkStateDir(cfg config.Config, homeDir string) Check {
	const name = "state.dir"
	path := cfg.Observer.DBPath
	if strings.HasPrefix(path, "~/") && homeDir != "" {
		path = filepath.Join(homeDir, path[2:])
	}
	r := statedir.Inspect(filepath.Dir(path))
	if !r.Verdict.Usable() {
		return Check{Name: name, Status: StatusFail, Message: r.Summary(), Details: nonEmpty(r.Remedy())}
	}
	resolved := r.Wanted
	if real, err := filepath.EvalSymlinks(r.Wanted); err == nil {
		resolved = real
	}
	var warns []string
	if r.LinkTarget != "" {
		warns = append(warns, fmt.Sprintf("%s is a symbolic link to %s: if that target is deleted or moved, Observer loses its database and settings. Keep the directory itself at %s.", r.Wanted, r.LinkTarget, r.Wanted))
	}
	if seg, ok := statedir.DisposableSegment(resolved); ok {
		warns = append(warns, fmt.Sprintf("it resolves to %s, under a folder named %q: people and cleanup tools delete folders with such names. Move it somewhere that does not read as temporary.", resolved, seg))
	}
	if len(warns) > 0 {
		return Check{Name: name, Status: StatusWarn, Message: "the state directory is at risk of being deleted by mistake", Details: warns}
	}
	return Check{Name: name, Status: StatusOK, Message: resolved}
}

// nonEmpty returns s as a one-element slice, or nil when s is empty.
func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}
