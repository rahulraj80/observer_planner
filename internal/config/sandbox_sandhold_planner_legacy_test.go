package config

import (
	"os"
	"path/filepath"
	"testing"
)

// TestPlannerSandholdTableStillCounts: a planner install's
// [terminal.sandbox.hosted.sandhold] keeps its default profile and box binary
// after the upgrade; the new table wins where the file sets both.
func TestPlannerSandholdTableStillCounts(t *testing.T) {
	cases := []struct {
		name         string
		body         string
		wantTemplate string
		wantBinary   string
	}{
		{"old table only", "[terminal.sandbox.hosted.sandhold]\ntemplate = \"py-dev\"\nbox_binary = \"/opt/observer-linux\"\n", "py-dev", "/opt/observer-linux"},
		{"new table wins", "[terminal.sandbox.hosted.sandhold]\ntemplate = \"old\"\n\n[terminal.sandbox.sandhold]\ntemplate = \"new\"\n", "new", ""},
		{"each key on its own", "[terminal.sandbox.hosted.sandhold]\ntemplate = \"old\"\nbox_binary = \"/b\"\n\n[terminal.sandbox.sandhold]\ntemplate = \"new\"\n", "new", "/b"},
		{"new table only", "[terminal.sandbox.sandhold]\ntemplate = \"new\"\n", "new", ""},
		{"neither", "[terminal.sandbox]\nenabled = false\n", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg := Default()
			if _, err := mergeTOMLFile(&cfg, path); err != nil {
				t.Fatal(err)
			}
			got := cfg.Terminal.Sandbox.SandHold
			if got.Template != tc.wantTemplate || got.BoxBinary != tc.wantBinary {
				t.Fatalf("template %q box_binary %q, want %q %q", got.Template, got.BoxBinary, tc.wantTemplate, tc.wantBinary)
			}
		})
	}
}
