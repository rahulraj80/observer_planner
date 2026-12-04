//go:build !sbo_omit_security && !sbo_omit_security_scan_opengrep && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secassesssvc"
	"github.com/marmutapp/superbased-observer/internal/secrulepack"
)

// plantedTree is a throwaway project with one finding per kind of weakness the
// rule pack knows.
var plantedTree = map[string][]byte{
	"app.py": []byte(`import subprocess, hashlib, requests
from flask import Flask, request
app = Flask(__name__)

@app.route("/run")
def run():
    return str(eval(request.args.get("expr")))

@app.route("/ls")
def ls():
    return subprocess.check_output("ls " + request.args["d"], shell=True)

@app.route("/fetch")
def fetch():
    return requests.get(request.args["u"]).text

def store(password):
    return hashlib.md5(password.encode()).hexdigest()
`),
	"README.md": []byte("planted\n"),
}

// liveBox creates a box from a profile on the node SANDHOLD_LIVE_URL names, and
// deletes it when the test ends.
func liveBox(t *testing.T) (*boxSession, context.Context) {
	t.Helper()
	node, key := os.Getenv("SANDHOLD_LIVE_URL"), os.Getenv("SANDHOLD_LIVE_KEY")
	if node == "" || key == "" {
		t.Skip("set SANDHOLD_LIVE_URL and SANDHOLD_LIVE_KEY to run against a live node")
	}
	profile := os.Getenv("SANDHOLD_LIVE_PROFILE")
	if profile == "" {
		profile = "assess-scan"
	}
	b, err := sandhold.NewBox(node, key)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	t.Cleanup(cancel)
	run := fmt.Sprintf("live-assess-%d", time.Now().Unix())
	info, err := b.Create(ctx, sandboxremote.BoxSpec{
		RunID: run, Labels: map[string]string{sandboxremote.LabelKey: run}, Template: profile,
		TimeoutSeconds: 900, Tier: vocab.TierNone, Isolation: vocab.ClassHWVM,
	})
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	t.Logf("box %s: %s", info.ID, info.Described)
	t.Cleanup(func() {
		dctx, dcancel := context.WithTimeout(context.Background(), time.Minute)
		defer dcancel()
		if err := b.Delete(dctx, info.ID); err != nil {
			t.Errorf("delete: %v", err)
		}
	})
	s, err := newBoxSession(ctx, b, info.ID)
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx
}

// TestLiveBoxOpengrep is the W2 spike: the existing Opengrep driver, unchanged,
// over an executor in a real box. Skipped without a node.
//
//	SANDHOLD_LIVE_URL=... SANDHOLD_LIVE_KEY=... OBSERVER_LIVE_OPENGREP=/path/to/opengrep \
//	  go test ./cmd/observer -run TestLiveBoxOpengrep -v
func TestLiveBoxOpengrep(t *testing.T) {
	bin := os.Getenv("OBSERVER_LIVE_OPENGREP")
	if bin == "" {
		t.Skip("set OBSERVER_LIVE_OPENGREP to the installed Opengrep")
	}
	s, ctx := liveBox(t)
	pack, err := secrulepack.Floor()
	if err != nil {
		t.Fatal(err)
	}
	if err := s.uploadBytes(ctx, s.L.Src, plantedTree); err != nil {
		t.Fatal(err)
	}
	in := boxOpengrepIn{Installed: bin, Pack: pack, Jobs: 2}
	start := time.Now()
	if err := s.prepareOpengrep(ctx, in); err != nil {
		t.Fatal(err)
	}
	t.Logf("prepared in %s", time.Since(start).Round(time.Millisecond))
	start = time.Now()
	res, scanned, err := s.scanOpengrep(ctx, in, "/work/planted")
	t.Logf("scan took %s err=%v", time.Since(start).Round(time.Millisecond), err)
	t.Logf("outcome=%s reason=%q notes=%v passes=%+v", res.Coverage.Outcome, res.Coverage.Reason, res.Coverage.Notes, res.Coverage.Passes)
	t.Logf("engine=%+v scanned files=%v canary=%v", res.Engine, scanned.Files, scanned.Canary)
	for _, f := range res.Findings {
		t.Logf("finding %s %s:%d", f.Rule.ID, f.Location.RelPath, f.Location.StartLine)
	}
	if len(res.Findings) == 0 {
		t.Fatal("no findings from the planted tree")
	}
}

// TestLiveBoxAssess runs a whole box assessment (the scan box, the upload, the
// daemon's samples, the steps, the node's report and the delete) over a throwaway
// git repository with planted weaknesses. Skipped without a node.
//
//	OBSERVER_LIVE_HOME=/tmp/w2s/home SANDHOLD_URL=... SANDHOLD_API_KEY=... OBSERVER_LIVE_ASSESS=1 \
//	  go test ./cmd/observer -run TestLiveBoxAssess -v
func TestLiveBoxAssess(t *testing.T) {
	if os.Getenv("OBSERVER_LIVE_ASSESS") == "" || os.Getenv("SANDHOLD_API_KEY") == "" {
		t.Skip("set OBSERVER_LIVE_ASSESS=1, SANDHOLD_URL and SANDHOLD_API_KEY (and OBSERVER_LIVE_HOME to a scratch home) to run against a live node")
	}
	home := liveHome(t)
	root := t.TempDir()
	files := map[string]string{
		"app.py":           string(plantedTree["app.py"]),
		"Dockerfile":       "FROM alpine:3.20\nUSER root\nCMD [\"/bin/true\"]\n",
		"deploy.cfg":       "AWS_SECRET=AKIA" + "QWERTYUIOPASDFGH\n",
		"requirements.txt": "django==1.2\n",
	}
	for n, c := range files {
		if err := os.WriteFile(root+"/"+n, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-qm", "x"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	cfg := config.Default()
	cfgPath := home + "/.observer/config.toml"
	w := &boxWire{ctx: context.Background(), cfg: cfg, configPath: cfgPath, cache: map[string]boxFactsEntry{}}
	steps := strings.Split(os.Getenv("OBSERVER_LIVE_STEPS"), ",")
	if os.Getenv("OBSERVER_LIVE_STEPS") == "" {
		steps = []string{"sast", "secrets"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	f := w.facts(ctx, dashapi.BoxQuery{Root: root})
	t.Logf("facts: connected=%v node=%s scan=%+v run=%+v engines=%+v manifest=%d/%d scope=%q plan_mem=%d used=%d/%d", f.Connected, f.Node, f.Scan, f.Run, f.Engines, f.ManifestCount, f.ManifestBytes, f.ScopeKey, f.PlanMemoryMiB, f.UsedMinutes, f.DailyMinutes)
	out := w.runBoxAssessment(ctx, dashapi.BoxRunIn{RunID: fmt.Sprintf("%016x", time.Now().UnixNano()), Root: root, Steps: steps, Nonce: "0123456789abcdef", TestCommand: os.Getenv("OBSERVER_LIVE_TEST_COMMAND")}, dashapi.BoxRunHooks{
		Start:  func(s string) { t.Logf("start %s", s) },
		Boxes:  func(iso string) { t.Logf("box isolation: %s", iso) },
		Upload: func(n int, b int64, ex int) { t.Logf("upload files=%d bytes=%d excluded=%d", n, b, ex) },
		Done: func(raw dashapi.BoxStepRaw) {
			t.Logf("done %s ran=%v notrun=%q outcome=%q reason=%q canary=%v findings=%d files=%d secs=%d exit=%d/%v engine=%s %s", raw.Step, raw.Ran, raw.NotRunReason, raw.EngineOutcome, raw.EngineReason, raw.EngineCanary, len(raw.Findings), raw.Files, raw.Seconds, raw.Exit, raw.HasExit, raw.Engine, raw.Version)
			for _, f := range raw.Findings {
				t.Logf("  finding %s %s:%d", f.RuleID, f.Path, f.Line)
			}
			for _, l := range raw.Evidence {
				t.Logf("  evidence: %s", l)
			}
			for _, n := range raw.Notes {
				t.Logf("  note: %s", n)
			}
		},
	})
	t.Logf("stop=%q boxes_gone=%v witness=%+v report_bytes=%d", out.StopWhy, out.BoxesGone, out.Witness, len(out.WitnessJSON["scan"]))
	if !out.BoxesGone {
		t.Fatal("a box was left behind")
	}
}

// liveHome points the process at the scratch home OBSERVER_LIVE_HOME names (this
// package's TestMain pins every home variable to a throwaway folder), and returns it.
func liveHome(t *testing.T) string {
	t.Helper()
	home := os.Getenv("OBSERVER_LIVE_HOME")
	if home == "" {
		t.Fatal("OBSERVER_LIVE_HOME names the scratch home (a folder with .observer inside)")
	}
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home+"/.cache")
	t.Setenv("XDG_CONFIG_HOME", home+"/.config")
	return home
}

// liveFactsOf is the dashboard's conversion of the seam's facts (boxFactsOf), kept
// here so the live job test judges a plan with the same rules the route does.
func liveFactsOf(root string, f dashapi.BoxFacts) secassess.BoxFacts {
	out := secassess.BoxFacts{
		Connected: f.Connected, Node: f.Node, ProjectOnDisk: root != "",
		Engines:       map[secassess.BoxStep]secassess.BoxEngineFact{},
		Scan:          secassess.BoxProfileFact{Exists: f.Scan.Exists, MemoryMiB: f.Scan.MemoryMiB, Network: f.Scan.Network, Hosts: f.Scan.Hosts, Secrets: f.Scan.Secrets},
		Run:           secassess.BoxProfileFact{Exists: f.Run.Exists, MemoryMiB: f.Run.MemoryMiB, Network: f.Run.Network, Hosts: f.Run.Hosts, Secrets: f.Run.Secrets},
		Fetch:         secassess.BoxProfileFact{Exists: f.Fetch.Exists, MemoryMiB: f.Fetch.MemoryMiB, Network: f.Fetch.Network, Hosts: f.Fetch.Hosts, Secrets: f.Fetch.Secrets},
		SealedOffered: f.SealedOffered, PlanMemoryMiB: f.PlanMemoryMiB, MaxRunMinutes: f.MaxRunMinutes, DailyMinutes: f.DailyMinutes,
		UsedMinutes: f.UsedMinutes, ManifestCount: f.ManifestCount, ManifestBytes: f.ManifestBytes, ManifestExcl: f.ManifestExcluded,
		ManifestRefused: f.ManifestRefused, ScopeKey: f.ScopeKey, RemoteCloneAllowed: f.RemoteCloneAllowed, RepoHostListed: f.RepoHostListed,
		GoModules: f.GoModules,
	}
	for id, e := range f.Engines {
		out.Engines[secassess.BoxStep(id)] = secassess.BoxEngineFact{Available: e.Available, Code: e.Code, Reason: e.Reason}
	}
	out.Review = map[string]secassess.BoxReviewFact{}
	for id, rf := range f.Review {
		out.Review[id] = secassess.BoxReviewFact{
			SecretExists: rf.SecretExists, SecretBound: rf.SecretBound, SecretHosts: rf.SecretHosts, Linked: rf.Profile.Linked,
			Profile: secassess.BoxProfileFact{Exists: rf.Profile.Exists, MemoryMiB: rf.Profile.MemoryMiB, Network: rf.Profile.Network, Hosts: rf.Profile.Hosts, Secrets: rf.Profile.Secrets},
		}
	}
	return out
}

// TestLiveBoxJob runs the job layer over a live node: the plan's rules, the run
// record, StartBox, the two result files, and the restart pass. It is the check a
// person's launch would start, without the dashboard route (which holds a launch an
// agent started until a person confirms it). The phases:
//
//	full     plan, start, wait, read the files (a folder or, with OBSERVER_LIVE_REPO and
//	         OBSERVER_LIVE_COMMIT, a repository at that commit)
//	start    plan and start, then wait to be killed (the interruption)
//	restart  the restart pass over what "start" left, then read what it wrote
//
// OBSERVER_LIVE_HOME is a scratch home with the connection (SANDHOLD_URL,
// SANDHOLD_API_KEY in the environment); OBSERVER_LIVE_ROOT is the project folder (kept between phases).
//
//	OBSERVER_LIVE_HOME=... SANDHOLD_URL=... SANDHOLD_API_KEY=... OBSERVER_LIVE_JOB=1 OBSERVER_LIVE_ROOT=... \
//	  go test ./cmd/observer -run TestLiveBoxJob -v
//
// OBSERVER_LIVE_SUBDIR names a folder inside the project to assess as its own root.
// OBSERVER_LIVE_KEEP_TREE=1 leaves the folder as it is.
func TestLiveBoxJob(t *testing.T) {
	if os.Getenv("OBSERVER_LIVE_JOB") == "" || os.Getenv("SANDHOLD_API_KEY") == "" {
		t.Skip("set OBSERVER_LIVE_JOB=1, SANDHOLD_URL and SANDHOLD_API_KEY (and HOME to a scratch home) to run against a live node")
	}
	phase := os.Getenv("OBSERVER_LIVE_PHASE")
	if phase == "" {
		phase = "full"
	}
	root := os.Getenv("OBSERVER_LIVE_ROOT")
	if root == "" {
		t.Fatal("OBSERVER_LIVE_ROOT names the project folder")
	}
	// OBSERVER_LIVE_KEEP_TREE=1 assesses the folder exactly as it is (a real repository, say); without
	// it a folder with no app.py gets the planted files.
	if _, err := os.Stat(root + "/app.py"); err != nil && os.Getenv("OBSERVER_LIVE_KEEP_TREE") == "" {
		for n, c := range map[string]string{"app.py": string(plantedTree["app.py"]), "README.md": "live job check\n", "test_ok.sh": "#!/bin/sh\necho tests-ran-in-the-box\nexit 0\n"} {
			if err := os.WriteFile(root+"/"+n, []byte(c), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	runID := os.Getenv("OBSERVER_LIVE_RUN")
	if runID == "" {
		runID = fmt.Sprintf("%016x", time.Now().UnixNano())
	}
	home := liveHome(t)
	dbPath := home + "/.observer/observer.db"
	runs := secassesssvc.Shared(secassesssvc.Path(dbPath))
	cfg, err := config.Load(config.LoadOptions{GlobalPath: home + "/.observer/config.toml"})
	if err != nil {
		t.Fatalf("the scratch home's config: %v", err)
	}
	repo, commit := os.Getenv("OBSERVER_LIVE_REPO"), os.Getenv("OBSERVER_LIVE_COMMIT")
	if repo != "" {
		// The settings a person turns on for a repository source (Terminals, Settings).
		cfg.Terminal.Sandbox.AllowRemoteClone = true
		cfg.Terminal.Sandbox.RemoteAllowedHosts = []string{"github.com"}
		if h := os.Getenv("OBSERVER_LIVE_REPO_HOSTS"); h != "" {
			cfg.Terminal.Sandbox.RemoteAllowedHosts = strings.Split(h, ",")
		}
	}
	w := &boxWire{ctx: context.Background(), cfg: cfg, configPath: home + "/.observer/config.toml", cache: map[string]boxFactsEntry{}}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Minute)
	defer cancel()
	deps := secassesssvc.BoxDeps{
		Runs: runs, Runners: secassesssvc.SharedRunners(runs.RecordPath()),
		Execute: func(ctx context.Context, in secassesssvc.BoxExecIn, h secassesssvc.BoxHooks) secassesssvc.BoxExecOut {
			out := w.runBoxAssessment(ctx, dashapi.BoxRunIn{
				RunID: in.RunID, Root: in.ProjectRoot, Subdir: in.Request.Subdir, Steps: stepStrings(in.Steps), Sealed: in.Request.Sealed, TestCommand: in.Request.TestCommand,
				AppStart: in.Request.AppStart, AppPort: in.Request.AppPort, AppPath: in.Request.AppPath, RepoURL: in.Request.RepoURL, Commit: in.Request.Commit,
				ReviewModel: in.Request.ReviewModel, Nonce: in.Nonce, NoExtraHosts: in.Request.NoExtraHosts,
			}, dashapi.BoxRunHooks{
				Start: func(step string) { t.Logf("start %s", step) },
				Done: func(raw dashapi.BoxStepRaw) {
					t.Logf("done %s ran=%v outcome=%q canary=%v findings=%d exit=%d", raw.Step, raw.Ran, raw.EngineOutcome, raw.EngineCanary, len(raw.Findings), raw.Exit)
					if rv := raw.Review; rv != nil {
						// What the box saw and what the call came to: never the key, never a comment's text.
						t.Logf("review: provider=%s host=%s model=%s key_is_placeholder=%v http=%d comments=%d skipped=%d redacted=%d bytes=%d paid=%v free=%v tokens=%d/%d",
							rv.Provider, rv.Host, rv.Model, rv.KeyIsPlaceholder, rv.HTTP, len(rv.Comments), len(rv.Skipped), rv.Redacted, rv.Bytes, rv.Paid, rv.Free, rv.PromptTokens, rv.CompletionTokens)
						// The files the model was shown, in the order they were chosen (paths of a throwaway or public tree only).
						for i, f := range rv.Seen {
							t.Logf("  review file %d: %s (%d lines)", i+1, f.Path, f.Lines)
						}
						t.Logf("  host message: %q", rv.HostMessage)
					}
					if h.Done != nil {
						h.Done(liveRawOf(raw))
					}
				},
				Upload: h.Upload, Boxes: h.Boxes,
			})
			res := secassesssvc.BoxExecOut{StopWhy: out.StopWhy, BoxesGone: out.BoxesGone, RefRoot: out.RefRoot, WitnessJSON: map[string]json.RawMessage{}}
			for _, h := range out.ExtraHosts {
				if e, ok := secassess.BoxExtraHostOf(h); ok {
					res.ExtraHosts = append(res.ExtraHosts, e)
				}
			}
			for _, wt := range out.Witness {
				res.Witness = append(res.Witness, secassess.BoxWitness{Box: wt.Box, Isolation: wt.Isolation, Network: wt.Network, Refused: wt.Refused, Swapped: wt.Swapped, OOM: wt.OOM, Read: wt.Read, Described: wt.Described})
			}
			for k, v := range out.WitnessJSON {
				res.WitnessJSON[k] = json.RawMessage(v)
			}
			return res
		},
		Cleanup: w.cleanup,
		Logf:    func(msg string, kv ...any) { t.Logf("%s %v", msg, kv) },
	}
	if phase == "restart" {
		n := secassesssvc.RestartBox(ctx, deps, func(secassesssvc.Run) string { return root }, time.Now())
		t.Logf("restart pass finished %d run(s)", n)
		if n == 0 {
			t.Fatal("the restart pass found no run to finish")
		}
		liveReadRun(t, runs, root, os.Getenv("OBSERVER_LIVE_RUN"))
		return
	}
	// OBSERVER_LIVE_SUBDIR is a folder inside the project that is the scan root (Q6d).
	subdir := os.Getenv("OBSERVER_LIVE_SUBDIR")
	// OBSERVER_LIVE_NO_EXTRA_HOSTS=1 is this run's choice to leave the extra hosts out (Q2).
	req := secassess.BoxRequest{TestCommand: os.Getenv("OBSERVER_LIVE_TEST_COMMAND"), RepoURL: repo, Commit: commit, Subdir: subdir, NoExtraHosts: os.Getenv("OBSERVER_LIVE_NO_EXTRA_HOSTS") != ""}
	if v := os.Getenv("OBSERVER_LIVE_STEPS"); v != "" {
		req.Steps = strings.Split(v, ",")
	}
	// A model review (W3): the model is "<provider>:<model id>", and the tick that the
	// selected files go to its provider is the person's, given here by naming the model.
	if v := os.Getenv("OBSERVER_LIVE_REVIEW_MODEL"); v != "" {
		req.ReviewModel, req.ReviewConfirm = v, true
	}
	req.RunConfirm = req.TestCommand != ""
	q := dashapi.BoxQuery{Root: root, RepoURL: repo, Subdir: subdir}
	raw := w.facts(ctx, q)
	facts := liveFactsOf(root, raw)
	facts.ExtraHostsOff = !cfg.Security.Assessments.BoxExtraHosts
	req.Confirm = facts.ScopeKey
	gate := secassess.BoxEligible(facts, req, true)
	t.Logf("plan: ok=%v rule=%s code=%s reason=%q run=%v skipped=%+v scan_box=%v run_box=%v", gate.OK, gate.Rule, gate.Code, gate.Reason, gate.Run, gate.Skipped, gate.ScanBox, gate.RunBox)
	t.Logf("plan extra hosts: on=%v go_modules=%v words=%q", gate.Hosts.On, facts.GoModules, gate.Hosts.Words)
	if !gate.OK {
		t.Fatalf("the plan refused the run: %s %s", gate.Code, gate.Reason)
	}
	scanProfile, runProfile, reviewProfile := "", "", ""
	if gate.ScanBox {
		scanProfile = secassess.BoxProfileScan
	}
	if gate.RunBox {
		runProfile = secassess.BoxProfileRun
	}
	if gate.ReviewBox {
		reviewProfile = gate.Review.Profile
	}
	run, err := secassesssvc.StartBox(context.Background(), secassesssvc.BoxLaunch{
		RunID: runID, ProjectRoot: root, ProjectRootHash: "live", ProjectName: "live-check", Request: gate.Request, Steps: gate.Run, Skipped: gate.Skipped,
		ScanProfile: scanProfile, RunProfile: runProfile, ReviewProfile: reviewProfile, Now: time.Now(),
	}, deps)
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	t.Logf("started run %s (%s)", run.ID, run.Box.Phase)
	if phase == "start" {
		// The wrapper kills this process while the boxes are up; the restart phase
		// finishes the run.
		time.Sleep(20 * time.Minute)
		return
	}
	for {
		got, _ := runs.Get(runID)
		if got.Box != nil && !got.Box.Running() {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("the run did not end in time")
		case <-time.After(3 * time.Second):
		}
	}
	liveReadRun(t, runs, root, runID)
}

func stepStrings(steps []secassess.BoxStep) []string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, string(s))
	}
	return out
}

func liveRawOf(r dashapi.BoxStepRaw) secassess.BoxStepRaw {
	out := secassess.BoxStepRaw{
		Step: secassess.BoxStep(r.Step), Ran: r.Ran, NotRunReason: r.NotRunReason, EngineOutcome: r.EngineOutcome, EngineReason: r.EngineReason,
		EngineCanary: r.EngineCanary, Engine: r.Engine, Version: r.Version, Digest: r.Digest, Files: r.Files, Seconds: r.Seconds, Notes: r.Notes,
		Exit: r.Exit, HasExit: r.HasExit, Evidence: r.Evidence,
	}
	for _, f := range r.Findings {
		out.Findings = append(out.Findings, secassess.BoxFinding{Step: secassess.BoxStep(f.Step), Engine: f.Engine, RuleID: f.RuleID, Level: f.Level, Message: f.Message, Path: f.Path, Line: f.Line, EndLine: f.EndLine, CWE: f.CWE})
	}
	if rv := r.Review; rv != nil {
		rr := &secassess.BoxReviewRaw{
			Provider: rv.Provider, Host: rv.Host, Model: rv.Model, Served: rv.Served, Summary: rv.Summary, Unstructured: rv.Unstructured,
			Skipped: rv.Skipped, Bytes: rv.Bytes, Redacted: rv.Redacted, Truncated: rv.Truncated, HTTP: rv.HTTP, KeyIsPlaceholder: rv.KeyIsPlaceholder, HostMessage: rv.HostMessage,
			Cost: secassess.BoxReviewCost{Paid: rv.Paid, Free: rv.Free, PromptTokens: rv.PromptTokens, CompletionTokens: rv.CompletionTokens},
		}
		for _, c := range rv.Comments {
			rr.Comments = append(rr.Comments, secassess.BoxReviewComment{Path: c.Path, Line: c.Line, Severity: c.Severity, Text: c.Text})
		}
		for _, f := range rv.Seen {
			rr.Seen = append(rr.Seen, secassess.BoxReviewSeen{Path: f.Path, Lines: f.Lines})
		}
		out.Review = rr
	}
	return out
}

// liveReadRun prints the ended run's record and the two files it wrote.
func liveReadRun(t *testing.T, runs *secassesssvc.Store, root, runID string) {
	t.Helper()
	got, ok := runs.Get(runID)
	if !ok || got.Box == nil {
		t.Fatalf("run %s is not recorded", runID)
	}
	t.Logf("run %s: phase=%s stop_why=%q boxes_deleted=%v results=%d", runID, got.Box.Phase, got.Box.StopWhy, got.Box.BoxesGone, len(got.Box.Results))
	p := secassess.ResultPaths(runID)
	for _, f := range []string{p.Report, p.SARIF} {
		b, err := os.ReadFile(root + "/" + f)
		switch {
		case err != nil && strings.HasSuffix(f, ".sarif"):
			// There is a SARIF file only when a step kept findings.
			t.Logf("no %s (no step kept a finding)", f)
			continue
		case err != nil:
			t.Errorf("%s: %v", f, err)
			continue
		}
		t.Logf("--- %s (%d bytes)", f, len(b))
		if strings.HasSuffix(f, ".md") {
			t.Logf("\n%s", b)
		}
	}
}
