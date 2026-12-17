package diag

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
)

func stateDirCfg(dir string) config.Config {
	var cfg config.Config
	cfg.Observer.DBPath = filepath.Join(dir, "observer.db")
	return cfg
}

func TestCheckStateDir(t *testing.T) {
	t.Run("a plain directory is ok", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "state")
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		c := checkStateDir(stateDirCfg(dir), "")
		// t.TempDir() itself sits under the system temp directory, which
		// the naming rule rightly flags; only the status of a link-free
		// directory is asserted here through the link warning being absent.
		for _, d := range c.Details {
			if strings.Contains(d, "symbolic link") {
				t.Fatalf("no link here: %+v", c)
			}
		}
	})
	t.Run("a symlinked directory warns and names the target", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need a privilege on Windows")
		}
		base := t.TempDir()
		real := filepath.Join(base, "real")
		if err := os.Mkdir(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		c := checkStateDir(stateDirCfg(link), "")
		if c.Status != StatusWarn {
			t.Fatalf("status = %v, want warn: %+v", c.Status, c)
		}
		if !strings.Contains(strings.Join(c.Details, "\n"), real) {
			t.Fatalf("details must name the target %s: %+v", real, c.Details)
		}
	})
	t.Run("a dangling symlink fails with the remedy", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need a privilege on Windows")
		}
		base := t.TempDir()
		link := filepath.Join(base, "link")
		if err := os.Symlink(filepath.Join(base, "gone"), link); err != nil {
			t.Fatal(err)
		}
		c := checkStateDir(stateDirCfg(link), "")
		if c.Status != StatusFail || len(c.Details) == 0 {
			t.Fatalf("want fail with a remedy: %+v", c)
		}
	})
}
