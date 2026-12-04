//go:build !sbo_omit_security

package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/componentstate"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secassesssvc"
	"github.com/marmutapp/superbased-observer/internal/store"
)

// fakeBox is the seam of the box assessment: it answers the facts and runs a
// script in place of boxes, and can hold the run until released.
type fakeBox struct {
	mu    sync.Mutex
	facts dashapi.BoxFacts
	runs  []dashapi.BoxRunIn
	// script answers one run; the default reports a SAST step with the planted
	// finding and both canaries.
	script func(ctx context.Context, in dashapi.BoxRunIn, h dashapi.BoxRunHooks) dashapi.BoxRunOut
	hold   chan struct{}
	seen   chan struct{}
	once   sync.Once
	// cleaned records the runs Cleanup was asked about; offered counts the offers;
	// reviewOffers are the providers a review profile was asked for.
	cleaned      []string
	offered      int
	reviewOffers []string
}

func newFakeBox() *fakeBox {
	f := &fakeBox{seen: make(chan struct{}), facts: dashapi.BoxFacts{
		Connected: true, Node: "https://node.example", Scan: dashapi.BoxProfile{Exists: true, MemoryMiB: 2048, Network: "none"},
		Run:   dashapi.BoxProfile{Exists: true, MemoryMiB: 2048, Network: "limited"},
		Fetch: dashapi.BoxProfile{Exists: true, MemoryMiB: 1024, Network: "limited", Hosts: []string{"github.com", "gitlab.com"}}, SealedOffered: true, PlanMemoryMiB: 2048,
		DailyMinutes: 240, UsedMinutes: 0, ManifestCount: 3, ManifestBytes: 900, ScopeKey: "scope-aaaa",
		Engines: map[string]dashapi.BoxEngine{"sast": {Available: true}, "sca": {Available: false, Code: "database_missing", Reason: "The vulnerability data for PyPI is not installed on this machine (observer security scan db refresh)."}, "iac": {Available: true}, "dast": {Available: true}},
	}}
	f.script = func(ctx context.Context, in dashapi.BoxRunIn, h dashapi.BoxRunHooks) dashapi.BoxRunOut {
		spec, _ := secassess.BoxCanaryFor(secassess.BoxSAST, in.Nonce)
		h.Upload(3, 900, 0)
		h.Boxes("hw_vm")
		for _, st := range in.Steps {
			h.Start(st)
			if st == "sast" {
				h.Done(dashapi.BoxStepRaw{Step: "sast", Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Version: "1.30.1", Findings: []dashapi.BoxFinding{
					{Step: "sast", Engine: "opengrep", RuleID: "python.eval-request-input", Level: "error", Message: "eval of request input", Path: "app.py", Line: 2},
					{Step: "sast", Engine: "opengrep", RuleID: spec.RuleIDs[0], Level: "error", Path: spec.File, Line: 5},
				}})
				continue
			}
			h.Done(dashapi.BoxStepRaw{Step: st, Ran: true, EngineOutcome: "clean", EngineCanary: true})
		}
		return dashapi.BoxRunOut{BoxesGone: true, Witness: []dashapi.BoxWitness{{Box: "scan", Isolation: "hw_vm", Network: "none", Read: true}}, WitnessJSON: map[string][]byte{"scan": []byte(`{"ok":true}`)}}
	}
	return f
}

func (f *fakeBox) seam(ctx context.Context) *dashapi.Box {
	return &dashapi.Box{
		Ctx:   ctx,
		Facts: func(context.Context, dashapi.BoxQuery) dashapi.BoxFacts { return f.facts },
		Run: func(c context.Context, in dashapi.BoxRunIn, h dashapi.BoxRunHooks) dashapi.BoxRunOut {
			f.mu.Lock()
			f.runs = append(f.runs, in)
			f.mu.Unlock()
			f.once.Do(func() { close(f.seen) })
			if f.hold != nil {
				select {
				case <-f.hold:
				case <-c.Done():
					return dashapi.BoxRunOut{StopWhy: secassess.StopCancelled, BoxesGone: true}
				}
			}
			return f.script(c, in, h)
		},
		Cleanup: func(_ context.Context, id string) error {
			f.mu.Lock()
			f.cleaned = append(f.cleaned, id)
			f.mu.Unlock()
			return nil
		},
		OfferReviewProfile: func(_ context.Context, provider string) (dashapi.BoxProfileResult, error) {
			f.mu.Lock()
			f.reviewOffers = append(f.reviewOffers, provider)
			f.mu.Unlock()
			return dashapi.BoxProfileResult{Name: "assess-review-" + provider, Created: true}, nil
		},
		OfferProfiles: func(context.Context) ([]dashapi.BoxProfileResult, error) {
			f.mu.Lock()
			f.offered++
			f.mu.Unlock()
			return []dashapi.BoxProfileResult{{Name: "assess-scan", Existed: true}, {Name: "assess-run", Created: true}}, nil
		},
	}
}

func boxHarness(t *testing.T, cfg string) (*relaxHarness, *fakeBox) {
	t.Helper()
	h := newRelaxHarness(t, cfg)
	f := newFakeBox()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(func() {
		cancel()
		h.s.llmrtRunners().Wait(10 * time.Second)
	})
	h.s.opts.Box = f.seam(ctx)
	// The project folder holds the files the planted findings cite.
	if err := os.WriteFile(h.root+"/app.py", []byte("import flask\neval(request.args['x'])\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return h, f
}

const boxRun = "0123456789abcdef"

func (h *relaxHarness) boxLaunch(id string, box map[string]any) (int, map[string]any) {
	h.t.Helper()
	w := postAssess(h.t, h.s.handleSecurityAssessLaunch, "/api/security/assessments/launch", map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": id, "box": box}, true)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (h *relaxHarness) boxWait() {
	h.t.Helper()
	if !h.s.llmrtRunners().Wait(30 * time.Second) {
		h.t.Fatal("the job did not finish")
	}
}

func TestSecurityAssessBoxPlan(t *testing.T) {
	h, f := boxHarness(t, "")
	p := h.planFor("box_assessment", "&steps=sast,sca,iac,secrets")
	b := p.Box
	if b == nil || !b.Available || !b.Connected || !p.OK || b.ScopeKey != "scope-aaaa" || !b.ScanBox || b.RunBox || b.Tier != "Vault" || b.Minutes != secassess.BoxScanMinutes {
		t.Fatalf("plan: ok=%v %+v", p.OK, b)
	}
	byID := map[string]securityAssessBoxStepJS{}
	for _, s := range b.Steps {
		byID[s.ID] = s
	}
	if !byID["sast"].Runs || byID["sca"].Runs || byID["sca"].Skip != "database_missing" || byID["sca"].SkipWhy == "" || byID["sca"].Available || !byID["iac"].Runs || !byID["secrets"].Runs || byID["tests"].Selected {
		t.Fatalf("steps: %+v", byID)
	}
	if len(b.Measures) == 0 || b.Upload.Files != 3 {
		t.Fatalf("measures %v upload %+v", b.Measures, b.Upload)
	}
	// A missing profile is a refusal with the offer.
	f.facts.Scan.Exists = false
	p = h.planFor("box_assessment", "")
	if p.OK || p.Code != secassess.BoxRefusalProfileMissing || !p.Box.CanOfferProfiles || p.Box.Scan.Exists {
		t.Fatalf("missing profile: ok=%v code=%s %+v", p.OK, p.Code, p.Box)
	}
	// Not connected.
	f.facts.Scan.Exists, f.facts.Connected = true, false
	if p = h.planFor("box_assessment", ""); p.OK || p.Code != secassess.BoxRefusalNotConnected {
		t.Fatalf("not connected: %v %s", p.OK, p.Code)
	}
	// No seam at all: the plan says so and the kind is disabled on the list.
	h.s.opts.Box = nil
	if p = h.planFor("box_assessment", ""); p.OK || p.Code != codeBoxUnavailable {
		t.Fatalf("no seam: %v %s", p.OK, p.Code)
	}
}

func TestSecurityAssessBoxLaunchRunsAndWritesTheFiles(t *testing.T) {
	h, f := boxHarness(t, "report_to_org = true\n")
	h.managed(true)
	code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast", "secrets"}, "confirm": "scope-aaaa"})
	if code != http.StatusOK || body["run_id"] != boxRun {
		t.Fatalf("launch: %d %v", code, body)
	}
	if h.lm.lastFreshSpec.Tool != "" || h.approvals() != 0 {
		t.Errorf("a terminal was opened or an approval created: %+v", h.lm.lastFreshSpec)
	}
	h.boxWait()
	row := h.runRow(boxRun)
	if row.Kind != "box_assessment" || row.Tool != "" || row.Handle != "" || row.Box == nil || row.State != "findings_ready" {
		t.Fatalf("row: %+v %+v", row, row.Box)
	}
	bx := row.Box
	if bx.Phase != "ended" || bx.Live || bx.Tier != "Vault" || bx.Isolation != "hw_vm" || !bx.BoxesGone || len(bx.Results) != 2 || bx.Files != 3 {
		t.Fatalf("box part: %+v", bx)
	}
	if bx.Results[0].Step != "sast" || bx.Results[0].Status != "found" || bx.Results[0].Findings != 1 {
		t.Errorf("sast row: %+v", bx.Results[0])
	}
	// The row's words carry the count the record keeps (a found step read "0 reported" once).
	if bx.Results[0].Words != "1 reported" {
		t.Errorf("sast words: %q", bx.Results[0].Words)
	}
	// The secrets step has no daemon engine in this fake: planned, reported as not run.
	if len(f.runs) != 1 || f.runs[0].Nonce == "" || strings.Join(f.runs[0].Steps, ",") != "sast,secrets" {
		t.Fatalf("seam runs: %+v", f.runs)
	}
	if !row.Files.Report {
		t.Errorf("files: %+v", row.Files)
	}
	// The audit rows are content free, and the private build adds the tier and profiles.
	if rows := h.auditRows(); rows["launch"] != 1 || rows["end"] != 1 {
		t.Errorf("audit rows %v", rows)
	}
	// Only the private build has the tail (boxAuditTail is set by a file the shared build lacks).
	privateTail := boxAuditTail(secassesssvc.Run{Box: &secassesssvc.BoxRecord{ScanProfile: "assess-scan"}}) != ""
	for _, phase := range []string{"launch", "end"} {
		d := h.auditDetail(phase)
		for _, banned := range []string{h.root, "app.py", "eval", "node.example", "scope-aaaa", "python."} {
			if strings.Contains(d, banned) {
				t.Errorf("the %s row carries %q: %s", phase, banned, d)
			}
		}
		if !strings.Contains(d, boxRun) || !strings.Contains(d, "box_assessment") {
			t.Errorf("the %s row: %s", phase, d)
		}
		if privateTail && (!strings.Contains(d, "tier=vault") || !strings.Contains(d, "profiles=assess-scan")) {
			t.Errorf("the %s row lacks the private tail: %s", phase, d)
		}
		if !privateTail && (strings.Contains(d, "tier=") || strings.Contains(d, "profiles=")) {
			t.Errorf("the %s row has a tail the shared build does not write: %s", phase, d)
		}
	}
	// The report reads through the existing route, and the findings import through the existing seam.
	rw := httptest.NewRecorder()
	h.s.handleSecurityAssessReport(rw, httptest.NewRequest(http.MethodGet, "/api/security/assessments/report?run="+boxRun, nil))
	if rw.Code != http.StatusOK {
		t.Fatalf("report: %d", rw.Code)
	}
	rep := struct{ Text string }{Text: rw.Body.String()}
	if !strings.Contains(rep.Text, "3 files") || !strings.Contains(rep.Text, "python.eval-request-input") || strings.Contains(rep.Text, "observer-canary") {
		t.Errorf("report text:\n%s", rep.Text)
	}
	// The same run id cannot start twice.
	if code, _ := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast"}, "confirm": "scope-aaaa"}); code != http.StatusConflict {
		t.Errorf("a repeated run id: %d", code)
	}
}

func TestSecurityAssessBoxImportsThroughTheSARIFSeam(t *testing.T) {
	h, _ := boxHarness(t, "")
	var got []byte
	h.s.opts.SARIFImport = &dashapi.SARIFImport{
		Tools: []dashapi.SARIFImportTool{{ID: "other", Label: "Another tool"}}, MaxBytes: 1 << 20,
		Import: func(_ context.Context, _, _ string, data []byte) (any, error) {
			got = data
			return map[string]any{"findings": 1, "new": 1, "with_lineage": 0}, nil
		},
	}
	h.s.opts.SecuritySelected = sarifRule("security.code", "security.scan.sarif-import")
	h.s.comps.svc = sarifSnapSvc{snap: componentstate.Snapshot{Configured: true}}
	if code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast"}, "confirm": "scope-aaaa"}); code != http.StatusOK {
		t.Fatalf("launch: %d %v", code, body)
	}
	h.boxWait()
	w, run := h.importRun(boxRun)
	if w.Code != http.StatusOK || run.Import == nil {
		t.Fatalf("import: %d %s", w.Code, w.Body)
	}
	if !strings.Contains(string(got), "python.eval-request-input") || strings.Contains(string(got), "observer-canary") {
		t.Errorf("sarif handed to the seam:\n%s", got)
	}
}

func TestSecurityAssessBoxLaunchRefusals(t *testing.T) {
	h, f := boxHarness(t, "")
	cases := []struct {
		name string
		box  map[string]any
		code int
		why  string
	}{
		{"stale scope key", map[string]any{"steps": []string{"sast"}, "confirm": "old"}, http.StatusConflict, secassess.BoxRefusalStaleScope},
		{"tests need the tick", map[string]any{"steps": []string{"tests"}, "test_command": "make test", "confirm": "scope-aaaa"}, http.StatusConflict, secassess.BoxRefusalNeedsConfirm},
		{"tests need a command", map[string]any{"steps": []string{"tests"}, "run_confirm": true, "confirm": "scope-aaaa"}, http.StatusConflict, secassess.BoxRefusalNeedsInput},
		{"app scan needs its own tick", map[string]any{"steps": []string{"dast"}, "app_start": "python3 app.py", "app_port": 5000, "run_confirm": true, "confirm": "scope-aaaa"}, http.StatusConflict, secassess.BoxRefusalNeedsConfirm},
		{"a step that is not one", map[string]any{"steps": []string{"x"}, "confirm": "scope-aaaa"}, http.StatusConflict, secassess.BoxRefusalBadStep},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, body := h.boxLaunch(boxRun, c.box)
			if code != c.code || body["code"] != c.why {
				t.Fatalf("%d %v", code, body)
			}
		})
	}
	if len(f.runs) != 0 {
		t.Fatalf("a refused launch started a run: %+v", f.runs)
	}
	if _, ok := h.runs.Get(boxRun); ok {
		t.Fatal("a refused launch left a record")
	}
	// No box member at all.
	w := postAssess(t, h.s.handleSecurityAssessLaunch, "/api/security/assessments/launch", map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": boxRun}, true)
	if w.Code != http.StatusBadRequest {
		t.Errorf("no member: %d", w.Code)
	}
	// Without the seam: unavailable.
	h.s.opts.Box = nil
	if code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast"}}); code != http.StatusServiceUnavailable || body["code"] != codeBoxUnavailable {
		t.Errorf("no seam: %d %v", code, body)
	}
}

func TestSecurityAssessBoxStopAndDeleteData(t *testing.T) {
	h, f := boxHarness(t, "")
	f.hold = make(chan struct{})
	if code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast"}, "confirm": "scope-aaaa"}); code != http.StatusOK {
		t.Fatalf("launch: %d %v", code, body)
	}
	<-f.seen
	if row := h.runRow(boxRun); row.State != "running" || row.Box == nil || !row.Box.Live || !row.CanStop {
		t.Fatalf("running row: %+v %+v", row, row.Box)
	}
	// A second launch while one is going is busy.
	if code, body := h.boxLaunch("aaaaaaaaaaaaaaaa", map[string]any{"steps": []string{"sast"}, "confirm": "scope-aaaa"}); code != http.StatusConflict {
		t.Fatalf("a second launch: %d %v", code, body)
	}
	// delete-data while going is refused.
	if w := postAssess(t, h.s.handleSecurityAssessDeleteData, "/api/security/assessments/delete-data", map[string]any{"run": boxRun}, true); w.Code != http.StatusConflict {
		t.Errorf("delete while going: %d", w.Code)
	}
	if w := postAssess(t, h.s.handleSecurityAssessStop, "/api/security/assessments/stop", map[string]any{"run": boxRun}, true); w.Code != http.StatusOK {
		t.Fatalf("stop: %d %s", w.Code, w.Body)
	}
	h.boxWait()
	row := h.runRow(boxRun)
	if row.Box == nil || row.Box.StopWhy != "cancelled" || row.Box.Phase != "ended" || row.Box.Live || row.EndedAt == nil || !row.Box.BoxesGone {
		t.Fatalf("after stop: %+v", row.Box)
	}
	if len(row.Box.Results) != 1 || row.Box.Results[0].Status != "not_run" {
		t.Errorf("a stopped step reads as not run, never as nothing found: %+v", row.Box.Results)
	}
	if w := postAssess(t, h.s.handleSecurityAssessStop, "/api/security/assessments/stop", map[string]any{"run": boxRun}, true); w.Code != http.StatusConflict {
		t.Errorf("a second stop: %d", w.Code)
	}
	if h.lm.lastFreshSpec.Tool != "" {
		t.Error("Stop touched the terminal launcher")
	}
	if w := postAssess(t, h.s.handleSecurityAssessDeleteData, "/api/security/assessments/delete-data", map[string]any{"run": boxRun}, true); w.Code != http.StatusOK {
		t.Fatalf("delete-data: %d %s", w.Code, w.Body)
	}
	if row := h.runRow(boxRun); row.Files.Report {
		t.Errorf("the report survived delete-data: %+v", row.Files)
	}
}

func TestSecurityAssessBoxProfilesRoute(t *testing.T) {
	h, f := boxHarness(t, "")
	w := postAssess(t, h.s.handleSecurityAssessBoxProfiles, "/api/security/assessments/box-profiles", map[string]any{}, false)
	if w.Code != http.StatusForbidden || f.offered != 0 {
		t.Fatalf("without the confirm token: %d, offers %d", w.Code, f.offered)
	}
	w = postAssess(t, h.s.handleSecurityAssessBoxProfiles, "/api/security/assessments/box-profiles", map[string]any{}, true)
	var out securityAssessBoxProfilesJS
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	if w.Code != http.StatusOK || len(out.Results) != 2 || !out.Results[1].Created || f.offered != 1 {
		t.Fatalf("%d %s offers %d", w.Code, w.Body, f.offered)
	}
	// The page reads lowercase members under "profiles" (the web model's type).
	var raw map[string][]map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || len(raw["profiles"]) != 2 || raw["profiles"][1]["name"] != "assess-run" || raw["profiles"][1]["created"] != true || raw["profiles"][0]["existed"] != true {
		t.Errorf("the answer's shape: %s", w.Body)
	}
	h.s.opts.Box = nil
	if w = postAssess(t, h.s.handleSecurityAssessBoxProfiles, "/api/security/assessments/box-profiles", map[string]any{}, true); w.Code != http.StatusServiceUnavailable {
		t.Errorf("no seam: %d", w.Code)
	}
}

// TestSecurityAssessBoxHeldLaunch: an agent's launch is held for a person, with a
// card in plain words; nothing starts, and a launch the rules would refuse is
// refused at the hold.
func TestSecurityAssessBoxHeldLaunch(t *testing.T) {
	h, f := boxHarness(t, "")
	body := map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": boxRun, "box": map[string]any{"steps": []string{"sast"}, "confirm": "scope-aaaa"}}
	rec, p := newLLMRTHold(t, h).post(body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	labels := map[string]string{}
	for _, d := range p.Details {
		labels[d.Label] = d.Value
	}
	if labels["Isolation"] != "Vault" || !strings.Contains(labels["Steps"], "Code rules") || labels["Runs the project's code"] != "no" {
		t.Errorf("card rows: %v", labels)
	}
	if strings.Contains(p.What, "an agent assesses") || p.Sandbox != "" {
		t.Errorf("the card reads as an agent launch: %q %q", p.What, p.Sandbox)
	}
	if len(f.runs) != 0 || h.approvals() != 0 {
		t.Errorf("the held launch started something: runs %d", len(f.runs))
	}
	if _, ok := h.runs.Get(boxRun); ok {
		t.Error("a held launch left a record")
	}
	// The rules apply at the hold too.
	body["box"] = map[string]any{"steps": []string{"sast"}, "confirm": "stale"}
	if rec, _ = newLLMRTHold(t, h).post(body); rec.Code != http.StatusConflict {
		t.Errorf("a stale launch at the hold: %d %s", rec.Code, rec.Body)
	}
}

func TestSecurityAssessBodyRunnerNamesTheBoxKind(t *testing.T) {
	if !securityAssessBodyRunner([]byte(`{"assessment":"box_assessment","box":{}}`)) {
		t.Error("a box body is an Observer-run kind")
	}
}

// TestSecAssessBoxRestartFinishesAnOrphanedRun: a record that says running whose
// owner is gone gets its boxes deleted and its result written, and never reads
// running again.
func TestSecAssessBoxRestartFinishesAnOrphanedRun(t *testing.T) {
	h, f := boxHarness(t, "")
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if _, err := secassesssvc.PrepareRunDir(h.root, boxRun); err != nil {
		t.Fatal(err)
	}
	if _, err := h.runs.Record(secassesssvc.Run{ID: boxRun, Kind: "box_assessment", ProjectRootHash: h.hash, ProjectName: "p", ConfirmedAt: now, Box: &secassesssvc.BoxRecord{
		Phase: "running", Planned: []string{"sast"}, Source: "folder", Nonce: "0123456789abcdef", StartedAt: now, Owner: &secassesssvc.RunnerOwner{PID: 999999, Start: "gone"},
	}}, now); err != nil {
		t.Fatal(err)
	}
	st := store.New(h.s.db())
	n := SecAssessBoxRestart(context.Background(), st, h.runs, h.s.securityAssessConfig(), now, func(int) (string, bool) { return "", false }, f.seam(context.Background()).Cleanup)
	if n != 1 || len(f.cleaned) != 1 {
		t.Fatalf("finished %d, cleaned %v", n, f.cleaned)
	}
	row := h.runRow(boxRun)
	if row.Box == nil || row.Box.Phase != "interrupted" || row.State != "interrupted" || !row.Box.BoxesGone {
		t.Fatalf("%+v", row.Box)
	}
}

// Dependencies and Infrastructure code run in the scan box when their program is
// there; without it the plan says why, in the program's own closed reason.
func TestSecurityAssessBoxPlanRunsScaAndIacWhenTheirProgramIsThere(t *testing.T) {
	h, f := boxHarness(t, "")
	f.facts.Engines["sca"] = dashapi.BoxEngine{Available: true}
	p := h.planFor("box_assessment", "&steps=sast,sca,iac")
	byID := map[string]securityAssessBoxStepJS{}
	for _, s := range p.Box.Steps {
		byID[s.ID] = s
	}
	for _, id := range []string{"sast", "sca", "iac"} {
		if !byID[id].Runs || !byID[id].Available || byID[id].Skip != "" || byID[id].SkipWhy != "" {
			t.Errorf("%s: %+v", id, byID[id])
		}
		if byID[id].Phase == 5 {
			t.Errorf("%s still carries the phase that meant it does not run in a box", id)
		}
	}
	if !p.OK || !p.Box.ScanBox || p.Box.RunBox || p.Box.Minutes != secassess.BoxScanMinutes {
		t.Errorf("one scan box serves the three steps: %+v", p.Box)
	}
	// With Trivy missing, only that step is skipped, with its reason.
	f.facts.Engines["iac"] = dashapi.BoxEngine{Code: "not_installed", Reason: "Trivy is not installed on this machine (observer security iac install --engine trivy)."}
	p = h.planFor("box_assessment", "&steps=sast,sca,iac")
	byID = map[string]securityAssessBoxStepJS{}
	for _, s := range p.Box.Steps {
		byID[s.ID] = s
	}
	if byID["iac"].Runs || byID["iac"].Skip != "not_installed" || !strings.Contains(byID["iac"].SkipWhy, "Trivy is not installed") || !byID["sca"].Runs {
		t.Errorf("iac %+v sca %+v", byID["iac"], byID["sca"])
	}
}

func TestSecurityAssessBoxPlanOfARepository(t *testing.T) {
	h, f := boxHarness(t, "")
	f.facts.RemoteCloneAllowed, f.facts.RepoHostListed = true, true
	q := "&repo_url=https://github.com/acme/app&commit=" + strings.Repeat("a", 40)
	p := h.planFor("box_assessment", q)
	if !p.OK || p.Box == nil || !p.Box.FetchBox || !p.Box.ScanBox || p.Box.Fetch.Exists != true || len(p.Box.Fetch.Hosts) != 2 {
		t.Fatalf("plan: ok=%v code=%s %+v", p.OK, p.Code, p.Box)
	}
	// Minutes count the fetch box too.
	if p.Box.Minutes != secassess.BoxScanMinutes+secassess.BoxFetchMinutes {
		t.Errorf("minutes %d", p.Box.Minutes)
	}
	// Each rule of phase 4 refuses with its own code.
	for name, c := range map[string]struct {
		set  func()
		code string
	}{
		"clone off":        {func() { f.facts.RemoteCloneAllowed = false }, secassess.BoxRefusalRepoNotAllowed},
		"host not listed":  {func() { f.facts.RemoteCloneAllowed, f.facts.RepoHostListed = true, false }, secassess.BoxRefusalRepoHost},
		"no fetch profile": {func() { f.facts.RepoHostListed, f.facts.Fetch = true, dashapi.BoxProfile{} }, secassess.BoxRefusalProfileMissing},
		"profile lacks host": {func() {
			f.facts.Fetch = dashapi.BoxProfile{Exists: true, MemoryMiB: 1024, Network: "limited", Hosts: []string{"gitlab.com"}}
		}, secassess.BoxRefusalRepoHost},
		"profile with secret": {func() {
			f.facts.Fetch = dashapi.BoxProfile{Exists: true, MemoryMiB: 1024, Network: "limited", Hosts: []string{"github.com"}, Secrets: 1}
		}, secassess.BoxRefusalProfileSecrets},
	} {
		c.set()
		if p := h.planFor("box_assessment", q); p.OK || p.Code != c.code || p.Reason == "" {
			t.Errorf("%s: ok=%v code=%q want %q reason=%q", name, p.OK, p.Code, c.code, p.Reason)
		}
	}
}

func TestSecurityAssessBoxLaunchOfARepositoryReachesTheSeam(t *testing.T) {
	h, f := boxHarness(t, "")
	f.facts.RemoteCloneAllowed, f.facts.RepoHostListed = true, true
	var got dashapi.BoxRunIn
	inner := f.script
	f.script = func(ctx context.Context, in dashapi.BoxRunIn, hk dashapi.BoxRunHooks) dashapi.BoxRunOut {
		got = in
		return inner(ctx, in, hk)
	}
	commit := strings.Repeat("c", 40)
	code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast"}, "repo_url": "https://github.com/acme/app", "commit": commit, "confirm": "scope-aaaa"})
	if code != http.StatusOK && code != http.StatusAccepted {
		t.Fatalf("%d %v", code, body)
	}
	h.boxWait()
	if got.RepoURL != "https://github.com/acme/app" || got.Commit != commit {
		t.Fatalf("the seam got %+v", got)
	}
	run, ok := h.runs.Get(boxRun)
	if !ok || run.Box == nil || run.Box.Source != "repository" || run.Box.Commit != commit {
		t.Fatalf("record: %+v", run.Box)
	}
}

func TestSecurityAssessBoxHeldCardNamesWhatWouldRun(t *testing.T) {
	h, f := boxHarness(t, "")
	f.facts.Engines["dast"] = dashapi.BoxEngine{Available: true}
	body := map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": boxRun, "box": map[string]any{
		"steps": []string{"sast", "tests", "dast"}, "test_command": "make test", "app_start": "python3 app.py", "app_port": 5000,
		"run_confirm": true, "dast_accept": true, "confirm": "scope-aaaa",
	}}
	rec, p := newLLMRTHold(t, h).post(body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	labels := map[string]string{}
	for _, d := range p.Details {
		labels[d.Label] = d.Value
	}
	if labels["Runs the project's code"] != "yes" || labels["Test command"] != "make test" || !strings.Contains(labels["App command"], "python3 app.py on port 5000") || labels["Active app scan inside the box"] != "yes" {
		t.Errorf("card rows: %v", labels)
	}
	if !strings.Contains(p.What, "evidence, never a result") {
		t.Errorf("what: %q", p.What)
	}
	if len(f.runs) != 0 {
		t.Errorf("the held launch started a run")
	}
}

// reviewReady is the node's facts for a ready NVIDIA review: the key is bound to its
// host and the review profile links it and reaches that host only.
func reviewReady(f *fakeBox) {
	f.facts.Engines["review"] = dashapi.BoxEngine{Available: true}
	f.facts.Review = map[string]dashapi.BoxReviewFact{"nvidia": {
		SecretExists: true, SecretBound: true, SecretHosts: []string{"integrate.api.nvidia.com"},
		Profile: dashapi.BoxProfile{Exists: true, Network: "limited", Hosts: []string{"integrate.api.nvidia.com"}, Secrets: 1, Linked: []string{"NVIDIA_API_KEY"}},
	}}
}

const reviewModel = "nvidia:nvidia/nemotron-3.5-lightning-30b-a3b"

func TestSecurityAssessBoxReviewPlan(t *testing.T) {
	h, f := boxHarness(t, "")
	reviewReady(f)
	q := "&steps=review&review_model=" + reviewModel
	p := h.planFor("box_assessment", q)
	b := p.Box
	if !p.OK || b == nil || !b.ReviewBox || b.ScanBox || b.RunBox || b.Minutes != secassess.BoxReviewMinutes {
		t.Fatalf("plan: ok=%v code=%s %+v", p.OK, p.Code, b)
	}
	r := b.Review
	if r.Provider != "nvidia" || r.Host != "integrate.api.nvidia.com" || r.ModelID != "nvidia/nemotron-3.5-lightning-30b-a3b" || !r.Paid || r.Free {
		t.Fatalf("review block: %+v", r)
	}
	// A keyed model is paid, with a figure only because the price table knows it.
	if !r.Priced || r.MaxUSD <= 0 || !strings.HasPrefix(r.CostWords, "Paid:") || !strings.Contains(r.CostWords, "$") {
		t.Errorf("cost: %+v", r)
	}
	if !strings.Contains(r.Words, "integrate.api.nvidia.com") || len(r.Limits) != len(secassess.BoxReviewLimits) {
		t.Errorf("words: %+v", r)
	}
	byProv := map[string]securityAssessBoxProviderJS{}
	for _, pj := range r.Providers {
		byProv[pj.ID] = pj
	}
	if nv := byProv["nvidia"]; nv.Key != "ready" || !nv.Profile.Exists || nv.CanOfferProfile || len(nv.Models) != 3 || nv.Secret != "NVIDIA_API_KEY" {
		t.Errorf("nvidia: %+v", nv)
	}
	if mi := byProv["mistral"]; mi.Key != "missing" || mi.CanOfferProfile || !strings.Contains(mi.KeyWords, "MISTRAL_API_KEY") {
		t.Errorf("mistral: %+v", mi)
	}
	if z := byProv["zen-free"]; z.Key != "unsupported" || !z.Free {
		t.Errorf("zen-free: %+v", z)
	}
	steps := map[string]securityAssessBoxStepJS{}
	for _, s := range b.Steps {
		steps[s.ID] = s
	}
	if st := steps["review"]; !st.Selected || !st.Runs || st.Trust != "model" || st.Where != "review_box" || st.Skip != "" || st.SkipWhy != "" {
		t.Errorf("review step: %+v", st)
	}
	// The page reads these members by name (web/src/lib/secAssessBox.ts BoxPlan): a Go
	// round trip into this package's own struct would not catch a renamed key.
	var raw struct {
		Box map[string]json.RawMessage `json:"box"`
	}
	if code := getAssessJSON(t, h.s.handleSecurityAssessPlan, "/api/security/assessments/plan?kind=box_assessment&project="+h.hash+q, &raw); code != http.StatusOK {
		t.Fatalf("raw plan: %d", code)
	}
	for _, k := range []string{"review_box", "review"} {
		if _, ok := raw.Box[k]; !ok {
			t.Errorf("the plan's box block has no %q: %v", k, raw.Box)
		}
	}
	var rv map[string]json.RawMessage
	_ = json.Unmarshal(raw.Box["review"], &rv)
	for _, k := range []string{"model", "provider", "host", "model_id", "words", "cost_words", "paid", "priced", "max_usd", "providers", "limits"} {
		if _, ok := rv[k]; !ok {
			t.Errorf("the review block has no %q: %v", k, rv)
		}
	}
	var provs []map[string]json.RawMessage
	_ = json.Unmarshal(rv["providers"], &provs)
	if len(provs) == 0 {
		t.Fatal("no providers")
	}
	for _, k := range []string{"id", "title", "host", "secret", "models", "key", "key_words", "profile", "can_offer_profile"} {
		if _, ok := provs[0][k]; !ok {
			t.Errorf("a provider has no %q: %v", k, provs[0])
		}
	}
	// A model the price table does not know has no figure; a model of a free tier says free.
	p = h.planFor("box_assessment", "&steps=review&review_model=nvidia:nvidia/some-model-nobody-priced")
	if !p.OK || p.Box.Review.Priced || p.Box.Review.MaxUSD != 0 || !strings.Contains(p.Box.Review.CostWords, "does not know this model") || strings.Contains(p.Box.Review.CostWords, "$") {
		t.Errorf("an unpriced model: ok=%v %+v", p.OK, p.Box.Review)
	}
	// The review's refusals each name their rule, and a missing profile can be offered.
	cases := map[string]struct {
		mut  func()
		q    string
		code string
	}{
		"no model":   {func() {}, "&steps=review", secassess.BoxRefusalReviewNoModel},
		"free model": {func() {}, "&steps=review&review_model=zen-free:big-pickle", secassess.BoxRefusalReviewUnsupported},
		"no key":     {func() { f.facts.Review = map[string]dashapi.BoxReviewFact{} }, q, secassess.BoxRefusalReviewKeyMissing},
		"plain key":  {func() { x := f.facts.Review["nvidia"]; x.SecretBound = false; f.facts.Review["nvidia"] = x }, q, secassess.BoxRefusalReviewKeyPlain},
		"key for a host": {func() {
			x := f.facts.Review["nvidia"]
			x.SecretHosts = []string{"api.openai.com"}
			f.facts.Review["nvidia"] = x
		}, q, secassess.BoxRefusalReviewKeyHosts},
		"no profile":       {func() { x := f.facts.Review["nvidia"]; x.Profile = dashapi.BoxProfile{}; f.facts.Review["nvidia"] = x }, q, secassess.BoxRefusalReviewProfile},
		"profile too wide": {func() { x := f.facts.Review["nvidia"]; x.Profile.Network = "open"; f.facts.Review["nvidia"] = x }, q, secassess.BoxRefusalReviewProfileWrong},
		"two secrets": {func() {
			x := f.facts.Review["nvidia"]
			x.Profile.Linked = []string{"NVIDIA_API_KEY", "OPENAI_API_KEY"}
			f.facts.Review["nvidia"] = x
		}, q, secassess.BoxRefusalReviewProfileWrong},
	}
	for name, c := range cases {
		reviewReady(f)
		c.mut()
		p = h.planFor("box_assessment", c.q)
		if p.OK || p.Code != c.code || p.Reason == "" {
			t.Errorf("%s: ok=%v code=%s reason=%q", name, p.OK, p.Code, p.Reason)
		}
		if name == "no profile" {
			var nv securityAssessBoxProviderJS
			for _, pj := range p.Box.Review.Providers {
				if pj.ID == "nvidia" {
					nv = pj
				}
			}
			if !nv.CanOfferProfile || nv.Profile.Exists {
				t.Errorf("a missing profile is not offered: %+v", nv)
			}
		}
	}
	// The default steps do not include the review, and a plan without it has no review box.
	reviewReady(f)
	if p = h.planFor("box_assessment", ""); !p.OK || p.Box.ReviewBox {
		t.Errorf("the default plan: ok=%v %+v", p.OK, p.Box)
	}
}

func TestSecurityAssessBoxReviewLaunchNeedsTheTickAndShowsTheModelsPartApart(t *testing.T) {
	h, f := boxHarness(t, "report_to_org = true\n")
	h.managed(true)
	reviewReady(f)
	f.script = func(ctx context.Context, in dashapi.BoxRunIn, hk dashapi.BoxRunHooks) dashapi.BoxRunOut {
		hk.Upload(3, 900, 0)
		hk.Boxes("hw_vm")
		for _, st := range in.Steps {
			hk.Start(st)
			hk.Done(dashapi.BoxStepRaw{Step: st, Ran: true, Review: &dashapi.BoxReview{
				Provider: "nvidia", Host: "integrate.api.nvidia.com", Model: "nvidia/nemotron-3.5-lightning-30b-a3b", Summary: "The page evals its input.",
				Seen: []dashapi.BoxReviewSeen{{Path: "app.py", Lines: 2}}, Bytes: 40, Paid: true, PromptTokens: 1000, CompletionTokens: 100, HTTP: 200, KeyIsPlaceholder: true,
				Comments: []dashapi.BoxReviewComment{{Path: "app.py", Line: 2, Severity: "high", Text: "eval of request data."}, {Path: "other.py", Line: 1, Severity: "high", Text: "never shown"}},
			}})
		}
		return dashapi.BoxRunOut{BoxesGone: true}
	}
	box := map[string]any{"steps": []string{"review"}, "review_model": reviewModel, "confirm": "scope-aaaa"}
	// Without the tick that the files go to the provider, the launch is refused.
	code, body := h.boxLaunch(boxRun, box)
	if code != http.StatusConflict || !strings.Contains(string(mustJSON(t, body)), secassess.BoxRefusalReviewConfirm) {
		t.Fatalf("no tick: %d %v", code, body)
	}
	if len(f.runs) != 0 {
		t.Fatal("a run started without the tick")
	}
	box["review_confirm"] = true
	if code, body = h.boxLaunch(boxRun, box); code != http.StatusOK {
		t.Fatalf("launch: %d %v", code, body)
	}
	h.boxWait()
	if len(f.runs) != 1 || f.runs[0].ReviewModel != reviewModel || strings.Join(f.runs[0].Steps, ",") != "review" {
		t.Fatalf("seam runs: %+v", f.runs)
	}
	row := h.runRow(boxRun)
	bx := row.Box
	if bx == nil || len(bx.Results) != 1 || row.State == "findings_ready" {
		t.Fatalf("row: %+v %+v", row.State, bx)
	}
	res := bx.Results[0]
	if res.Step != "review" || res.Status != "reviewed" || res.Comments != 1 || res.Findings != 0 || res.Words != "1 model comments (not scanner findings)" || res.Model != "nvidia/nemotron-3.5-lightning-30b-a3b" {
		t.Errorf("result row: %+v", res)
	}
	// The cost is what it is: paid, with a figure because the table knows the model.
	if !strings.HasPrefix(res.CostWords, "Paid: NVIDIA API catalog bills your key") || !strings.Contains(res.CostWords, "1000 prompt and 100 reply tokens") || !strings.Contains(res.CostWords, "$") {
		t.Errorf("cost words: %q", res.CostWords)
	}
	// The report has the model's section, the comment it saw, not the one it did not, and no SARIF.
	rw := httptest.NewRecorder()
	h.s.handleSecurityAssessReport(rw, httptest.NewRequest(http.MethodGet, "/api/security/assessments/report?run="+boxRun, nil))
	rep := rw.Body.String()
	for _, want := range []string{"## Model-generated review (not a scanner result)", "`app.py:2` (high, the model's rating)", "1 model comments were dropped"} {
		if !strings.Contains(rep, want) {
			t.Errorf("the report lacks %q:\n%s", want, rep)
		}
	}
	if strings.Contains(rep, "other.py") {
		t.Errorf("a comment on a file the model was not shown:\n%s", rep)
	}
	if row.Files.SARIF {
		t.Errorf("a review wrote findings: %+v", row.Files)
	}
	// The org audit rows stay content free: no model id, no file, no text. (The private
	// build names the review profile among the profiles, which is a closed word.)
	for _, phase := range []string{"launch", "end"} {
		d := h.auditDetail(phase)
		for _, banned := range []string{"nemotron", "eval", "app.py", "integrate.api.nvidia.com", "NVIDIA_API_KEY", "other.py"} {
			if strings.Contains(d, banned) {
				t.Errorf("the %s row carries %q: %s", phase, banned, d)
			}
		}
	}
}

func TestSecurityAssessBoxReviewHeldLaunchCard(t *testing.T) {
	h, f := boxHarness(t, "")
	reviewReady(f)
	body := map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": boxRun, "box": map[string]any{
		"steps": []string{"review"}, "review_model": reviewModel, "review_confirm": true, "confirm": "scope-aaaa",
	}}
	rec, p := newLLMRTHold(t, h).post(body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	labels := map[string]string{}
	warn := map[string]bool{}
	for _, d := range p.Details {
		labels[d.Label] = d.Value
		warn[d.Label] = d.Warn
	}
	if !strings.Contains(labels["Model review"], "nvidia/nemotron-3.5-lightning-30b-a3b") || labels["Files go to"] != "integrate.api.nvidia.com" || !warn["Files go to"] ||
		!strings.HasPrefix(labels["Model cost"], "Paid:") {
		t.Errorf("card rows: %v", labels)
	}
	if strings.Contains(p.What, "uses no model key") || !strings.Contains(p.What, "placeholder") || !strings.Contains(p.What, "integrate.api.nvidia.com") {
		t.Errorf("what: %q", p.What)
	}
	if len(f.runs) != 0 {
		t.Error("the held launch started something")
	}
	// A held launch without the tick is refused at the hold, in the launch's own words.
	body["box"].(map[string]any)["review_confirm"] = false
	if rec, _ = newLLMRTHold(t, h).post(body); rec.Code != http.StatusConflict {
		t.Errorf("no tick at the hold: %d %s", rec.Code, rec.Body)
	}
}

// Under the token-usage developer cost display (T-204, D-013) the review writes no dollar
// figure anywhere a person reads: not in the plan, not on the held card, not in a run's
// row, not in report.md (the display is carried on the run's record, so a report written
// later does not change its mind). The ceiling in dollars is not sent either.
func TestSecurityAssessBoxReviewWritesNoDollarUnderTheTokenDisplay(t *testing.T) {
	h, f := boxHarness(t, "")
	reviewReady(f)
	h.s.opts.OrgClient = enrolledService()
	if err := store.New(h.s.opts.DB).UpsertOrgDisplayPolicy(context.Background(), store.OrgDisplayPolicyRow{
		OrgID: "org-1", Version: 1, DeveloperCostDisplay: "tokens", Body: "{}", BodyHash: "h", Signature: "sig", ServerPubkey: "pk", ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	noDollar := func(what, s string) {
		t.Helper()
		if strings.Contains(s, "$") {
			t.Errorf("%s carries a dollar figure under the token display: %q", what, s)
		}
	}
	p := h.planFor("box_assessment", "&steps=review&review_model="+reviewModel)
	if !p.OK || p.Box == nil {
		t.Fatalf("plan: ok=%v code=%s", p.OK, p.Code)
	}
	r := p.Box.Review
	if !r.Paid || !r.Priced || !strings.HasPrefix(r.CostWords, "Paid: NVIDIA API catalog bills your key") || !strings.Contains(r.CostWords, "prompt tokens") || r.MaxUSD != 0 {
		t.Errorf("the plan's review block: %+v", r)
	}
	noDollar("the plan's cost words", r.CostWords)
	var raw struct {
		Box struct {
			Review map[string]json.RawMessage `json:"review"`
		} `json:"box"`
	}
	if code := getAssessJSON(t, h.s.handleSecurityAssessPlan, "/api/security/assessments/plan?kind=box_assessment&project="+h.hash+"&steps=review&review_model="+reviewModel, &raw); code != http.StatusOK {
		t.Fatalf("raw plan: %d", code)
	}
	if v, ok := raw.Box.Review["max_usd"]; ok {
		t.Errorf("the plan sends a dollar ceiling under the token display: %s", v)
	}
	body := map[string]any{"assessment": "box_assessment", "project_root_hash": h.hash, "run_id": boxRun, "box": map[string]any{
		"steps": []string{"review"}, "review_model": reviewModel, "review_confirm": true, "confirm": "scope-aaaa",
	}}
	rec, hp := newLLMRTHold(t, h).post(body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	for _, d := range hp.Details {
		noDollar("the held card row "+d.Label, d.Value)
		if d.Label == "Model cost" && !strings.HasPrefix(d.Value, "Paid:") {
			t.Errorf("model cost row: %q", d.Value)
		}
	}
	f.script = func(ctx context.Context, in dashapi.BoxRunIn, hk dashapi.BoxRunHooks) dashapi.BoxRunOut {
		hk.Upload(3, 900, 0)
		hk.Boxes("hw_vm")
		for _, st := range in.Steps {
			hk.Start(st)
			hk.Done(dashapi.BoxStepRaw{Step: st, Ran: true, Review: &dashapi.BoxReview{
				Provider: "nvidia", Host: "integrate.api.nvidia.com", Model: "nvidia/nemotron-3.5-lightning-30b-a3b", Summary: "The page evals its input.",
				Seen: []dashapi.BoxReviewSeen{{Path: "app.py", Lines: 2}}, Bytes: 40, Paid: true, PromptTokens: 1000, CompletionTokens: 100, HTTP: 200, KeyIsPlaceholder: true,
				Comments: []dashapi.BoxReviewComment{{Path: "app.py", Line: 2, Severity: "high", Text: "eval of request data."}},
			}})
		}
		return dashapi.BoxRunOut{BoxesGone: true}
	}
	if code, out := h.boxLaunch(boxRun, map[string]any{"steps": []string{"review"}, "review_model": reviewModel, "review_confirm": true, "confirm": "scope-aaaa"}); code != http.StatusOK {
		t.Fatalf("launch: %d %v", code, out)
	}
	h.boxWait()
	row := h.runRow(boxRun)
	if row.Box == nil || len(row.Box.Results) != 1 {
		t.Fatalf("row: %+v", row)
	}
	cw := row.Box.Results[0].CostWords
	if !strings.HasPrefix(cw, "Paid: NVIDIA API catalog bills your key") || !strings.Contains(cw, "1000 prompt and 100 reply tokens") {
		t.Errorf("the row still says paid and the tokens: %q", cw)
	}
	noDollar("the run row's cost words", cw)
	rw := httptest.NewRecorder()
	h.s.handleSecurityAssessReport(rw, httptest.NewRequest(http.MethodGet, "/api/security/assessments/report?run="+boxRun, nil))
	rep := rw.Body.String()
	if i := strings.Index(rep, "Cost:"); i < 0 {
		t.Fatalf("the report has no cost line:\n%s", rep)
	} else {
		noDollar("the report's cost line", rep[i:i+strings.Index(rep[i:], "\n")])
	}
	// The display changes after the run: the written report and the stored record keep the
	// display the run was launched under, while the live row follows the display now.
	if err := store.New(h.s.opts.DB).UpsertOrgDisplayPolicy(context.Background(), store.OrgDisplayPolicyRow{
		OrgID: "org-1", Version: 2, DeveloperCostDisplay: "usd", Body: "{}", BodyHash: "h", Signature: "sig", ServerPubkey: "pk", ReceivedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if cw := h.runRow(boxRun).Box.Results[0].CostWords; !strings.Contains(cw, "$") {
		t.Errorf("the dollar view lost its figure: %q", cw)
	}
}

func TestSecurityAssessBoxReviewProfileRoute(t *testing.T) {
	h, f := boxHarness(t, "")
	url := "/api/security/assessments/box-profiles"
	if w := postAssess(t, h.s.handleSecurityAssessBoxProfiles, url, map[string]any{"review": "nvidia"}, false); w.Code != http.StatusForbidden || len(f.reviewOffers) != 0 {
		t.Fatalf("without the confirm token: %d %v", w.Code, f.reviewOffers)
	}
	w := postAssess(t, h.s.handleSecurityAssessBoxProfiles, url, map[string]any{"review": "nvidia"}, true)
	var raw map[string][]map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil || w.Code != http.StatusOK || len(raw["profiles"]) != 1 || raw["profiles"][0]["name"] != "assess-review-nvidia" || raw["profiles"][0]["created"] != true {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if strings.Join(f.reviewOffers, ",") != "nvidia" || f.offered != 0 {
		t.Errorf("offers: review %v base %d", f.reviewOffers, f.offered)
	}
	// A provider a box cannot call, and one that is not in the table, are refused.
	for _, bad := range []string{"zen-free", "acme", "../x"} {
		if w := postAssess(t, h.s.handleSecurityAssessBoxProfiles, url, map[string]any{"review": bad}, true); w.Code != http.StatusBadRequest {
			t.Errorf("%q: %d %s", bad, w.Code, w.Body)
		}
	}
	if len(f.reviewOffers) != 1 {
		t.Errorf("a refused provider was offered: %v", f.reviewOffers)
	}
	// An empty body still makes the three base profiles.
	if w := postAssess(t, h.s.handleSecurityAssessBoxProfiles, url, map[string]any{}, true); w.Code != http.StatusOK || f.offered != 1 {
		t.Errorf("base offer: %d offers %d", w.Code, f.offered)
	}
}

func TestBoxRawOfPricesOnlyAKeyedModelTheTableKnows(t *testing.T) {
	price := func(model string, in, out int64) (float64, bool) {
		if model == "known" {
			return float64(in+out) / 1e6, true
		}
		return 0, false
	}
	mk := func(model string, paid, free bool) dashapi.BoxStepRaw {
		return dashapi.BoxStepRaw{Step: "review", Ran: true, Review: &dashapi.BoxReview{Model: model, Paid: paid, Free: free, PromptTokens: 1000, CompletionTokens: 500}}
	}
	if got := boxRawOf(mk("known", true, false), price).Review.Cost; !got.Paid || !got.Priced || got.USD != 0.0015 {
		t.Errorf("keyed and known: %+v", got)
	}
	if got := boxRawOf(mk("unknown", true, false), price).Review.Cost; !got.Paid || got.Priced || got.USD != 0 {
		t.Errorf("keyed and unknown: %+v", got)
	}
	if got := boxRawOf(mk("known", false, true), price).Review.Cost; !got.Free || got.Paid || got.Priced || got.USD != 0 {
		t.Errorf("free: %+v", got)
	}
	if got := boxRawOf(mk("known", true, false), nil).Review.Cost; got.Priced {
		t.Errorf("no price table: %+v", got)
	}
	if got := boxRawOf(dashapi.BoxStepRaw{Step: "sast", Ran: true}, price); got.Review != nil {
		t.Errorf("another step grew a review: %+v", got)
	}
}
