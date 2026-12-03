//go:build !sbo_omit_security && !sbo_omit_security_scan_opengrep && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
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
//	HOME=/tmp/w2s/home SANDHOLD_URL=... SANDHOLD_API_KEY=... OBSERVER_LIVE_ASSESS=1 \
//	  go test ./cmd/observer -run TestLiveBoxAssess -v
func TestLiveBoxAssess(t *testing.T) {
	if os.Getenv("OBSERVER_LIVE_ASSESS") == "" || os.Getenv("SANDHOLD_API_KEY") == "" {
		t.Skip("set OBSERVER_LIVE_ASSESS=1, SANDHOLD_URL and SANDHOLD_API_KEY (and HOME to a scratch home) to run against a live node")
	}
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
	cfgPath := os.Getenv("HOME") + "/.observer/config.toml"
	w := &boxWire{ctx: context.Background(), cfg: cfg, configPath: cfgPath, cache: map[string]boxFactsEntry{}}
	steps := strings.Split(os.Getenv("OBSERVER_LIVE_STEPS"), ",")
	if os.Getenv("OBSERVER_LIVE_STEPS") == "" {
		steps = []string{"sast", "secrets"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	f := w.facts(ctx, dashapi.BoxQuery{Root: root})
	t.Logf("facts: connected=%v node=%s scan=%+v run=%+v engines=%+v manifest=%d/%d scope=%q plan_mem=%d used=%d/%d", f.Connected, f.Node, f.Scan, f.Run, f.Engines, f.ManifestCount, f.ManifestBytes, f.ScopeKey, f.PlanMemoryMiB, f.UsedMinutes, f.DailyMinutes)
	out := w.run(ctx, dashapi.BoxRunIn{RunID: fmt.Sprintf("%016x", time.Now().UnixNano()), Root: root, Steps: steps, Nonce: "0123456789abcdef", TestCommand: os.Getenv("OBSERVER_LIVE_TEST_COMMAND")}, dashapi.BoxRunHooks{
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
