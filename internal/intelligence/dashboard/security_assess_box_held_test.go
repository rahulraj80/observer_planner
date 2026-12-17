//go:build !sbo_omit_security

package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/intelligence/cost"
	"github.com/marmutapp/superbased-observer/internal/secassess"
	"github.com/marmutapp/superbased-observer/internal/secassesssvc"
)

// heldRows reads a held card's rows by label and by warning mark.
func heldRows(p dashapi.PendingLaunch) (value map[string]string, warn map[string]bool) {
	value, warn = map[string]string{}, map[string]bool{}
	for _, d := range p.Details {
		value[d.Label], warn[d.Label] = d.Value, d.Warn
	}
	return value, warn
}

// The card of an agent's parked launch names every command the project's code would
// run in the box and the separate tick for an active app scan: a confirm without them
// would start code the person was never shown.
func TestSecurityAssessBoxHeldCardNamesWhatWouldRun(t *testing.T) {
	h, f := setupBoxHarness(t, "")
	f.facts.Engines["dast"] = dashapi.BoxEngineFact{Available: true}
	body := h.boxLaunchBody(boxRun, consentedBox(map[string]any{
		"steps": []string{"sast", "tests", "dast"}, "test_command": "make test", "app_start": "python3 app.py", "app_port": 5000,
		"run_confirm": true, "dast_accept": true,
	}))
	rec, p := newLLMRTHold(t, h).post(body)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	value, warn := heldRows(p)
	if value["test command"] != "make test" || !warn["test command"] ||
		!strings.Contains(value["app command"], "python3 app.py on port 5000") || !warn["app command"] ||
		value["active app scan inside the box"] != "yes" || !warn["active app scan inside the box"] {
		t.Errorf("card rows: %v", value)
	}
	if f.count() != 0 {
		t.Error("the held launch started a run")
	}
	// Without the app scan's tick the hold refuses in the launch's own words: a card
	// that offered a confirm for an active scan nobody ticked would be a card of a
	// launch the rules refuse.
	body = h.boxLaunchBody(boxRun, consentedBox(map[string]any{
		"steps": []string{"sast", "tests", "dast"}, "test_command": "make test", "app_start": "python3 app.py", "app_port": 5000,
		"run_confirm": true,
	}))
	if rec, _ = newLLMRTHold(t, h).post(body); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), secassess.BoxRefusalNeedsConfirm) {
		t.Errorf("an app scan without its tick: %d %s", rec.Code, rec.Body)
	}
}

// A held run box's card carries the extra hosts the boxes may reach and why.
func TestSecurityAssessBoxHeldCardNamesTheExtraHosts(t *testing.T) {
	h, _ := setupBoxHarness(t, "")
	rec, p := newLLMRTHold(t, h).post(h.boxLaunchBody(boxRun, consentedBox(map[string]any{
		"steps": []string{"sast", "tests"}, "test_command": "go test ./...", "run_confirm": true,
	})))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	var text strings.Builder
	for _, d := range p.Details {
		text.WriteString(d.Label + ": " + d.Value + "\n")
	}
	if !strings.Contains(text.String(), "proxy.golang.org, sum.golang.org (Go modules for your tests)") {
		t.Errorf("the card does not name the Go module hosts:\n%s", text.String())
	}
}

// A held review launch names the model, the host the files go to and what the call may
// cost, in the plan's own words, and a launch without the review's tick is refused at
// the hold.
func TestSecurityAssessBoxReviewHeldLaunchCard(t *testing.T) {
	h, f := setupBoxHarness(t, "")
	box := consentedBox(map[string]any{"steps": []string{"review"}, "review_model": "openai:gpt-5", "review_confirm": true})
	rec, p := newLLMRTHold(t, h).post(h.boxLaunchBody(boxRun, box))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("held = %d %s", rec.Code, rec.Body)
	}
	value, warn := heldRows(p)
	if !strings.Contains(strings.Join(mapValues(value), "\n"), "api.openai.com") {
		t.Errorf("the card does not name the host the files go to: %v", value)
	}
	if !strings.HasPrefix(value["model cost"], "Paid:") || warn["model cost"] {
		t.Errorf("model cost row: %q (warn %v)", value["model cost"], warn["model cost"])
	}
	if f.count() != 0 {
		t.Error("the held launch started something")
	}
	box["review_confirm"] = false
	if rec, _ = newLLMRTHold(t, h).post(h.boxLaunchBody(boxRun, box)); rec.Code != http.StatusConflict {
		t.Errorf("no tick at the hold: %d %s", rec.Code, rec.Body)
	}
}

// The held card's cost sentence is the plan's: a dollar ceiling when the developer's
// display shows dollars and the price table knows the model, and no dollar figure under
// the token display, whatever the table knows.
func TestSecurityAssessBoxReviewHeldCardCostFollowsTheDisplay(t *testing.T) {
	engine := cost.NewEngine(config.IntelligenceConfig{})
	engine.Table().Merge(map[string]cost.Pricing{"gpt-5": {Input: 1.25, Output: 10}})
	box := consentedBox(map[string]any{"steps": []string{"review"}, "review_model": "openai:gpt-5", "review_confirm": true})
	costRow := func(h *relaxHarness) string {
		t.Helper()
		rec, p := newLLMRTHold(t, h).post(h.boxLaunchBody(boxRun, box))
		if rec.Code != http.StatusAccepted {
			t.Fatalf("held = %d %s", rec.Code, rec.Body)
		}
		value, _ := heldRows(p)
		return value["model cost"]
	}

	h, _ := setupBoxHarness(t, "")
	h.s.opts.CostEngine = engine
	if got := costRow(h); !strings.Contains(got, "$") || !strings.Contains(got, "by Observer's price table") {
		t.Errorf("dollar display: %q", got)
	}

	// A node that cannot tell what its organization chose reads tokens, never dollars.
	h, _ = setupBoxHarness(t, "")
	h.s.opts.CostEngine = engine
	h.s.opts.OrgClient = &fakeEnrolment{statusErr: errors.New("status read failed")}
	got := costRow(h)
	if strings.Contains(got, "$") || !strings.HasPrefix(got, "Paid:") {
		t.Errorf("token display: %q", got)
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// A launch a plan's own rules would refuse is refused at the hold and the card never
// reads as if it would run.
func TestSecurityAssessBoxHeldCardOfARefusedLaunchSaysSo(t *testing.T) {
	h, _ := boxHarness(t, "")
	b := securityAssessLaunchRequest{Assessment: "box_assessment", ProjectRootHash: h.hash, RunID: boxRun, Box: &secassess.BoxRequest{Steps: []string{"sast"}, Confirm: "scope-1"}}
	held := h.s.securityAssessBoxHeld(httptest.NewRequest(http.MethodPost, "/", nil), b)
	if held.Card != nil || held.Refuse == nil {
		t.Fatalf("a launch without consent was held: %+v", held)
	}
}

// A run row carries, with each step, what the step's result is worth (the step table's
// word, the one the plan's step carries), so the page labels the model's review without
// branching on a step's name.
func TestBoxResultsViewCarriesWhatEachStepsResultIsWorth(t *testing.T) {
	rows := boxResultsView([]secassesssvc.BoxStepRec{
		{Step: string(secassess.BoxSAST), Status: "found"},
		{Step: string(secassess.BoxTests), Status: "observed"},
		{Step: string(secassess.BoxReview), Status: "found"},
		{Step: "a step this build does not know", Status: "not_run"},
	}, true, "OpenAI")
	want := []string{"scan", "observed", "model", ""}
	if len(rows) != len(want) {
		t.Fatalf("%d rows", len(rows))
	}
	for i, r := range rows {
		if r.Trust != want[i] {
			t.Errorf("%s: trust %q, want %q", r.Step, r.Trust, want[i])
		}
	}
	raw, _ := json.Marshal(rows[3])
	if strings.Contains(string(raw), `"trust"`) {
		t.Errorf("an unknown step carries a trust word: %s", raw)
	}
}
