//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/componentstate"
	"github.com/marmutapp/superbased-observer/internal/componentsvc"
	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/sandboxbackend"
)

// sandbox_sandhold_use.go is "Use SandHold" (Rahul, 2026-11-29: from a
// fresh install to an agent in a SandHold box with clicks only): the one
// change that makes this machine's sandboxed terminals run on SandHold, and
// "Stop using SandHold", which puts back what it changed.
//
// Use SandHold changes exactly four settings, each shown before it is made
// (the dashboard's list and the CLI's lines are this file's plan):
//
//  1. the terminals.sandbox.sandhold component on, through componentsvc
//     (the one writer of [components], preview then apply bound to it);
//  2. [terminal.sandbox] enabled = true (sandboxed launches on);
//  3. [terminal.sandbox] backends with sandhold first (the rest kept, in
//     their order), so New Terminal's Isolation picker starts on SandHold;
//  4. [terminal.sandbox] default_on = true ("Run in sandbox" starts
//     checked).
//
// The three [terminal.sandbox] keys go through setup's writer
// (sandboxSetupConfigWriter: the config write lock, validation, then a
// structural, comment-keeping patch of only those keys, never a
// re-serialized file), and the running daemon picks them up at once
// (applySandboxConfigLive): the sandbox runtime rebuilds its drivers from the
// file, so no restart is needed.
//
// It never touches [terminal.launch]: allowing an agent, fresh launches and a
// project folder is New Terminal's first-launch consent (POST
// /api/terminal/first-launch), asked when the person picks the agent and the
// folder. It contacts nothing: connecting to a node stays the card's
// Connect.
//
// What it changed, and each key's earlier value, is kept in
// ~/.observer/sandbox-hosted/sandhold/use.json (owner only), so Stop using
// SandHold restores exactly those keys, and only where the person has not
// changed them again since.

// sandholdUseVersion is the record's format.
const sandholdUseVersion = 1

// The settings Use SandHold changes, by the name the person reads.
const (
	sandholdUseKeyComponent = "components: " + sandholdComponent
	sandholdUseKeyEnabled   = "terminal.sandbox.enabled"
	sandholdUseKeyBackends  = "terminal.sandbox.backends"
	sandholdUseKeyDefaultOn = "terminal.sandbox.default_on"
)

// sandholdUseChange is one setting a step changes, in words and as values.
type sandholdUseChange struct {
	// Setting names the key ("terminal.sandbox.enabled") or the component.
	Setting string `json:"setting"`
	// Label is what the change does, in plain words.
	Label string `json:"label"`
	From  string `json:"from"`
	To    string `json:"to"`
}

// sandholdUseView is where Use SandHold stands: what it would change, or,
// once in use, what Stop using SandHold would put back.
type sandholdUseView struct {
	// InUse: sandboxed terminals run on SandHold by default here (the
	// component on, sandboxing on, sandhold first, Run in sandbox checked).
	InUse bool `json:"in_use"`
	// Changes is what Use SandHold would change (empty once in use), and
	// Fingerprint what the apply must name.
	Changes     []sandholdUseChange `json:"changes"`
	Fingerprint string              `json:"fingerprint,omitempty"`
	// CanUndo: Use SandHold made changes here that Stop using SandHold can
	// put back; Undo lists them, UndoFingerprint is what the undo names,
	// and Kept names the keys changed again since, which it leaves alone.
	CanUndo         bool                `json:"can_undo"`
	Undo            []sandholdUseChange `json:"undo"`
	UndoFingerprint string              `json:"undo_fingerprint,omitempty"`
	Kept            []string            `json:"kept,omitempty"`
	// Refused is why Use SandHold cannot run here ("" when it can).
	Refused string `json:"refused,omitempty"`
	// Note is one sentence after an apply or undo ("" when nothing to say).
	Note string `json:"note,omitempty"`
}

// sandholdUseRecord is what Use SandHold changed and each key's earlier
// value: nil fields are keys it left as they were.
type sandholdUseRecord struct {
	Version int       `json:"version"`
	At      time.Time `json:"at"`
	// Component is how the component was before: "add" (Use added it to the
	// add list), "remove" (it was in the remove list) or "" (unchanged).
	Component string `json:"component,omitempty"`
	// Enabled and DefaultOn are the earlier values of the keys Use set to
	// true.
	Enabled   *bool `json:"enabled,omitempty"`
	DefaultOn *bool `json:"default_on,omitempty"`
	// BackendsChanged: Use rewrote backends; BackendsBefore is the earlier
	// list as the file held it (nil: the key was not set) and BackendsSet
	// the list Use wrote.
	BackendsChanged bool     `json:"backends_changed,omitempty"`
	BackendsBefore  []string `json:"backends_before"`
	BackendsSet     []string `json:"backends_set,omitempty"`
}

// sandholdUseState is what the plan reads.
type sandholdUseState struct {
	cfg      config.Config
	snap     componentstate.Snapshot
	selected bool
}

// sandholdUseLoad reads the config at configPath (the path the daemon or
// the CLI was given; "" is the default config).
func sandholdUseLoad(configPath string) (sandholdUseState, error) {
	path, err := config.ResolveGlobalPath(configPath)
	if err != nil {
		return sandholdUseState{}, err
	}
	cfg, err := config.Load(config.LoadOptions{GlobalPath: path})
	if err != nil {
		return sandholdUseState{}, err
	}
	snap := componentSnapshotForConfig(cfg)
	return sandholdUseState{cfg: cfg, snap: snap, selected: sandboxDriverSelected(snap, sandholdComponent)}, nil
}

// sandholdUseBackends is the backends list with sandhold first and every
// other entry kept in its order.
func sandholdUseBackends(sb config.TerminalSandboxConfig) []string {
	out := []string{sandboxbackend.BackendSandHold}
	for _, b := range sandboxSetupListed(sb) {
		if b != sandboxbackend.BackendSandHold {
			out = append(out, b)
		}
	}
	return out
}

// sandholdUseList renders a backends list for the person.
func sandholdUseList(xs []string) string {
	if len(xs) == 0 {
		return "[]"
	}
	return "[" + strings.Join(xs, ", ") + "]"
}

// sandholdUseChanges is what Use SandHold would change under st, top down.
func sandholdUseChanges(st sandholdUseState) []sandholdUseChange {
	sb := st.cfg.Terminal.Sandbox
	var out []sandholdUseChange
	if !st.selected {
		out = append(out, sandholdUseChange{Setting: sandholdUseKeyComponent, Label: "Turn on SandHold sandboxes (the component)", From: "off", To: "on"})
	}
	if !sb.Enabled {
		out = append(out, sandholdUseChange{Setting: sandholdUseKeyEnabled, Label: "Turn on sandboxed launches", From: "false", To: "true"})
	}
	listed := sandboxSetupListed(sb)
	if want := sandholdUseBackends(sb); !slices.Equal(listed, want) {
		out = append(out, sandholdUseChange{Setting: sandholdUseKeyBackends, Label: "Put SandHold first in the sandbox backends, so New Terminal starts on it", From: sandholdUseList(listed), To: sandholdUseList(want)})
	}
	if !sb.DefaultOn {
		out = append(out, sandholdUseChange{Setting: sandholdUseKeyDefaultOn, Label: "Start New Terminal with Run in sandbox checked", From: "false", To: "true"})
	}
	return out
}

// sandholdUseFingerprint binds an apply or an undo to the list the person
// saw.
func sandholdUseFingerprint(kind string, changes []sandholdUseChange) string {
	if len(changes) == 0 {
		return ""
	}
	b, _ := json.Marshal(changes)
	h := sha256.Sum256(append([]byte(kind+"\n"), b...))
	return hex.EncodeToString(h[:])[:24]
}

// sandholdUseRecordPath is the record of what Use SandHold changed.
func sandholdUseRecordPath(observerDir string) string {
	return filepath.Join(sandholdDir(observerDir), "use.json")
}

// sandholdUseLoadRecord reads the record: nil and no error when there is
// none.
func sandholdUseLoadRecord(observerDir string) (*sandholdUseRecord, error) {
	b, err := hostedReadOwned(sandholdUseRecordPath(observerDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r sandholdUseRecord
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("read %s: %w", sandholdUseRecordPath(observerDir), err)
	}
	return &r, nil
}

func sandholdUseSaveRecord(observerDir string, r sandholdUseRecord) error {
	r.Version = sandholdUseVersion
	return hostedWithState(observerDir, true, func() error {
		return hostedWriteOwned(sandholdUseRecordPath(observerDir), r)
	})
}

func sandholdUseDropRecord(observerDir string) error {
	return hostedWithState(observerDir, false, func() error {
		err := os.Remove(sandholdUseRecordPath(observerDir))
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	})
}

// sandholdUndoStep is one key Stop using SandHold puts back.
type sandholdUndoStep struct {
	change sandholdUseChange
	apply  func(c *config.Config)
}

// sandholdUndoPlan is what Stop using SandHold would do under st with rec:
// the steps for the keys still as Use set them, and the names of those the
// person changed again since (left alone).
func sandholdUndoPlan(st sandholdUseState, rec *sandholdUseRecord) (steps []sandholdUndoStep, component string, kept []string) {
	if rec == nil {
		return nil, "", nil
	}
	sb := st.cfg.Terminal.Sandbox
	switch rec.Component {
	case "add", "remove":
		if st.selected {
			component = rec.Component
		} else {
			kept = append(kept, sandholdUseKeyComponent)
		}
	}
	if rec.Enabled != nil {
		if sb.Enabled {
			prev := *rec.Enabled
			steps = append(steps, sandholdUndoStep{
				change: sandholdUseChange{Setting: sandholdUseKeyEnabled, Label: "Turn sandboxed launches back off", From: "true", To: fmt.Sprint(prev)},
				apply:  func(c *config.Config) { c.Terminal.Sandbox.Enabled = prev },
			})
		} else {
			kept = append(kept, sandholdUseKeyEnabled)
		}
	}
	if rec.BackendsChanged {
		listed := sandboxSetupListed(sb)
		if slices.Equal(listed, rec.BackendsSet) {
			prev := slices.Clone(rec.BackendsBefore)
			shown := prev
			if len(shown) == 0 {
				shown = sandboxSetupListed(config.TerminalSandboxConfig{Backend: sb.Backend})
			}
			steps = append(steps, sandholdUndoStep{
				change: sandholdUseChange{Setting: sandholdUseKeyBackends, Label: "Put the sandbox backends back as they were", From: sandholdUseList(listed), To: sandholdUseList(shown)},
				apply:  func(c *config.Config) { c.Terminal.Sandbox.Backends = prev },
			})
		} else {
			kept = append(kept, sandholdUseKeyBackends)
		}
	}
	if rec.DefaultOn != nil {
		if sb.DefaultOn {
			prev := *rec.DefaultOn
			steps = append(steps, sandholdUndoStep{
				change: sandholdUseChange{Setting: sandholdUseKeyDefaultOn, Label: "Start New Terminal with Run in sandbox unchecked again", From: "true", To: fmt.Sprint(prev)},
				apply:  func(c *config.Config) { c.Terminal.Sandbox.DefaultOn = prev },
			})
		} else {
			kept = append(kept, sandholdUseKeyDefaultOn)
		}
	}
	return steps, component, kept
}

// sandholdUndoChanges lists the undo for the person, the component first.
func sandholdUndoChanges(steps []sandholdUndoStep, component string) []sandholdUseChange {
	var out []sandholdUseChange
	if component != "" {
		// The SDK's sandboxes for AI apps (apps.sandbox) require this
		// component, so they go off with it; a removal also writes them to
		// the remove list (componentsvc's cascade), and the label says so.
		out = append(out, sandholdUseChange{Setting: sandholdUseKeyComponent, Label: "Turn SandHold sandboxes (the component) back off; sandboxes for your AI apps, which run on it, go off too", From: "on", To: "off"})
	}
	for _, s := range steps {
		out = append(out, s.change)
	}
	return out
}

// sandholdUseView reads where Use SandHold stands (local facts only).
func sandholdUsePlanView(configPath, observerDir string) (sandholdUseView, error) {
	st, err := sandholdUseLoad(configPath)
	if err != nil {
		return sandholdUseView{}, err
	}
	rec, err := sandholdUseLoadRecord(observerDir)
	if err != nil {
		return sandholdUseView{}, err
	}
	v := sandholdUseView{Changes: sandholdUseChanges(st), Undo: []sandholdUseChange{}}
	v.InUse = len(v.Changes) == 0
	v.Fingerprint = sandholdUseFingerprint("use", v.Changes)
	steps, component, kept := sandholdUndoPlan(st, rec)
	v.Undo = sandholdUndoChanges(steps, component)
	if v.Undo == nil {
		v.Undo = []sandholdUseChange{}
	}
	if v.Changes == nil {
		v.Changes = []sandholdUseChange{}
	}
	v.CanUndo = len(v.Undo) > 0
	v.UndoFingerprint = sandholdUseFingerprint("undo", v.Undo)
	v.Kept = kept
	if !v.InUse && st.cfg.Terminal.Sandbox.PinnedNoBackend != "" {
		v.Refused = "Your organization sets this machine's sandbox backends, so SandHold cannot be put first here."
	}
	return v, nil
}

// The refusals of an apply or an undo (the routes' codes).
var (
	errSandholdUseStale   = errors.New("the settings changed since this list was shown; look at it again")
	errSandholdUseNothing = errors.New("nothing to change")
)

// sandholdUseIO is what an apply or an undo writes through (tests replace
// the component change and the live apply).
type sandholdUseIO struct {
	componentChange func(ctx context.Context, ch componentsvc.Change) error
	writeConfig     func(ctx context.Context, apply func(*config.Config) error) error
	// applyLive makes the running daemon read [terminal.sandbox] again and
	// answers one of the sandboxLive* outcomes.
	applyLive func(ctx context.Context) string
}

// sandholdUseIOFor is the production writer for surface ("dashboard" in the
// daemon, "cli" otherwise).
func sandholdUseIOFor(configPath, surface string) sandholdUseIO {
	live := sandboxLiveApplyFor(surface, configPath)
	return sandholdUseIO{
		componentChange: func(ctx context.Context, ch componentsvc.Change) error {
			return sandboxSetupComponentChange(ctx, configPath, ch, surface)
		},
		writeConfig: sandboxSetupConfigWriter(configPath),
		applyLive:   func(ctx context.Context) string { return live(ctx, sandboxbackend.BackendSandHold) },
	}
}

// sandholdUseApply makes the changes the person saw (fingerprint) and keeps
// the record of each key's earlier value. The record is written before the
// first change, so a change cut off part way can still be undone.
func sandholdUseApply(ctx context.Context, configPath, observerDir, fingerprint string, io sandholdUseIO) (sandholdUseView, []sandholdUseChange, error) {
	st, err := sandholdUseLoad(configPath)
	if err != nil {
		return sandholdUseView{}, nil, err
	}
	changes := sandholdUseChanges(st)
	if len(changes) == 0 {
		v, err := sandholdUsePlanView(configPath, observerDir)
		return v, nil, errors.Join(errSandholdUseNothing, err)
	}
	if fingerprint != sandholdUseFingerprint("use", changes) {
		return sandholdUseView{}, nil, errSandholdUseStale
	}
	if st.cfg.Terminal.Sandbox.PinnedNoBackend != "" {
		return sandholdUseView{}, nil, errors.New("your organization sets this machine's sandbox backends")
	}
	prev, err := sandholdUseLoadRecord(observerDir)
	if err != nil {
		return sandholdUseView{}, nil, err
	}
	rec := sandholdUseRecord{At: time.Now().UTC()}
	if prev != nil {
		// A second Use after the person turned something back off by hand:
		// the earlier values stay the first record's.
		rec = *prev
	}
	sb := st.cfg.Terminal.Sandbox
	if !st.selected && rec.Component == "" {
		rec.Component = "add"
		if slices.Contains(st.cfg.Components.Remove, sandholdComponent) {
			rec.Component = "remove"
		}
	}
	if !sb.Enabled && rec.Enabled == nil {
		f := false
		rec.Enabled = &f
	}
	if !sb.DefaultOn && rec.DefaultOn == nil {
		f := false
		rec.DefaultOn = &f
	}
	want := sandholdUseBackends(sb)
	if !slices.Equal(sandboxSetupListed(sb), want) {
		if !rec.BackendsChanged {
			rec.BackendsBefore = slices.Clone(sb.Backends)
		}
		rec.BackendsChanged, rec.BackendsSet = true, want
	}
	if err := sandholdUseSaveRecord(observerDir, rec); err != nil {
		return sandholdUseView{}, nil, fmt.Errorf("keep the record of what changes: %w", err)
	}
	if !st.selected {
		if err := io.componentChange(ctx, componentsvc.Change{Add: []string{sandholdComponent}}); err != nil {
			return sandholdUseView{}, nil, err
		}
	}
	err = io.writeConfig(ctx, func(c *config.Config) error {
		c.Terminal.Sandbox.Enabled = true
		c.Terminal.Sandbox.DefaultOn = true
		c.Terminal.Sandbox.Backends = sandholdUseBackends(c.Terminal.Sandbox)
		return nil
	})
	if err != nil {
		return sandholdUseView{}, nil, err
	}
	note := sandholdUseLiveNote(ctx, io)
	v, err := sandholdUsePlanView(configPath, observerDir)
	v.Note = note
	return v, changes, err
}

// sandholdUseUndo puts back what Use SandHold changed (the list the person
// saw: fingerprint) and drops the record.
func sandholdUseUndo(ctx context.Context, configPath, observerDir, fingerprint string, io sandholdUseIO) (sandholdUseView, []sandholdUseChange, error) {
	st, err := sandholdUseLoad(configPath)
	if err != nil {
		return sandholdUseView{}, nil, err
	}
	rec, err := sandholdUseLoadRecord(observerDir)
	if err != nil {
		return sandholdUseView{}, nil, err
	}
	steps, component, _ := sandholdUndoPlan(st, rec)
	changes := sandholdUndoChanges(steps, component)
	if len(changes) == 0 {
		// Nothing left to put back (the person changed every key again):
		// the record has done its work.
		if rec != nil {
			_ = sandholdUseDropRecord(observerDir)
		}
		v, err := sandholdUsePlanView(configPath, observerDir)
		return v, nil, errors.Join(errSandholdUseNothing, err)
	}
	if fingerprint != sandholdUseFingerprint("undo", changes) {
		return sandholdUseView{}, nil, errSandholdUseStale
	}
	if len(steps) > 0 {
		err := io.writeConfig(ctx, func(c *config.Config) error {
			for _, s := range steps {
				s.apply(c)
			}
			return nil
		})
		if err != nil {
			return sandholdUseView{}, nil, err
		}
	}
	switch component {
	case "add":
		// Back to the add list without the component, not onto the remove
		// list: the [components] block reads as it did before.
		cur := st.cfg.Components
		add := slices.DeleteFunc(slices.Clone(cur.Add), func(id string) bool { return id == sandholdComponent })
		if err := io.componentChange(ctx, componentsvc.Change{Reset: true, Add: add, Remove: slices.Clone(cur.Remove)}); err != nil {
			return sandholdUseView{}, nil, err
		}
	case "remove":
		if err := io.componentChange(ctx, componentsvc.Change{Remove: []string{sandholdComponent}}); err != nil {
			return sandholdUseView{}, nil, err
		}
	}
	if err := sandholdUseDropRecord(observerDir); err != nil {
		return sandholdUseView{}, nil, err
	}
	note := sandholdUseLiveNote(ctx, io)
	v, err := sandholdUsePlanView(configPath, observerDir)
	v.Note = note
	return v, changes, err
}

// sandholdUseLiveNote asks the running daemon to apply the change and says
// so only when it may need a restart.
func sandholdUseLiveNote(ctx context.Context, io sandholdUseIO) string {
	if io.applyLive == nil {
		return ""
	}
	return sandboxLiveApplyNotes[io.applyLive(ctx)]
}
