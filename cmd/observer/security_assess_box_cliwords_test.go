//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// security_assess_box_cliwords_test.go pins the sentences the command prints from the
// daemon's answers: the end line of a run (the true file counts, in the words of what
// happened to the files), the plan with and without a scan box and with a folder, the
// held and refused launches, and the extra hosts the run's boxes reached.

func TestBoxEndLineSaysTheTrueFileCount(t *testing.T) {
	for name, c := range map[string]struct {
		n        boxFileCounts
		findings int
		gone     bool
		want     string
	}{
		"scanned here, none copied": {boxFileCounts{Scanned: 2179}, 0, true, "Run r1 ended; 2179 files were read on this machine and none was copied into a box; 0 findings in all; boxes deleted: true."},
		"copied and read":           {boxFileCounts{Copied: 120, Scanned: 120}, 3, true, "Run r1 ended; 120 files were copied into a box; 3 findings in all; boxes deleted: true."},
		"copied, steps read fewer":  {boxFileCounts{Copied: 120, Scanned: 100}, 1, true, "Run r1 ended; 120 files were copied into a box (the steps read up to 100); 1 findings in all; boxes deleted: true."},
		"copied, no count":          {boxFileCounts{Copied: 5}, 0, true, "Run r1 ended; 5 files were copied into a box; 0 findings in all; boxes deleted: true."},
		"nothing":                   {boxFileCounts{}, 0, true, "Run r1 ended; no file was copied into a box and no step read the files; 0 findings in all; boxes deleted: true."},
		"a box not confirmed gone":  {boxFileCounts{Copied: 5}, 0, false, "Run r1 ended; 5 files were copied into a box; 0 findings in all; boxes deleted: false."},
	} {
		if got := boxEndLine("r1", c.n, c.findings, c.gone); got != c.want {
			t.Errorf("%s:\n got %q\nwant %q", name, got, c.want)
		}
	}
}

// The end of a run, as the command prints it from the daemon's run list: a step that read
// files says how many, and a review that the host refused carries the host's own words.
func TestPrintBoxResultShowsTheFilesAndTheHostsWords(t *testing.T) {
	var out bytes.Buffer
	rows := []boxResultRow{
		{Step: "secrets", Status: "none_reported", Files: 2179, FilesGiven: 2179},
		{Step: "review", Status: "unknown", Reason: "model_key_refused", Model: "openai/gpt-5-mini", HostWords: "The host answered HTTP 403 and said: Forbidden", CostWords: "no tokens were counted"},
	}
	if err := printBoxResult(&out, "r1", rows, "", boxFileCounts{Scanned: 2179}, 0, true, false, false, nil); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	for _, want := range []string{
		"2179 files were read on this machine and none was copied into a box",
		"The host answered HTTP 403 and said: Forbidden", "no tokens were counted", "the model's opinion, kept apart from the scanners' findings",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the result lacks %q:\n%s", want, text)
		}
	}
}

// A run whose boxes are not confirmed gone is an error the command exits with, and the
// same words are printed either way.
func TestPrintBoxResultErrorsWhenABoxIsNotConfirmedGone(t *testing.T) {
	var out bytes.Buffer
	if err := printBoxResult(&out, "r1", nil, "", boxFileCounts{}, 0, false, false, false, nil); err == nil {
		t.Error("a run whose box was not confirmed deleted printed no error")
	}
	if err := printBoxResult(&out, "r1", nil, "", boxFileCounts{}, 0, true, true, false, nil); err == nil {
		t.Error("a run with a leftover box printed no error")
	}
	if err := printBoxResult(&out, "r1", nil, "", boxFileCounts{}, 0, true, false, false, nil); err != nil {
		t.Errorf("a clean end: %v", err)
	}
}

func TestPrintBoxPlanSaysWhatTheFilesDo(t *testing.T) {
	read := func(js string) boxPlanAnswer {
		t.Helper()
		var p boxPlanAnswer
		if err := json.Unmarshal([]byte(js), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	// No step of the plan puts a file in a scan or run box: the folder's size is only what
	// the steps look at, and the plan says no file is copied.
	var b bytes.Buffer
	printBoxPlan(&b, "/p/repo", "", read(`{"ok":true,"box":{"provider":"x","upload":{"files":2179,"bytes":9000000,"excluded":12}}}`))
	if got := b.String(); !strings.Contains(got, "files in scope: 2179 files") || strings.Contains(got, "upload:") || !strings.Contains(got, "no file is copied into a scan or run box") {
		t.Errorf("no scan box:\n%s", got)
	}
	// A scan box and a folder inside the project: what is copied, which folder, where the
	// results are kept.
	b.Reset()
	printBoxPlan(&b, "/p/repo", "crates/app", read(`{"ok":true,"box":{"scan_box":true,"upload":{"files":2179,"bytes":9000000,"excluded":12}}}`))
	for _, want := range []string{
		"upload: 2179 files, 9000000 bytes, 12 kept out", "the folder /p/repo/crates/app inside the project /p/repo", "only that folder is copied and scanned",
		"results are kept under /p/repo/.observer/assessments",
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("a scan box and a folder lacks %q:\n%s", want, b.String())
		}
	}
	// A plan that is not ok still says what the upload would have been.
	b.Reset()
	printBoxPlan(&b, "/p/repo", "", read(`{"ok":false,"box":{"upload":{"files":1,"bytes":2,"excluded":0}}}`))
	if !strings.Contains(b.String(), "upload: 1 files") {
		t.Errorf("a refused plan:\n%s", b.String())
	}
	// A missing saved profile is named with the command that makes it, and the extra hosts
	// say how to leave them out.
	b.Reset()
	printBoxPlan(&b, "/p/repo", "", read(`{"ok":true,"box":{"scan_box":true,"can_offer_profiles":true,"extra_hosts":{"on":true,"words":"two hosts"}}}`))
	for _, want := range []string{"observer security assess box profiles --create", "extra hosts: two hosts", "--no-extra-hosts leaves them out of this run"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("the plan lacks %q:\n%s", want, b.String())
		}
	}
}

// The held launch says nothing started and how a person confirms it; an answer that cannot
// be read still says it was held. A refusal speaks in its own sentence, in the order
// reason, error, message, and a plain text answer is the sentence.
func TestBoxHeldAndRefusedWordsAreSentences(t *testing.T) {
	held := boxHeldWords([]byte(`{"code":"confirm_required","message":"x","pending":{"id":"pend-abc","expires_at":"2026-12-03T02:40:14Z"}}`))
	for _, want := range []string{"held for a person", "agent's shell", "Nothing started", "observer terminals confirm pend-abc", "2026-12-03T02:40:14Z"} {
		if !strings.Contains(held, want) {
			t.Errorf("held words lack %q: %s", want, held)
		}
	}
	if got := boxHeldWords([]byte("nonsense")); !strings.Contains(got, "held for a person") || !strings.Contains(got, "nonsense") {
		t.Errorf("an unreadable hold: %s", got)
	}
	for name, c := range map[string]struct{ raw, want string }{
		"the reason first":   {`{"reason":"that run was already started","error":"conflict","message":"m"}`, "that run was already started"},
		"then the error":     {`{"error":"that run was already started","code":"x"}`, "that run was already started"},
		"then the message":   {`{"message":"say this"}`, "say this"},
		"plain text":         {`plain text`, "plain text"},
		"nothing to read":    {`{}`, "{}"},
		"surrounding spaces": {"  plain text \n", "plain text"},
	} {
		if got := boxRefusedWords([]byte(c.raw)); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// The report names the extra hosts every box of the run reached, the fetch box included
// (it is deleted before the others are made, so its reading is kept on its leg), each once
// and in lower case, and a host that is not an extra host never.
func TestExtraHostsReachedCountsTheFetchBox(t *testing.T) {
	r := &assessBoxRun{legs: map[boxKind]*boxLeg{
		boxKindFetch: {reached: []string{"github.com", "GitLab.com"}},
		boxKindRun:   {reached: []string{"deb.debian.org", "proxy.golang.org", "pypi.org"}},
		boxKindScan:  {},
	}}
	got := r.extraHostsReached()
	slices.Sort(got)
	if !slices.Equal(got, []string{"gitlab.com", "proxy.golang.org"}) {
		t.Errorf("reached %v", got)
	}
	r.legs[boxKindReview] = &boxLeg{reached: []string{"PROXY.golang.org"}}
	if again := r.extraHostsReached(); len(again) != 2 {
		t.Errorf("a host read back twice was counted twice: %v", again)
	}
	if got := (&assessBoxRun{}).extraHostsReached(); len(got) != 0 {
		t.Errorf("none: %v", got)
	}
}
