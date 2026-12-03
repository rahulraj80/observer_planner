//go:build !sbo_omit_security && !sbo_omit_security_scan_opengrep && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/secengine"
	"github.com/marmutapp/superbased-observer/internal/secrulepack"
	"github.com/marmutapp/superbased-observer/internal/secscan"
	"github.com/marmutapp/superbased-observer/internal/secscan/opengrep"
)

// security_assess_box_opengrep.go runs the existing Opengrep driver inside the
// box (W2 phase 1, step sast). The driver is the one `observer security code
// scan` uses, unchanged: its flags, caps, canary self-test and exit-code table
// are kept; only its runner is the box's (internal/boxexec). The binary is the
// pinned one this machine installed and verified, uploaded and re-hashed in the
// box; the rule pack is the signed one this machine loaded, uploaded the same
// way. The box has no network, so nothing is fetched there.

// boxOpengrepIn is what one SAST step needs from the machine.
type boxOpengrepIn struct {
	// Installed is the path of the engine this machine installed and verified;
	// "" reads as not installed.
	Installed string
	Pack      *secrulepack.Pack
	Managed   bool
	Manifest  *secengine.ManifestPins
	Jobs      int
}

// errBoxEngineUnpinned: the engine on this machine is not one a pin vouches for,
// so it is never put in a box.
var errBoxEngineUnpinned = errors.New("the engine on this machine is not one of the pinned builds, so it is not uploaded")

// errBoxNotInstalled: the engine or its rule pack is not on this machine.
var errBoxNotInstalled = errors.New("Opengrep or its rule pack is not available on this machine")

// boxOpengrepTarget is the opengrep run's directory names in the box.
func (s *boxSession) boxOpengrepDirs() (pack, cache, out string) {
	return s.L.Pack, path.Join(s.L.Cache, "opengrep"), path.Join(s.L.Out, "opengrep")
}

// prepareOpengrep verifies the engine against its pin on this machine, then
// uploads it and the rule pack. Nothing is uploaded for an engine no pin
// vouches for.
func (s *boxSession) prepareOpengrep(ctx context.Context, in boxOpengrepIn) error {
	if in.Installed == "" || in.Pack == nil {
		return errBoxNotInstalled
	}
	sum, err := fileSHA256(in.Installed)
	if err != nil {
		return fmt.Errorf("Opengrep is not installed on this machine: %w", err)
	}
	d := secengine.Decide(secengine.Input{GOOS: "linux", GOARCH: "amd64", Digest: sum, Managed: in.Managed, Manifest: in.Manifest, Tree: secengine.TreeNone})
	if d.Status != secengine.StatusVerified {
		return errBoxEngineUnpinned
	}
	if err := s.uploadTool(ctx, in.Installed, path.Join(s.L.Bin, "opengrep"), sum, 0o755); err != nil {
		return err
	}
	packDir, cache, out := s.boxOpengrepDirs()
	if err := s.uploadBytes(ctx, packDir, in.Pack.Files()); err != nil {
		return fmt.Errorf("the rule pack could not be put in the box: %w", err)
	}
	return s.mkdirs(ctx, cache, out)
}

// scanOpengrep runs the driver over the uploaded tree. localRoot is the project's
// root on this machine, which findings are keyed on.
func (s *boxSession) scanOpengrep(ctx context.Context, in boxOpengrepIn, localRoot string) (secscan.Result, opengrep.Scanned, error) {
	packDir, cache, out := s.boxOpengrepDirs()
	env := opengrep.Env{
		Runner: s.Runner, Isolate: s.isolate, IsolatedRunner: s.isolatedRunner(),
		Pack: in.Pack, PackDir: packDir, CacheDir: cache, OutDir: out,
		Managed: in.Managed, Manifest: in.Manifest,
		// The box's unpacked tree is not checked against a record: the binary's
		// digest is the root, and the box is deleted after the run.
		State:    nil,
		ReadFile: func(p string, limit int64) ([]byte, error) { return s.readFile(p, limit) },
		Jobs:     in.Jobs, GOOS: "linux", GOARCH: "amd64",
		Installed: path.Join(s.L.Bin, "opengrep"),
		Now:       time.Now,
	}
	return opengrep.New(env).ScanFiles(ctx, secscan.Target{ProjectRoot: localRoot, CheckoutRoot: s.L.Src})
}

// ---- the seam's step ----

func init() {
	boxScanEngines["sast"] = boxScanEngine{avail: (*boxWire).opengrepAvail, run: boxRunOpengrep}
}

// opengrepIn gathers what one SAST step needs from this machine: the installed
// engine, the rule pack and whether the org's pins hold. A refusal is the closed
// code the step reports.
func (w *boxWire) opengrepIn() (boxOpengrepIn, string, string) {
	if !codeScanSelected(componentSnapshotForConfig(w.cfg)) {
		return boxOpengrepIn{}, "not_installed", "Opengrep's component is not selected on this machine (observer components status)."
	}
	installed := codeInstalledPath()
	if fi, err := os.Lstat(installed); installed == "" || err != nil || !fi.Mode().IsRegular() {
		return boxOpengrepIn{}, "not_installed", "Opengrep is not installed on this machine (observer security code install)."
	}
	resolved, err := config.ResolveGlobalPath(w.configPath)
	if err != nil {
		return boxOpengrepIn{}, "not_installed", "Opengrep's settings could not be read."
	}
	cs := codeRulesStore(resolved)
	pack, err := loadCodePack(cs, codeRulesTrust())
	if err != nil {
		return boxOpengrepIn{}, "not_installed", "The rule pack on this machine does not validate."
	}
	in := boxOpengrepIn{Installed: installed, Pack: pack.Pack, Manifest: loadEngineManifest(cs, codeRulesTrust()), Jobs: 1}
	in.Managed = w.managed != nil && w.managed()
	return in, "", ""
}

// opengrepAvail is the plan's word for the step.
func (w *boxWire) opengrepAvail() dashapi.BoxEngine {
	if _, code, why := w.opengrepIn(); code != "" {
		return dashapi.BoxEngine{Code: code, Reason: why}
	}
	return dashapi.BoxEngine{Available: true}
}

// boxRunOpengrep runs the existing driver over the tree in the box and returns
// what it said.
func boxRunOpengrep(ctx context.Context, r *assessBoxRun, s *boxSession) dashapi.BoxStepRaw {
	in, code, _ := r.w.opengrepIn()
	if code != "" {
		return boxNotRun("sast", code)
	}
	if err := s.prepareOpengrep(ctx, in); err != nil {
		reason := "upload_failed"
		switch {
		case errors.Is(err, errBoxEngineUnpinned):
			reason = "driver_unverified"
		case errors.Is(err, errBoxNotInstalled):
			reason = "not_installed"
		}
		return boxNotRun("sast", reason)
	}
	start := time.Now()
	res, scanned, err := s.scanOpengrep(ctx, in, r.treeRoot())
	raw := dashapi.BoxStepRaw{
		Step: "sast", Ran: true, EngineOutcome: string(res.Coverage.Outcome), EngineReason: res.Coverage.Reason,
		EngineCanary: scanned.Canary, Engine: "Opengrep", Version: res.Engine.Version, Digest: res.Engine.Digest,
		Files: res.Coverage.FilesScanned, Seconds: int(time.Since(start).Seconds()), Notes: res.Coverage.Notes,
	}
	if err != nil && raw.EngineOutcome == "" {
		raw.EngineOutcome, raw.EngineReason = "failed", "engine_failed"
	}
	for _, f := range res.Findings {
		raw.Findings = append(raw.Findings, boxFindingOf("sast", "opengrep", f))
	}
	return raw
}
