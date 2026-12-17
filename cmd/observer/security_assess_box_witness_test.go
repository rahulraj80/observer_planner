//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secassesssvc"
)

// keptWitness reads the sandbox reports a run kept in its side data.
func (e *boxE2E) keptWitness(runID string) map[string]json.RawMessage {
	e.t.Helper()
	return secassesssvc.ReadBoxWitness(secassesssvc.Shared(secassesssvc.Path(filepath.Join(e.home, "observer.db"))).Side(), runID)
}

// runScanBoxAssessment launches the default scan-only plan and waits for the end.
func (e *boxE2E) runScanBoxAssessment() e2ePlan {
	e.t.Helper()
	p := e.plan("")
	if code, raw := e.launch(p, true); code != http.StatusOK {
		e.t.Fatalf("launch = %d %s", code, raw)
	}
	e.waitEnded(p.RunID)
	return p
}

// The daemon reads the sandbox's own report of each box before it deletes the box, keeps
// the closed facts in the report ("Where it ran") and the report itself in the run's side
// data. The facts are the provider's word from outside the box, set beside the daemon's own
// read-back; they never read as a clearance.
func TestBoxAssessmentE2EKeepsTheSandboxsOwnReportOfTheBox(t *testing.T) {
	e := newBoxE2E(t, "box_enabled = true\n", nil)
	e.node.witness = sandboxremote.Witness{Isolation: "shielded", Network: "none", Refused: 3, OOM: true}
	p := e.runScanBoxAssessment()

	calls := e.node.callList()
	witness, del := firstCall(calls, "witness"), firstCall(calls, "delete")
	if witness < 0 || del < 0 || witness > del {
		t.Fatalf("the report was not read before the box was deleted: %v", calls)
	}
	if got := len(e.node.witnessCalls); got != 1 {
		t.Errorf("the report was read %d times for one box", got)
	}
	if !e.node.onlyBox(t).deleted {
		t.Error("the box was not deleted")
	}
	report := string(e.runFolderFile(p.RunID, "report"))
	for _, want := range []string{
		"## Where it ran",
		"The sandbox's own report of the scan box says isolation shielded, network none, 3 refused connections, and a process in it was stopped for memory.",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("the report lacks %q:\n%s", want, report)
		}
	}
	kept := e.keptWitness(p.RunID)
	var back struct {
		ID      string `json:"id"`
		Network string `json:"network"`
	}
	if len(kept) != 1 || json.Unmarshal(kept["scan"], &back) != nil || back.Network != "none" || back.ID == "" {
		t.Errorf("kept reports = %v", kept)
	}
}

// A report that cannot be read is said so, never kept as a clean one; the box is deleted
// all the same and the run ends as it would have.
func TestBoxAssessmentE2EAReportThatCannotBeReadIsSaidSo(t *testing.T) {
	e := newBoxE2E(t, "box_enabled = true\n", nil)
	e.node.witnessErr = context.DeadlineExceeded
	p := e.plan("")
	if code, raw := e.launch(p, true); code != http.StatusOK {
		t.Fatalf("launch = %d %s", code, raw)
	}
	run := e.waitEnded(p.RunID)
	if run.Box.Phase != "ended" || run.Box.StopWhy != "" || !run.Box.BoxesGone || run.Box.BoxLeftover || !e.node.onlyBox(t).deleted {
		t.Fatalf("box view = %+v", run.Box)
	}
	report := string(e.runFolderFile(p.RunID, "report"))
	if !strings.Contains(report, "The sandbox's own report of the scan box could not be read.") || strings.Contains(report, "refused connection") {
		t.Errorf("the report:\n%s", report)
	}
	if kept := e.keptWitness(p.RunID); len(kept) != 0 {
		t.Errorf("a report that was not read was kept: %v", kept)
	}
}

// A row whose client gives no report of a box (it can read a posture back, which is all
// the box assessment requires) makes a run that says nothing of a report, keeps no side
// file and is otherwise the same.
func TestBoxAssessmentE2EAClientWithNoReportRecordsNone(t *testing.T) {
	e := newBoxE2E(t, "box_enabled = true\n", func(node *boxNode) []boxRowDef {
		r := e2eRow(node, e2eFullDuties, 200)
		r.Open = func(context.Context) (boxConn, error) {
			return boxConn{Client: noWitnessClient{Client: node, node: node}, Provider: sandboxremote.VendorE2B, Endpoint: "https://api.e2b.app", Region: "us-west-1"}, nil
		}
		return []boxRowDef{r}
	})
	p := e.runScanBoxAssessment()
	if len(e.node.witnessCalls) != 0 {
		t.Errorf("a report was asked of a client that gives none: %v", e.node.witnessCalls)
	}
	report := string(e.runFolderFile(p.RunID, "report"))
	if strings.Contains(report, "own report") || !strings.Contains(report, "Every box this run made was deleted when it ended.") {
		t.Errorf("the report:\n%s", report)
	}
	if kept := e.keptWitness(p.RunID); len(kept) != 0 {
		t.Errorf("kept reports = %v", kept)
	}
	if !e.node.onlyBox(t).deleted {
		t.Error("the box was not deleted")
	}
}

// A box that got more than asked is deleted before any file goes in; the sandbox's report of
// it is still read first (it is the provider's own account of the box that was refused).
func TestBoxAssessmentE2EAReportIsReadOfARefusedBoxToo(t *testing.T) {
	e := newBoxE2E(t, "box_enabled = true\n", nil)
	e.node.posture = sandboxremote.Posture{Network: "open", Isolation: e.node.posture.Isolation}
	e.node.witness = sandboxremote.Witness{Isolation: "shielded", Network: "open"}
	p := e.plan("")
	if code, raw := e.launch(p, true); code != http.StatusOK {
		t.Fatalf("launch = %d %s", code, raw)
	}
	run := e.waitEnded(p.RunID)
	if run.Box.StopWhy != secassess.BoxStopPostureRefused || !run.Box.BoxesGone {
		t.Fatalf("box view = %+v", run.Box)
	}
	calls := e.node.callList()
	if witness, del := firstCall(calls, "witness"), firstCall(calls, "delete"); witness < 0 || witness > del || firstCall(calls, "write") != -1 {
		t.Errorf("call order = %v", calls)
	}
	if report := string(e.runFolderFile(p.RunID, "report")); !strings.Contains(report, "says isolation shielded, network open, 0 refused connections.") {
		t.Errorf("the report:\n%s", report)
	}
}

// Every box of a run is read once, by its own name: the model review's box is the one the
// sandbox's gateway swapped the key's placeholder in for, and the report says so and that
// the box never held the key.
func TestBoxAssessmentE2EEachBoxIsReadAndTheReviewKeySwapIsCounted(t *testing.T) {
	setup := &e2eSetup{facts: e2eProfileFacts()}
	e := newBoxE2E(t, "box_enabled = true\nbox_steps = [\"secrets\"]\n", e2eSetupRows(setup))
	reply := `{"summary":"One risky call.","comments":[{"path":"app.py","line":2,"severity":"high","comment":"eval of request data."}]}`
	e.node.script = func(b *fakeBox, argv []string) (string, int, bool) {
		if len(argv) >= 5 && argv[0] == "/bin/sh" && strings.Contains(argv[2], "observer-review") {
			body, _ := json.Marshal(map[string]any{
				"id": "r1", "model": "gpt-5-mini",
				"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": reply}}},
				"usage":   map[string]any{"prompt_tokens": 1200, "completion_tokens": 80, "total_tokens": 1280},
			})
			e.node.mu.Lock()
			b.files[path.Join(argv[4], "response.json")] = body
			e.node.mu.Unlock()
			return "observer-review http=200 curl=0\n", 0, true
		}
		return "", 0, false
	}
	e.node.witnessFor = func(b *fakeBox) sandboxremote.Witness {
		w := sandboxremote.Witness{Isolation: "shielded", Network: "limited"}
		if b.spec.Template == secassess.BoxReviewProfileName("openai") {
			w.Swapped = 1
		}
		return w
	}
	q := "&steps=secrets,review&review_model=" + url.QueryEscape("openai:gpt-5-mini") + "&review_confirm=1"
	p := e.stepPlan(q)
	req := secassess.BoxRequest{Steps: []string{"secrets", "review"}, ReviewModel: "openai:gpt-5-mini", ReviewConfirm: true, Consent: true}
	if code, raw := e.launchWith(p.RunID, p.Box.Scope, req); code != http.StatusOK {
		t.Fatalf("launch = %d %s", code, raw)
	}
	run := e.waitEnded(p.RunID)
	if run.Box.StopWhy != "" || !run.Box.BoxesGone {
		t.Fatalf("box view = %+v", run.Box)
	}
	report := string(e.runFolderFile(p.RunID, "report"))
	if !strings.Contains(report, "The sandbox's own report of the review box says isolation shielded, network limited, 0 refused connections, and the sandbox's gateway put the real model key in for its placeholder on 1 request (the box never held it).") {
		t.Errorf("the report lacks the review box's swap:\n%s", report)
	}
	if kept := e.keptWitness(p.RunID); len(kept) != 1 || kept["review"] == nil {
		t.Errorf("kept reports = %v", kept)
	}
	// The key swap is the secret doing what it is bound to do: it is never worded as a refusal.
	if strings.Contains(report, "1 refused connection") {
		t.Errorf("a swap was worded as a refusal:\n%s", report)
	}
}

// The witness the seam hands up carries the closed facts of each box by name, and the raw
// reports by name.
func TestBoxRunOutCarriesTheWitnessOfEveryBox(t *testing.T) {
	e := newBoxE2E(t, "box_enabled = true\n", nil)
	node := e.node
	r := &assessBoxRun{witnesser: node, witnessJSON: map[string][]byte{}}
	node.witness = sandboxremote.Witness{Isolation: "shielded", Network: "none", Refused: 2}
	info, err := node.Create(context.Background(), sandboxremote.BoxSpec{RunID: "x", Labels: map[string]string{sandboxremote.LabelKey: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	l := &boxLeg{kind: boxKindFetch, box: &madeBox{id: info.ID, kind: boxKindFetch}}
	r.readWitness(context.Background(), l)
	r.readWitness(context.Background(), l) // asked once per box
	want := dashapi.BoxWitness{Box: "fetch", Isolation: "shielded", Network: "none", Refused: 2, Read: true}
	if len(r.witness) != 1 || r.witness[0] != want || len(r.witnessJSON["fetch"]) == 0 {
		t.Errorf("witness = %+v json = %v", r.witness, r.witnessJSON)
	}
	// A leg with no box (a create that never happened) is not asked about.
	r.readWitness(context.Background(), &boxLeg{kind: boxKindRun})
	if len(r.witness) != 1 {
		t.Errorf("a leg with no box was read: %+v", r.witness)
	}
}
