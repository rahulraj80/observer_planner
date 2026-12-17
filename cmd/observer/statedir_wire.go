package main

import (
	"path/filepath"

	"github.com/marmutapp/superbased-observer/internal/statedir"
)

// ensureDBDir makes the directory that holds the node database usable
// before any command opens it. It is the one place cmd/observer builds that
// directory (tests/invariant/statedir_test.go keeps it so): a directory
// that is merely missing is created, and anything else in the way (a
// symlink whose target was deleted, a file, a read-only or full filesystem)
// comes back as a *statedir.Error whose text says what is there and what to
// do. The error is returned as it is, with no prefix, because it is already
// a sentence for the person at the terminal.
func ensureDBDir(dbPath string) error {
	return statedir.Ensure(filepath.Dir(dbPath), 0o755)
}

// stateDirBlocked returns a *statedir.Error when the directory that should
// hold path cannot be used and cannot simply be created again (a symlink
// whose target was deleted, a file in the way, a read-only or full
// filesystem). It returns nil for a usable directory and for one that is
// merely missing, which a writer repairs by creating it.
//
// A daemon component that keeps a file there asks this BEFORE deciding that
// its file "was changed or removed outside the daemon": when the whole
// directory is gone the file was not tampered with, the writer's own next
// write is about to fail, and saying "tamper" every interval hides the real
// fault (GUARD-STATEDIR-1 in docs/security.md).
func stateDirBlocked(path string) error {
	r := statedir.Inspect(filepath.Dir(path))
	if r.Verdict == statedir.OK || r.Verdict == statedir.Missing {
		return nil
	}
	return &statedir.Error{Report: r}
}
