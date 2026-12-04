package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// security_assess_box_hosts_test.go: the plan, the held card, the launch and the report
// say which extra hosts a box may reach and why; the per-run choice and the setting
// switch them off, and a Go project's tests then say the module host is not allowed.

func goBoxHarness(t *testing.T, cfg string) (*relaxHarness, *fakeBox) {
	h, f := boxHarness(t, cfg)
	f.facts.GoModules = true
	f.facts.Run.Hosts = []string{"deb.debian.org", "pypi.org", "proxy.golang.org", "sum.golang.org"}
	return h, f
}

const goTestsQuery = "&steps=sast,tests&test_command=go%20test%20./...&run_confirm=1"

func TestSecurityAssessBoxPlanNamesTheExtraHosts(t *testing.T) {
	h, _ := goBoxHarness(t, "")
	p := h.planFor("box_assessment", goTestsQuery)
	if !p.OK || p.Box == nil || !p.Box.RunBox {
		t.Fatalf("plan: %v %s %s", p.OK, p.Code, p.Reason)
	}
	x := p.Box.ExtraHosts
	if !x.On || len(x.Allowed) != 2 || !strings.Contains(x.Words, "Allowed: proxy.golang.org, sum.golang.org (Go modules for your tests)") {
		t.Fatalf("extra hosts: %+v", x)
	}
	// This run's choice: the tests are not run and say why.
	p = h.planFor("box_assessment", goTestsQuery+"&no_extra_hosts=1")
	var tests securityAssessBoxStepJS
	for _, s := range p.Box.Steps {
		if s.ID == "tests" {
			tests = s
		}
	}
	if !p.OK || p.Box.RunBox || tests.Runs || tests.Skip != secassess.BoxRefusalHostOff || !strings.Contains(tests.SkipWhy, "module host is not allowed") {
		t.Fatalf("off for this run: %+v %+v", p.Box.ExtraHosts, tests)
	}
	if p.Box.ExtraHosts.On || p.Box.ExtraHosts.OffBySetting || !p.Box.Request.NoExtraHosts {
		t.Fatalf("off for this run: %+v", p.Box.ExtraHosts)
	}
	// The setting: read as it is on disk now, no restart.
	h.setConfig("box_extra_hosts = false\n")
	p = h.planFor("box_assessment", goTestsQuery)
	if p.Box.ExtraHosts.On || !p.Box.ExtraHosts.OffBySetting || !strings.Contains(p.Box.ExtraHosts.Words, "in Settings") {
		t.Fatalf("setting: %+v", p.Box.ExtraHosts)
	}
}

func TestSecurityAssessBoxLaunchCarriesTheChoiceAndTheReportNamesTheHosts(t *testing.T) {
	h, f := goBoxHarness(t, "")
	base := f.script
	f.script = func(ctx context.Context, in dashapi.BoxRunIn, hk dashapi.BoxRunHooks) dashapi.BoxRunOut {
		out := base(ctx, in, hk)
		if !in.NoExtraHosts {
			out.ExtraHosts = []string{"proxy.golang.org", "sum.golang.org"}
		}
		return out
	}
	code, body := h.boxLaunch(boxRun, map[string]any{"steps": []string{"sast", "tests"}, "test_command": "go test ./...", "run_confirm": true, "confirm": "scope-aaaa"})
	if code != http.StatusOK {
		t.Fatalf("launch: %d %v", code, body)
	}
	h.boxWait()
	if len(f.runs) != 1 || f.runs[0].NoExtraHosts {
		t.Fatalf("seam: %+v", f.runs)
	}
	rw := httptest.NewRecorder()
	h.s.handleSecurityAssessReport(rw, httptest.NewRequest(http.MethodGet, "/api/security/assessments/report?run="+boxRun, nil))
	if !strings.Contains(rw.Body.String(), "this run allowed: proxy.golang.org, sum.golang.org (Go modules for your tests)") {
		t.Fatalf("report:\n%s", rw.Body.String())
	}
	// Off for the run: the seam is told, and the report says so.
	const run2 = "0123456789abcdee"
	code, body = h.boxLaunch(run2, map[string]any{"steps": []string{"sast"}, "no_extra_hosts": true, "confirm": "scope-aaaa"})
	if code != http.StatusOK {
		t.Fatalf("launch 2: %d %v", code, body)
	}
	h.boxWait()
	if len(f.runs) != 2 || !f.runs[1].NoExtraHosts {
		t.Fatalf("seam 2: %+v", f.runs)
	}
	rw = httptest.NewRecorder()
	h.s.handleSecurityAssessReport(rw, httptest.NewRequest(http.MethodGet, "/api/security/assessments/report?run="+run2, nil))
	if !strings.Contains(rw.Body.String(), "Extra hosts were switched off for this run") {
		t.Fatalf("report 2:\n%s", rw.Body.String())
	}
}

func TestSecurityAssessBoxHeldCardNamesTheExtraHosts(t *testing.T) {
	h, _ := goBoxHarness(t, "")
	b := securityAssessLaunchRequest{
		Assessment: "box_assessment", ProjectRootHash: h.hash, RunID: boxRun,
		Box: &secassess.BoxRequest{Steps: []string{"sast", "tests"}, TestCommand: "go test ./...", RunConfirm: true, Confirm: "scope-aaaa"},
	}
	held := h.s.securityAssessBoxHeld(httptest.NewRequest(http.MethodPost, "/", nil), b)
	if held.Card == nil {
		t.Fatal("no card")
	}
	found := false
	for _, d := range held.Card.Details {
		if d.Label == "Extra hosts" && strings.Contains(d.Value, "proxy.golang.org, sum.golang.org (Go modules for your tests)") {
			found = true
		}
	}
	if !found {
		t.Fatalf("card: %+v", held.Card.Details)
	}
}

// The plan's JSON keys are what the web reads (a Go round trip hides a renamed key).
func TestSecurityAssessBoxExtraHostsJSONKeys(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/lib/secAssessBox.ts")
	if err != nil {
		t.Skip("no web tree")
	}
	for _, k := range []string{"extra_hosts?: BoxExtraHosts", "off_by_setting?: boolean", "allowed: BoxExtraHost[]", "no_extra_hosts?: boolean", "words: string"} {
		if !strings.Contains(string(src), k) {
			t.Errorf("the web does not read %q", k)
		}
	}
	h, _ := goBoxHarness(t, "")
	w := httptest.NewRecorder()
	h.s.handleSecurityAssessPlan(w, httptest.NewRequest(http.MethodGet, "/api/security/assessments/plan?kind=box_assessment&project="+h.hash+goTestsQuery, nil))
	for _, k := range []string{`"extra_hosts":{`, `"allowed":[`, `"words":"Allowed: proxy.golang.org`, `"why":"Go modules for your tests"`} {
		if !strings.Contains(w.Body.String(), k) {
			t.Errorf("the plan lacks %s", k)
		}
	}
}
