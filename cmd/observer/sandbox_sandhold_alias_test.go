//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandbox_sandhold_alias_test.go: when SandHold's public node keeps a former
// name as an alias (none in production since 2026-12-16; these tests
// install one). A machine that connected under the old name keeps its saved
// connection and its device key as they are, and they count as the default
// node's.

const (
	sandholdNewDefault = "https://sandhold.superbased.app:48000"
	sandholdOldDefault = "https://sandhold-old.example:48000"
	sandholdOtherNode  = "https://node.example:48000"
)

func init() { sandhold.DefaultNodeAliases = []string{sandholdOldDefault} }

// TestSandholdDeviceKeyAcrossNames: a device key made under the old name is
// found for the new one (the same account), its record is not rewritten,
// and Disconnect removes it under either name; an unrelated node's lookup
// never sees it.
func TestSandholdDeviceKeyAcrossNames(t *testing.T) {
	if sandhold.DefaultNode != sandholdNewDefault {
		t.Fatalf("DefaultNode %s", sandhold.DefaultNode)
	}
	cases := []struct {
		name   string
		madeAt string
		lookup string
		found  bool
	}{
		{"made old, looked up new", sandholdOldDefault, sandholdNewDefault, true},
		{"made old, looked up old", sandholdOldDefault, sandholdOldDefault, true},
		{"made new, looked up old", sandholdNewDefault, sandholdOldDefault, true},
		{"made new, looked up new", sandholdNewDefault, sandholdNewDefault, true},
		{"made old, unrelated node", sandholdOldDefault, sandholdOtherNode, false},
		{"made at an unrelated node, looked up new", sandholdOtherNode, sandholdNewDefault, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			deps, _ := sandholdTestDeps(t)
			k, err := sandhold.NewDeviceKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			rec := sandhold.DeviceRecord{URL: c.madeAt, Key: k, Accepted: sandhold.Accept{Terms: "t1", DPA: "d1"}, Created: time.Now().UTC()}
			if err := sandholdSaveDevice(deps.observerDir, rec); err != nil {
				t.Fatal(err)
			}
			dev, err := sandholdLoadDevice(deps.observerDir, c.lookup)
			if err != nil {
				t.Fatal(err)
			}
			if (dev != nil) != c.found {
				t.Fatalf("found %v, want %v", dev != nil, c.found)
			}
			if dev == nil {
				return
			}
			if dev.Key.ID() != k.ID() || dev.URL != c.madeAt {
				t.Errorf("record %s for %s, want the key made at %s", dev.Key.ID(), dev.URL, c.madeAt)
			}
			if err := sandholdForgetDevice(deps.observerDir, c.lookup); err != nil {
				t.Fatal(err)
			}
			for _, n := range []string{sandholdOldDefault, sandholdNewDefault} {
				if d, _ := sandholdLoadDevice(deps.observerDir, n); d != nil {
					t.Errorf("after forgetting %s, a key is still found for %s", c.lookup, n)
				}
			}
		})
	}
}

// TestSandholdConnectTargetAcrossNames: a saved connection keeps its own
// address (never rewritten) and reads as the default node under either of
// its names; an unrelated saved node does not, and nothing saved picks the
// new name.
func TestSandholdConnectTargetAcrossNames(t *testing.T) {
	deps, _ := sandholdTestDeps(t)
	cases := []struct {
		name      string
		saved     string
		node      string
		defaulted bool
	}{
		{"saved on the old name", sandholdOldDefault, sandholdOldDefault, true},
		{"saved on the new name", sandholdNewDefault, sandholdNewDefault, true},
		{"saved on an unrelated node", sandholdOtherNode, sandholdOtherNode, false},
		{"nothing saved", "", sandholdNewDefault, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var saved *sandhold.Credential
			if c.saved != "" {
				saved = &sandhold.Credential{URL: c.saved, Key: "k"}
			}
			node, defaulted := sandholdConnectTarget(deps, "", saved)
			if node != c.node || defaulted != c.defaulted {
				t.Errorf("target %s defaulted %v, want %s %v", node, defaulted, c.node, c.defaulted)
			}
		})
	}
}
