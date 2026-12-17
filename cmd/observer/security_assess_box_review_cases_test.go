//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/llmwire"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// security_assess_box_review_cases_test.go pins the model review's security cases at the
// step itself and over the fake node: what the host's refusal becomes (a reason, never the
// key it echoed), what stops the review before any request, the selection that makes no
// box, how earlier steps' findings steer it, and the route it posts to.

// reviewProject writes the files into a folder and returns a run over it with no box.
func reviewProject(t *testing.T, files map[string]string) *assessBoxRun {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	m := sandboxremote.Manifest{}
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		m.Files = append(m.Files, sandboxremote.ManifestFile{Path: name, Size: int64(len(body))})
	}
	r := &assessBoxRun{root: root, m: m, cfg: config.Default()}
	r.in.Nonce = boxSecretsTestNonce
	r.in.ReviewModel = "openai:gpt-5-mini"
	return r
}

func reviewChoice(t *testing.T, s string) secassess.BoxReviewChoice {
	t.Helper()
	c, bad := secassess.BoxParseReviewModel(s)
	if bad != "" {
		t.Fatal(bad)
	}
	return c
}

// fakeAWSKeysFile is a file holding an AWS-shaped key id and secret key. The values are
// built here at run time, in pieces, so that no key-shaped literal sits in the source: GitHub
// push protection refuses a push that adds one, fake or not (the same split release.sh makes
// for its Stripe fixtures). What the test sees is unchanged: a detector-flagged file.
func fakeAWSKeysFile() string {
	id := "AKIA" + "ABCDEFGHIJKLMNOP"
	secret := "wJalrXUtnFEMI/K7MDENG/" + "bPxRfiCYEXAMPLEKEY"
	return "AWS_KEY = '" + id + "'\nAWS_SECRET = '" + secret + "'\n"
}

// A review that has no file it may send makes no box and no call: the step is not run, and
// says why.
func TestReviewMakesNoBoxWhenNoFileQualifies(t *testing.T) {
	r := reviewProject(t, map[string]string{
		"README.md": "# x\n",
		"keys.py":   fakeAWSKeysFile(),
	})
	raw := r.runReview(context.Background())
	if raw.Ran || raw.NotRunReason != "review_no_files" {
		t.Fatalf("%+v", raw)
	}
	if l := r.legs[boxKindReview]; l != nil {
		t.Errorf("a review leg was made for nothing: %+v", l)
	}
}

// The review needs a model the table knows and that a key pays for: none, a provider
// with no model, a provider whose models a box cannot call, and an unknown provider all
// make no box; a run whose connection or upload already failed says so and makes none.
func TestReviewNeedsAKnownKeyedModel(t *testing.T) {
	r := reviewProject(t, map[string]string{"app.py": "import os\nvalue = eval(os.environ['X'])\n"})
	for _, m := range []string{"", "nvidia", "zen-free:big-pickle", "acme:x"} {
		r.in.ReviewModel = m
		if raw := r.runReview(context.Background()); raw.Ran || raw.NotRunReason != "review_no_model" {
			t.Errorf("%q: %+v", m, raw)
		}
	}
	r.in.ReviewModel = "openai:gpt-5-mini"
	r.planCode = "upload_failed"
	if raw := r.runReview(context.Background()); raw.Ran || raw.NotRunReason != "upload_failed" {
		t.Errorf("%+v", raw)
	}
	if l := r.legs[boxKindReview]; l != nil {
		t.Errorf("a review leg was made: %+v", l)
	}
}

// Files that earlier steps reported are read first, and a file the secrets step flagged is
// never sent: it is counted as withheld and kept out of what the model sees.
func TestReviewFlaggedAndWithheldPathsFollowEarlierSteps(t *testing.T) {
	r := reviewProject(t, map[string]string{
		"app.py": "import os\nTOKEN = os.environ['T']\n", "lib/db.py": "import sqlite3\ndef q(x):\n    return sqlite3.connect('a').execute(x)\n", "README.md": "# x\n",
	})
	r.noteFindings("sast", dashapi.BoxStepRaw{Ran: true, Findings: []dashapi.BoxFinding{{Path: "lib/db.py"}}})
	r.noteFindings("secrets", dashapi.BoxStepRaw{Ran: true, Findings: []dashapi.BoxFinding{{Path: "app.py"}}})
	r.noteFindings("sca", dashapi.BoxStepRaw{Ran: false, Findings: []dashapi.BoxFinding{{Path: "README.md"}}})
	if !r.flagged["lib/db.py"] || !r.flagged["app.py"] || r.flagged["README.md"] || !r.withheld["app.py"] || r.withheld["lib/db.py"] {
		t.Fatalf("flagged %v withheld %v", r.flagged, r.withheld)
	}
	prep, err := r.prepareReview(context.Background(), reviewChoice(t, "nvidia:nvidia/x"))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range prep.seen {
		if s.Path == "app.py" {
			t.Errorf("a file the secrets step flagged was sent: %+v", prep.seen)
		}
	}
	if len(prep.seen) == 0 || prep.seen[0].Path != "lib/db.py" || prep.skipped[secassess.SkipWithheld] < 1 {
		t.Fatalf("seen %+v skipped %v", prep.seen, prep.skipped)
	}
}

// The review script posts to llmwire's chat route under each provider's API prefix, and
// the table has a route for every provider.
func TestBoxReviewRouteIsLLMWiresChatPath(t *testing.T) {
	want := map[string]string{
		"nvidia": "/v1" + llmwire.ChatPath, "mistral": "/v1" + llmwire.ChatPath, "openai": "/v1" + llmwire.ChatPath,
		"openrouter": "/api/v1" + llmwire.ChatPath, "zen": "/zen/v1" + llmwire.ChatPath, "zen-free": "/zen/v1" + llmwire.ChatPath,
	}
	for _, p := range secassess.BoxReviewProviders() {
		if got := boxReviewRoute(p); got != want[p.ID] {
			t.Errorf("%s: route %q, want %q", p.ID, got, want[p.ID])
		}
		if !p.Free {
			if script, ok := secassess.BoxReviewScript(p.Host, boxReviewRoute(p), p.Secret, e2ePlaceholder); !ok || !strings.Contains(script, "https://"+p.Host+want[p.ID]) {
				t.Errorf("%s: the script does not post to the route: %v", p.ID, ok)
			}
		}
	}
	if len(want) != len(secassess.BoxReviewProviders()) {
		t.Errorf("a provider has no expected route: %d vs %d", len(want), len(secassess.BoxReviewProviders()))
	}
}

// reviewE2E runs a launch with the review step over the fake node whose review call is
// scripted: answer says what the box's call printed and wrote.
func reviewE2E(t *testing.T, answer func(b *fakeBox, dir string) (out string, code int)) (*boxE2E, e2eStepPlan, e2eRun) {
	t.Helper()
	setup := &e2eSetup{facts: e2eProfileFacts()}
	e := newBoxE2E(t, "box_enabled = true\nbox_steps = [\"secrets\"]\n", e2eSetupRows(setup))
	e.node.script = func(b *fakeBox, argv []string) (string, int, bool) {
		if len(argv) < 5 || argv[0] != "/bin/sh" || !strings.Contains(argv[2], "observer-review") {
			return "", 0, false
		}
		out, code := answer(b, argv[4])
		return out, code, true
	}
	q := "&steps=secrets,review&review_model=" + "openai%3Agpt-5-mini" + "&review_confirm=1"
	p := e.stepPlan(q)
	if !p.OK || !p.Box.ReviewBox {
		t.Fatalf("plan = %+v", p)
	}
	req := secassess.BoxRequest{Steps: []string{"secrets", "review"}, ReviewModel: "openai:gpt-5-mini", ReviewConfirm: true, Consent: true}
	if code, raw := e.launchWith(p.RunID, p.Box.Scope, req); code != http.StatusOK {
		t.Fatalf("launch = %d %s", code, raw)
	}
	return e, p, e.waitEnded(p.RunID)
}

// What the model's host refused becomes a closed reason and the HTTP status, with the
// placeholder the box held; the box is deleted with the others.
func TestBoxAssessmentE2EReviewKeepsWhatTheHostRefusedAsAReason(t *testing.T) {
	for status, reason := range map[int]string{401: "model_key_refused", 403: "model_key_refused", 429: "model_rate_limited", 503: "model_unavailable", 404: "model_bad_request"} {
		_, p, run := reviewE2E(t, func(b *fakeBox, dir string) (string, int) {
			b.files[path.Join(dir, "response.json")] = []byte(`{"error":{"message":"no"}}`)
			return "observer-review http=" + strconv.Itoa(status) + " curl=0\n", 0
		})
		got, why, _ := run.step(t, "review")
		if got == "reviewed" || why != reason {
			t.Errorf("%d: review = %s / %q, want %q", status, got, why, reason)
		}
		if !run.Box.BoxesGone || run.Box.BoxLeftover {
			t.Errorf("%d: box view %+v (run %s)", status, run.Box, p.RunID)
		}
	}
	// A reply that is not a chat-completions document.
	_, _, run := reviewE2E(t, func(b *fakeBox, dir string) (string, int) {
		b.files[path.Join(dir, "response.json")] = []byte("<html>gateway</html>")
		return "observer-review http=200 curl=0\n", 0
	})
	if _, why, _ := run.step(t, "review"); why != "model_unreadable" {
		t.Errorf("an unreadable reply: reason %q", why)
	}
}

// The script itself stops before any request when the box holds no key or a key that is
// not the sandbox's placeholder (exit 126 and 127): the step says so, the real key is
// never sent anywhere and the review box is deleted.
func TestBoxAssessmentE2EReviewStopsWhenTheBoxHoldsARealKeyOrNone(t *testing.T) {
	for code, reason := range map[int]string{126: "key_absent", 127: "key_not_placeholder"} {
		calls := 0
		e, p, run := reviewE2E(t, func(b *fakeBox, dir string) (string, int) {
			calls++
			return "", code
		})
		if _, why, _ := run.step(t, "review"); why != reason {
			t.Errorf("exit %d: reason %q, want %q", code, why, reason)
		}
		if calls != 1 {
			t.Errorf("exit %d: the box ran its script %d times", code, calls)
		}
		boxes := e.node.boxesOf(p.RunID, boxKindReview)
		if len(boxes) != 1 || !boxes[0].deleted || !run.Box.BoxesGone {
			t.Errorf("exit %d: review boxes %d, view %+v", code, len(boxes), run.Box)
		}
	}
}

// A host that refuses the request and echoes the key in its words never has that key kept:
// not in the step, not in the run list, not in report.md.
func TestBoxAssessmentE2EReviewKeepsTheHostsReasonAndNeverTheKeyItEchoed(t *testing.T) {
	// Built in pieces, so no key-shaped literal sits in the source (push protection).
	const tail = "AbCdEfGhIjKlMnOpQr" + "StUvWxYz0123456789abcd"
	const key = "sk-proj-" + tail
	e, p, run := reviewE2E(t, func(b *fakeBox, dir string) (string, int) {
		b.files[path.Join(dir, "response.json")] = []byte(`{"error":{"message":"Incorrect API key provided: ` + key + `. You can find your API key at the usual page.","type":"invalid_request_error"}}`)
		return "observer-review http=401 curl=0\n", 0
	})
	if _, why, _ := run.step(t, "review"); why != "model_key_refused" {
		t.Fatalf("reason %q", why)
	}
	code, list := e.call(http.MethodGet, "/api/security/assessments", nil)
	if code != http.StatusOK || strings.Contains(string(list), key) || strings.Contains(string(list), tail) {
		t.Errorf("the run list keeps the key (status %d)", code)
	}
	report := string(e.runFolderFile(p.RunID, "report"))
	if strings.Contains(report, tail) {
		t.Errorf("report.md keeps the key")
	}
	// The host's own words are kept (so a person can see why), with the key taken out.
	if !strings.Contains(report, "Incorrect API key provided") || !strings.Contains(string(list), "Incorrect API key provided") {
		t.Errorf("the host's reason was not kept: report %v, list %v", strings.Contains(report, "Incorrect API key provided"), strings.Contains(string(list), "Incorrect API key provided"))
	}
}
