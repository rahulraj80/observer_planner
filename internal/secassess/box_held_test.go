package secassess

import (
	"strings"
	"testing"
)

// heldRow finds a held card's row by label.
func boxHeldRowOf(card BoxHeld, label string) (BoxHeldRow, bool) {
	for _, r := range card.Rows {
		if r.Label == label {
			return r, true
		}
	}
	return BoxHeldRow{}, false
}

// The card of a parked launch names each command the project's code would run in the
// box, marked for a second read, and names none of them for a run that starts no code.
func TestBoxHeldCardNamesTheCommandsThatWouldRun(t *testing.T) {
	f := boxFacts()
	ok := BoxGate{
		OK: true, Row: BoxRowFacts{ID: "zz-fake", Label: "Fake sandbox zz-fake"}, Minutes: 15,
		Request: BoxRequest{TestCommand: "make\ttest\n&& echo done", AppStart: "python3 app.py", AppPort: 5000, DASTAccept: true},
		Run:     []BoxStep{BoxSAST, BoxTests, BoxDAST}, Box: true, RunBox: true,
	}
	card := BoxHeldCard(BoxHeldInput{Gate: ok, Facts: f, Project: "demo"})
	if r, found := boxHeldRowOf(card, "test command"); !found || !r.Check || r.Value != "make test && echo done" {
		t.Errorf("test command row: %+v", r)
	}
	if r, found := boxHeldRowOf(card, "app command"); !found || !r.Check || r.Value != "python3 app.py on port 5000" {
		t.Errorf("app command row: %+v", r)
	}
	if r, found := boxHeldRowOf(card, "active app scan inside the box"); !found || !r.Check || r.Value != "yes" {
		t.Errorf("active scan row: %+v", r)
	}
	ok.Request.DASTAccept = false
	if r, _ := boxHeldRowOf(BoxHeldCard(BoxHeldInput{Gate: ok, Facts: f}), "active app scan inside the box"); r.Value != "no" {
		t.Errorf("an unticked scan reads %q", r.Value)
	}

	scan := BoxGate{OK: true, Row: ok.Row, Minutes: 15, Run: []BoxStep{BoxSAST}, Box: true}
	for _, label := range []string{"test command", "app command", "active app scan inside the box", "model cost"} {
		if _, found := boxHeldRowOf(BoxHeldCard(BoxHeldInput{Gate: scan, Facts: f, ReviewCost: "Paid: x."}), label); found {
			t.Errorf("a scan-only run's card has a %q row", label)
		}
	}
	for _, r := range card.Rows {
		if strings.Contains(r.Value, "—") || strings.Contains(strings.ToLower(r.Value), "sandhold") {
			t.Errorf("row %q: %q", r.Label, r.Value)
		}
	}
}

// The review's cost row is the caller's sentence for a run that has a review box, and a
// card without one says nothing of cost.
func TestBoxHeldCardCarriesTheReviewCostOnlyForAReviewRun(t *testing.T) {
	f := boxFacts()
	g := BoxGate{OK: true, Row: BoxRowFacts{ID: "zz-fake", Label: "Fake sandbox zz-fake"}, Minutes: 15, Run: []BoxStep{BoxReview}, ReviewBox: true}
	if r, found := boxHeldRowOf(BoxHeldCard(BoxHeldInput{Gate: g, Facts: f, ReviewCost: "Paid: bills your key."}), "model cost"); !found || r.Value != "Paid: bills your key." || r.Check {
		t.Errorf("model cost row: %+v", r)
	}
	if _, found := boxHeldRowOf(BoxHeldCard(BoxHeldInput{Gate: g, Facts: f}), "model cost"); found {
		t.Error("a card with no cost sentence has a model cost row")
	}
}
