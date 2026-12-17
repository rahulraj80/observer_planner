package config

import (
	"bytes"
	"strings"

	"github.com/BurntSushi/toml"
)

// Fork delta (observer_planner upgrade path, lane A 2026-12-14): before the
// planner was generated from this tree, its SandHold row kept its table at
// [terminal.sandbox.hosted.sandhold] (template, the default profile that
// `observer sandbox profiles` and the profile picker write, and box_binary).
// Upstream's row reads [terminal.sandbox.sandhold], so a planner install
// would silently lose its default profile on upgrade. The loader reads the
// old table as an alias: a key the file does not also set under the new
// table is taken from the old one. No field declares the old table, so the
// next full re-marshal (a dashboard save, `observer config set`) writes the
// values under the new table only, which moves them durably.

// plannerSandholdLegacy is the old table's two keys.
type plannerSandholdLegacy struct {
	Terminal struct {
		Sandbox struct {
			Hosted struct {
				SandHold struct {
					Template  *string `toml:"template"`
					BoxBinary *string `toml:"box_binary"`
				} `toml:"sandhold"`
			} `toml:"hosted"`
		} `toml:"sandbox"`
	} `toml:"terminal"`
}

// applyPlannerSandholdLegacy copies the old table's keys onto cfg where meta
// (the same file's decode) does not define the new key. A body without the
// old table, or one that does not decode, changes nothing.
func applyPlannerSandholdLegacy(cfg *Config, body []byte, meta toml.MetaData) {
	if !bytes.Contains(body, []byte("sandhold")) {
		return
	}
	var probe plannerSandholdLegacy
	if _, err := toml.Decode(string(body), &probe); err != nil {
		return
	}
	old := probe.Terminal.Sandbox.Hosted.SandHold
	if old.Template != nil && !meta.IsDefined("terminal", "sandbox", "sandhold", "template") {
		cfg.Terminal.Sandbox.SandHold.Template = strings.TrimSpace(*old.Template)
	}
	if old.BoxBinary != nil && !meta.IsDefined("terminal", "sandbox", "sandhold", "box_binary") {
		cfg.Terminal.Sandbox.SandHold.BoxBinary = strings.TrimSpace(*old.BoxBinary)
	}
}
