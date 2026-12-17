package invariant

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The directory that holds the node database is built in one place,
// cmd/observer's ensureDBDir, which answers through internal/statedir. On
// 2026-12-08 seven commands each called os.MkdirAll on it by hand, and when
// the directory turned out to be a symlink whose target had been deleted,
// every one of them printed "mkdir ~/.observer: file exists"
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md). A new
// command that builds the directory by hand brings that message back.
//
// The needle is assembled from fragments so this file never matches itself.
var rawDBDirMkdir = regexp.MustCompile(`os\.MkdirAll\(\s*filepath\.Dir\(\s*[A-Za-z_.]*` + `Observer\.` + `DBPath\s*\)`)

func TestDBDirIsBuiltOnlyThroughStatedir(t *testing.T) {
	t.Parallel()
	root := repoRoot(t)
	for _, sub := range []string{"cmd", "internal"} {
		base := filepath.Join(root, sub)
		err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			body, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			if rawDBDirMkdir.Match(body) {
				rel, _ := filepath.Rel(root, path)
				t.Errorf("%s creates the database directory with os.MkdirAll: call ensureDBDir (cmd/observer/statedir_wire.go) or statedir.Ensure so a directory that cannot be used is reported with what is in the way and the remedy", filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", base, err)
		}
	}
}
