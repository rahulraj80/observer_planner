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

// security_assess_box_live_test.go holds the two checks that run against a live sandbox
// node. They are skipped unless the environment names one, they never run in CI, and they
// make real boxes (and delete them): run them by hand, on a scratch home, when the box
// assessment's execution path changes. Everything else of the box assessment is covered by
// the tests over the fake node (security_assess_box_e2e_test.go).

// plantedTree is a throwaway project with one finding per kind of weakness the rule pack
// knows.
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

// liveBox creates a box from a profile on the node SANDHOLD_LIVE_URL names, and deletes it
// when the test ends.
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

// TestLiveBoxOpengrep is the execution spike: the Opengrep driver, unchanged, over an
// executor in a real box. Skipped without a node.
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

// TestLiveBoxAssess runs a whole box assessment (the scan box, the upload, the daemon's
// samples, the steps, the node's report and the delete) over a throwaway git repository
// with planted weaknesses, on the row the machine's own settings and credential name.
// Skipped without a node.
//
//	OBSERVER_LIVE_HOME=/tmp/scratch/home SANDHOLD_URL=... SANDHOLD_API_KEY=... OBSERVER_LIVE_ASSESS=1 \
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
	w := newBoxWire(context.Background(), cfg, home+"/.observer/config.toml", nil, hostedBoxRows)
	steps := strings.Split(os.Getenv("OBSERVER_LIVE_STEPS"), ",")
	if os.Getenv("OBSERVER_LIVE_STEPS") == "" {
		steps = []string{"sast", "secrets"}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	f := w.facts(ctx, dashapi.BoxQuery{Root: root})
	t.Logf("facts: rows=%d engines=%+v manifest=%d/%d scope=%q", len(f.Rows), f.Engines, f.ManifestCount, f.ManifestBytes, f.ScopeKey)
	out := w.runBoxAssessment(ctx, dashapi.BoxRunIn{
		RunID: fmt.Sprintf("%016x", time.Now().UnixNano()), ProjectRoot: root, Steps: steps, ScopeKey: f.ScopeKey,
		Nonce: "0123456789abcdef", TestCommand: os.Getenv("OBSERVER_LIVE_TEST_COMMAND"),
	}, dashapi.BoxRunHooks{
		Start: func(s string) { t.Logf("start %s", s) },
		Posture: func(p dashapi.BoxPosture) {
			t.Logf("box %s posture: network=%s isolation=%s accepted=%v", p.Box, p.Network, p.Isolation, p.Accepted)
		},
		Upload: func(n int, b int64, ex int) { t.Logf("upload files=%d bytes=%d excluded=%d", n, b, ex) },
		Done: func(raw dashapi.BoxStepRaw) {
			t.Logf("done %s ran=%v notrun=%q outcome=%q reason=%q canary=%v findings=%d files=%d secs=%d exit=%d/%v engine=%s %s", raw.Step, raw.Ran, raw.NotRunReason, raw.EngineOutcome, raw.EngineReason, raw.EngineCanary, len(raw.Findings), raw.Files, raw.Seconds, raw.Exit, raw.HasExit, raw.Engine, raw.Version)
			for _, f := range raw.Findings {
				t.Logf("  finding %s %s:%d", f.RuleID, f.Path, f.Line)
			}
			for _, n := range raw.Notes {
				t.Logf("  note: %s", n)
			}
		},
	})
	t.Logf("stop=%q boxes_gone=%v witness=%+v", out.StopWhy, out.BoxesGone, out.Witness)
	if !out.BoxesGone {
		t.Fatal("a box was left behind")
	}
}

// liveHome points the process at the scratch home OBSERVER_LIVE_HOME names (this package's
// TestMain pins every home variable to a throwaway folder), and returns it.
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
