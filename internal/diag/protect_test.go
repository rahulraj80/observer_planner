package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
)

func protectCfg(t *testing.T) (config.Config, string) {
	t.Helper()
	base := t.TempDir()
	state := filepath.Join(base, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Observer.DBPath = filepath.Join(state, "observer.db")
	cfg.Protect.BackupDir = filepath.Join(base, "backup")
	return cfg, state
}

func TestCheckProtectRecovery(t *testing.T) {
	cfg, state := protectCfg(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	if c := checkProtectRecovery(cfg, "", now); c.Status != StatusOK {
		t.Fatalf("no record: %+v", c)
	}
	rec := `{"detected_at":"2026-12-14T07:00:00Z","summary":"the directory is gone","steps":["Created the state directory again.","Wrote the database back."],"outcome":"restored"}`
	if err := os.WriteFile(filepath.Join(state, "last-recovery.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	c := checkProtectRecovery(cfg, "", now)
	if c.Status != StatusWarn || !strings.Contains(c.Message, "the directory is gone") || len(c.Details) != 3 {
		t.Fatalf("recent recovery: %+v", c)
	}
	if c := checkProtectRecovery(cfg, "", now.Add(30*24*time.Hour)); c.Status != StatusOK {
		t.Fatalf("an old, successful recovery is no longer a warning: %+v", c)
	}
}

func TestCheckProtectFootprint(t *testing.T) {
	cfg, state := protectCfg(t)
	if c := checkProtectFootprint(cfg, ""); c.Status != StatusOK {
		t.Fatalf("no status: %+v", c)
	}
	write := func(body string) {
		if err := os.WriteFile(filepath.Join(state, "footprint.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"at":"2026-12-14T07:00:00Z","level":"polite","acting":true,"findings":["CPU use averaged 195% of one core"],"diagnosis":"busiest: internal/watcher"}`)
	if c := checkProtectFootprint(cfg, ""); c.Status != StatusWarn || len(c.Details) != 2 {
		t.Fatalf("polite: %+v", c)
	}
	write(`{"at":"2026-12-14T07:00:00Z","level":"safe_mode","acting":false,"findings":["x"]}`)
	c := checkProtectFootprint(cfg, "")
	if c.Status != StatusFail || !strings.Contains(strings.Join(c.Details, " "), "arrest is off") {
		t.Fatalf("safe mode: %+v", c)
	}
	write(`{"at":"2026-12-14T07:00:00Z","level":"normal"}`)
	if c := checkProtectFootprint(cfg, ""); c.Status != StatusOK {
		t.Fatalf("back to normal: %+v", c)
	}
	cfg.Protect.Monitor = false
	if c := checkProtectFootprint(cfg, ""); c.Status != StatusOK || !strings.Contains(c.Message, "off by choice") {
		t.Fatalf("off: %+v", c)
	}
}

func TestCheckProtectBackup(t *testing.T) {
	cfg, state := protectCfg(t)
	now := time.Now()
	if c := checkProtectBackup(cfg, "", now); c.Status != StatusOK || !strings.Contains(c.Message, "no copies yet") {
		t.Fatalf("empty: %+v", c)
	}
	if err := os.WriteFile(filepath.Join(state, "config.toml"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := statebackup.Run(state, filepath.Join(cfg.Protect.BackupDir, statebackup.SetName(state)), statebackup.Options{}); err != nil {
		t.Fatal(err)
	}
	if c := checkProtectBackup(cfg, "", now); c.Status != StatusOK || !strings.Contains(c.Message, "1 files copied") {
		t.Fatalf("after a pass: %+v", c)
	}
	inside := cfg
	inside.Protect.BackupDir = filepath.Join(state, "backup")
	if c := checkProtectBackup(inside, "", now); c.Status != StatusFail {
		t.Fatalf("inside the state directory: %+v", c)
	}
	cfg.Protect.Backup = false
	if c := checkProtectBackup(cfg, "", now); c.Status != StatusOK || !strings.Contains(c.Message, "off by choice") {
		t.Fatalf("off: %+v", c)
	}
}

func TestProtectAlertsAreEmptyWhenAllIsWellAndNameWhatIsNot(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".observer")
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Observer.DBPath = filepath.Join(state, "observer.db")
	cfg.Protect.BackupDir = filepath.Join(home, "backups")
	now := time.Now()
	// The test's state directory is under the system's temporary directory,
	// which the state.dir row rightly warns about; that row has its own
	// tests, so it is left out here.
	alerts := func() []string {
		var out []string
		for _, a := range ProtectAlerts(cfg, home, now) {
			if !strings.Contains(a, "at risk of being deleted") {
				out = append(out, a)
			}
		}
		return out
	}
	if got := alerts(); len(got) != 0 {
		t.Fatalf("a healthy install has no alerts: %v", got)
	}
	rec := `{"detected_at":"` + now.Add(-time.Hour).UTC().Format(time.RFC3339) + `","summary":"the state directory was deleted","outcome":"restored"}`
	if err := os.WriteFile(filepath.Join(state, "last-recovery.json"), []byte(rec), 0o600); err != nil {
		t.Fatal(err)
	}
	foot := `{"at":"` + now.UTC().Format(time.RFC3339) + `","level":"safe_mode","acting":true,"findings":["CPU 240% of one core"]}`
	if err := os.WriteFile(filepath.Join(state, "footprint.json"), []byte(foot), 0o600); err != nil {
		t.Fatal(err)
	}
	got := alerts()
	if len(got) != 2 {
		t.Fatalf("alerts = %v", got)
	}
	if !strings.HasPrefix(got[0], "WARN: ") || !strings.Contains(got[0], "the state directory was deleted") {
		t.Errorf("recovery alert = %q", got[0])
	}
	if !strings.HasPrefix(got[1], "FAIL: ") || !strings.Contains(got[1], "capture and backups are stopped") {
		t.Errorf("footprint alert = %q", got[1])
	}
}
