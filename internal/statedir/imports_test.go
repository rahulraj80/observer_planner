package statedir

import (
	"testing"

	"github.com/marmutapp/superbased-observer/internal/testsupport/importpin"
)

// TestNoForbiddenImports pins internal/statedir as a leaf: it is imported by
// internal/fsatomic and by every command that opens the database, so it may
// import nothing of ours and no database, HTTP or file-watching package.
func TestNoForbiddenImports(t *testing.T) {
	importpin.Check(t, importpin.Spec{
		Forbidden: []string{
			"database/sql",
			"net/http",
			"github.com/fsnotify/fsnotify",
			"github.com/marmutapp/superbased-observer/internal/store",
			"github.com/marmutapp/superbased-observer/internal/config",
		},
		Reason: "internal/statedir must stay a pure leaf package",
	})
}
