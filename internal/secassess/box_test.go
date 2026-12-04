package secassess

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func boxGoodFacts() BoxFacts {
	return BoxFacts{
		Connected: true, ProjectOnDisk: true, SealedOffered: true,
		Engines: map[BoxStep]BoxEngineFact{BoxSAST: {Available: true}, BoxSCA: {Available: true}, BoxIaC: {Available: true}, BoxDAST: {Available: true}},
		Scan:    BoxProfileFact{Exists: true, MemoryMiB: 2048, Network: "none"}, Run: BoxProfileFact{Exists: true, MemoryMiB: 2048, Network: "limited"},
		Fetch:         BoxProfileFact{Exists: true, MemoryMiB: 1024, Network: "limited", Hosts: []string{"github.com", "gitlab.com"}},
		PlanMemoryMiB: 2048, MaxRunMinutes: 60, DailyMinutes: 240, UsedMinutes: 0, ScopeKey: "scope-1",
	}
}

func TestBoxEligibleRules(t *testing.T) {
	run := BoxRequest{RunConfirm: true, Confirm: "scope-1", TestCommand: "make test", AppStart: "python app.py", AppPort: 5000, DASTAccept: true}
	cases := []struct {
		name   string
		mut    func(f *BoxFacts, r *BoxRequest)
		launch bool
		ok     bool
		rule   string
		code   string
	}{
		{"defaults run", func(f *BoxFacts, r *BoxRequest) {}, false, true, "", ""},
		{"not connected", func(f *BoxFacts, r *BoxRequest) { f.Connected = false }, false, false, "B1", BoxRefusalNotConnected},
		{"unknown step", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"nope"} }, false, false, "B2", BoxRefusalBadStep},
		{"project gone", func(f *BoxFacts, r *BoxRequest) { f.ProjectOnDisk = false }, false, false, "B3", BoxRefusalNoProject},
		{"a folder inside the project", func(f *BoxFacts, r *BoxRequest) { r.Subdir = "crates/app" }, false, true, "", ""},
		{"a folder written with dots", func(f *BoxFacts, r *BoxRequest) { r.Subdir = "./crates//app/" }, false, true, "", ""},
		{"a folder that climbs out", func(f *BoxFacts, r *BoxRequest) { r.Subdir = "../elsewhere" }, false, false, "B4", BoxRefusalUpload},
		{"an absolute folder", func(f *BoxFacts, r *BoxRequest) { r.Subdir = "/etc" }, false, false, "B4", BoxRefusalUpload},
		{"a folder that is .git", func(f *BoxFacts, r *BoxRequest) { r.Subdir = "a/.git" }, false, false, "B4", BoxRefusalUpload},
		{"a folder with a repository", func(f *BoxFacts, r *BoxRequest) {
			r.Subdir, r.RepoURL, r.Commit = "crates/app", "https://github.com/a/b", strings.Repeat("a", 40)
		}, false, false, "B3", BoxRefusalBadRepo},
		{"the folder's upload is refused", func(f *BoxFacts, r *BoxRequest) {
			r.Subdir = "crates/app"
			f.ManifestRefused = "The upload rules refused this folder: that is not a folder inside the project"
		}, false, false, "B4", BoxRefusalUpload},
		{"branch is not a commit", func(f *BoxFacts, r *BoxRequest) { r.RepoURL, r.Commit = "https://github.com/a/b", "main" }, false, false, "B3", BoxRefusalBadRepo},
		{"clone not allowed", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://github.com/a/b", strings.Repeat("a", 40)
		}, false, false, "B3", BoxRefusalRepoNotAllowed},
		{"clone allowed but the host is not listed", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://github.com/a/b", strings.Repeat("a", 40)
			f.RemoteCloneAllowed = true
		}, false, false, "B3", BoxRefusalRepoHost},
		{"clone allowed", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://github.com/a/b", strings.Repeat("a", 40)
			f.RemoteCloneAllowed, f.RepoHostListed, f.ProjectOnDisk = true, true, false
		}, false, true, "", ""},
		{"fetch profile missing", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://github.com/a/b", strings.Repeat("a", 40)
			f.RemoteCloneAllowed, f.RepoHostListed, f.Fetch = true, true, BoxProfileFact{}
		}, false, false, "B7", BoxRefusalProfileMissing},
		{"fetch profile does not reach the host", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://git.example.org/a/b", strings.Repeat("a", 40)
			f.RemoteCloneAllowed, f.RepoHostListed = true, true
		}, false, false, "B7", BoxRefusalRepoHost},
		{"repository run may run tests", func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit, r.Steps = "https://gitlab.com/a/b", strings.Repeat("b", 40), []string{"sast", "tests"}
			f.RemoteCloneAllowed, f.RepoHostListed, f.ProjectOnDisk = true, true, false
		}, true, true, "", ""},
		{"upload refused", func(f *BoxFacts, r *BoxRequest) { f.ManifestRefused = "too many files" }, false, false, "B4", BoxRefusalUpload},
		{"run in progress", func(f *BoxFacts, r *BoxRequest) { f.RunInProgress = true }, false, false, "B5", BoxRefusalRunInProgress},
		{"no engine for any step", func(f *BoxFacts, r *BoxRequest) { f.Engines = nil; r.Steps = []string{"sast"} }, false, false, "B6", BoxRefusalNoEngine},
		{"profile missing", func(f *BoxFacts, r *BoxRequest) { f.Scan.Exists = false }, false, false, "B7", BoxRefusalProfileMissing},
		{"memory too small", func(f *BoxFacts, r *BoxRequest) { f.Scan.MemoryMiB = 1024 }, false, false, "B8", BoxRefusalMemory},
		{"plan memory too small", func(f *BoxFacts, r *BoxRequest) { f.PlanMemoryMiB = 1024 }, false, false, "B8", BoxRefusalMemory},
		{"sealed not offered", func(f *BoxFacts, r *BoxRequest) { f.SealedOffered, r.Sealed = false, true }, false, false, "B9", BoxRefusalSealed},
		{"daily cap", func(f *BoxFacts, r *BoxRequest) { f.UsedMinutes = 235 }, false, false, "B10", BoxRefusalDailyCap},
		{"tests need a command", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"tests"}; r.TestCommand = "" }, false, false, "B11", BoxRefusalNeedsInput},
		{"app scan needs a port", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"dast"}; r.AppPort = 80 }, false, false, "B11", BoxRefusalNeedsInput},
		{"app path with a quote", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"dast"}; r.AppPath = "/a'b" }, false, false, "B11", BoxRefusalNeedsInput},
		{"code runs only on a tick", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"tests"}; r.RunConfirm = false }, true, false, "B12", BoxRefusalNeedsConfirm},
		{"app scan needs its own tick", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"dast"}; r.DASTAccept = false }, true, false, "B12", BoxRefusalNeedsConfirm},
		{"stale scope", func(f *BoxFacts, r *BoxRequest) { r.Confirm = "old" }, true, false, "B13", BoxRefusalStaleScope},
		{"tests and app scan with ticks", func(f *BoxFacts, r *BoxRequest) { r.Steps = []string{"sast", "tests", "dast"} }, true, true, "", ""},
	}
	for _, c := range cases {
		f, r := boxGoodFacts(), run
		c.mut(&f, &r)
		g := BoxEligible(f, r, c.launch)
		if g.OK != c.ok || (!c.ok && (g.Rule != c.rule || g.Code != c.code)) {
			t.Errorf("%s: ok=%v rule=%s code=%s reason=%q", c.name, g.OK, g.Rule, g.Code, g.Reason)
		}
		if !g.OK && g.Reason == "" {
			t.Errorf("%s: a refusal with no sentence", c.name)
		}
	}
}

func TestBoxEligibleSkipsAStepWithoutItsProgram(t *testing.T) {
	f := boxGoodFacts()
	f.Engines[BoxDAST] = BoxEngineFact{Available: false, Code: "not_installed", Reason: "nuclei is not installed on this machine."}
	r := BoxRequest{Steps: []string{"sast", "dast"}, AppStart: "python3 app.py", AppPort: 5000, RunConfirm: true, DASTAccept: true}
	g := BoxEligible(f, r, false)
	if !g.OK || containsStep(g.Run, BoxDAST) || len(g.Skipped) != 1 || g.Skipped[0].Step != BoxDAST || g.Skipped[0].Code != "not_installed" {
		t.Fatalf("%+v", g)
	}
	if !g.ScanBox || g.RunBox || g.Minutes != BoxScanMinutes {
		t.Fatalf("%+v", g)
	}
}

// Dependencies and Infrastructure code run in the scan box when their program is
// available on this machine; without it they are skipped with the program's own
// closed reason (never reported as clean), and a plan of nothing else is refused.
func TestBoxEligibleRunsScaAndIacWhenTheirProgramIsThere(t *testing.T) {
	f := boxGoodFacts()
	g := BoxEligible(f, BoxRequest{Steps: []string{"sast", "sca", "iac"}}, false)
	if !g.OK || len(g.Run) != 3 || len(g.Skipped) != 0 || !g.ScanBox || g.RunBox || g.FetchBox {
		t.Fatalf("%+v", g)
	}
	if g.Minutes != BoxScanMinutes {
		t.Errorf("one scan box serves all three steps: %d minutes", g.Minutes)
	}
	f.Engines[BoxSCA] = BoxEngineFact{Available: false, Code: "database_missing", Reason: "The vulnerability data is not installed on this machine."}
	f.Engines[BoxIaC] = BoxEngineFact{Available: false}
	g = BoxEligible(f, BoxRequest{Steps: []string{"sast", "sca", "iac"}}, false)
	if !g.OK || len(g.Run) != 1 || g.Run[0] != BoxSAST || len(g.Skipped) != 2 {
		t.Fatalf("%+v", g)
	}
	if sk := g.Skipped[0]; sk.Step != BoxSCA || sk.Code != "database_missing" || !strings.Contains(sk.Reason, "vulnerability data") {
		t.Errorf("sca skip: %+v", sk)
	}
	if sk := g.Skipped[1]; sk.Step != BoxIaC || sk.Code != BoxRefusalNoEngine || !strings.Contains(sk.Reason, "Trivy is not available") {
		t.Errorf("iac skip: %+v", sk)
	}
	if g := BoxEligible(f, BoxRequest{Steps: []string{"sca"}}, false); g.OK || g.Rule != "B6" || g.Code != "database_missing" {
		t.Errorf("a plan of only a step with no data: %+v", g)
	}
	// Neither is a default step: a launch that names no steps runs the two that
	// need nothing installed beyond Observer's own signed rules.
	if r, _ := BoxNormalize(BoxRequest{}); strings.Contains(strings.Join(r.Steps, ","), "sca") || strings.Contains(strings.Join(r.Steps, ","), "iac") {
		t.Errorf("defaults: %v", r.Steps)
	}
	// Words from a run recorded before these steps ran in a box still read.
	if w := BoxReasonWords(BoxReasonNotInBox); !strings.Contains(w, "does not run in a box") {
		t.Errorf("words: %q", w)
	}
	for _, row := range BoxSteps() {
		if row.Phase == 5 || strings.Contains(row.Words, "does not run in a box") {
			t.Errorf("%s still reads as a step that does not run in a box: %+v", row.ID, row)
		}
	}
}

func TestBoxDefaultsAreTheScanSteps(t *testing.T) {
	r, bad := BoxNormalize(BoxRequest{})
	if bad != "" || strings.Join(r.Steps, ",") != "sast,secrets" {
		t.Fatalf("%v %q", r.Steps, bad)
	}
	for _, s := range BoxSteps() {
		if s.RunsCode() && s.Default {
			t.Fatalf("%s runs the project's code and is on by default", s.ID)
		}
	}
}

func TestBoxRepoURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://github.com/a/b": true, "http://github.com/a/b": false, "https://u:p@github.com/a/b": false,
		"https://github.com/a/b?x=1": false, "https://github.com/../b": false, "https://github.com/": false, "ssh://github.com/a/b": false,
		"https://github.com/a/b\n": true, "https://git hub.com/a/b": false,
	} {
		if _, got := BoxRepoURL(raw); got != ok {
			t.Errorf("%q: %v", raw, got)
		}
	}
}

// The never-clean rule: only a scan that ran, whose engine self-test AND the
// daemon's own sample both came back flagged, may report anything about the
// project; every other case is unknown or not run, and no status is "clean".
func TestBoxJudgeScanNeverClean(t *testing.T) {
	ok := BoxJudgeIn{Ran: true, EngineOutcome: "clean", EngineCanary: true, DaemonCanary: true}
	if st, _ := BoxJudgeScan(ok); st != BoxStatusNoneReported {
		t.Fatalf("a counted scan with nothing reported: %s", st)
	}
	f := ok
	f.EngineOutcome, f.Findings = "findings", 3
	if st, _ := BoxJudgeScan(f); st != BoxStatusFound {
		t.Fatalf("%s", st)
	}
	for name, mut := range map[string]func(*BoxJudgeIn){
		"daemon sample missing": func(i *BoxJudgeIn) { i.DaemonCanary = false },
		"engine self-test gone": func(i *BoxJudgeIn) { i.EngineCanary = false },
		"engine failed":         func(i *BoxJudgeIn) { i.EngineOutcome = "failed" },
		"engine unknown":        func(i *BoxJudgeIn) { i.EngineOutcome = "unknown" },
		"engine said nothing":   func(i *BoxJudgeIn) { i.EngineOutcome = "" },
		"not scanned":           func(i *BoxJudgeIn) { i.EngineOutcome = "not_scanned" },
		"did not run":           func(i *BoxJudgeIn) { i.Ran = false },
	} {
		for _, n := range []int{0, 5} {
			in := ok
			in.Findings = n
			mut(&in)
			st, reason := BoxJudgeScan(in)
			if st == BoxStatusNoneReported || st == BoxStatusFound || st == BoxStatusObserved {
				t.Errorf("%s (%d findings): counted as %s", name, n, st)
			}
			if reason == "" {
				t.Errorf("%s: no reason", name)
			}
		}
	}
	// Each cause keeps its own closed reason, so a report says which one it was.
	for name, c := range map[string]struct {
		mut  func(*BoxJudgeIn)
		want string
	}{
		"engine failed":       {func(i *BoxJudgeIn) { i.EngineOutcome = "failed" }, "engine_failed"},
		"engine unknown":      {func(i *BoxJudgeIn) { i.EngineOutcome = "unknown" }, "engine_unknown"},
		"engine self-test":    {func(i *BoxJudgeIn) { i.EngineCanary = false }, "engine_canary_missing"},
		"daemon sample":       {func(i *BoxJudgeIn) { i.DaemonCanary = false }, "daemon_canary_missing"},
		"engine said nothing": {func(i *BoxJudgeIn) { i.EngineOutcome = "" }, "engine_unknown"},
	} {
		in := ok
		c.mut(&in)
		if st, reason := BoxJudgeScan(in); st != BoxStatusUnknown || reason != c.want {
			t.Errorf("%s: got %s/%s, want unknown/%s", name, st, reason, c.want)
		}
	}
}

func TestBoxCanary(t *testing.T) {
	c, ok := BoxCanaryFor(BoxSAST, "0123456789abcdef")
	if !ok || !strings.HasPrefix(c.File, "observer-canary-0123456789abcdef/") {
		t.Fatalf("%+v", c)
	}
	if _, ok := BoxCanaryFor(BoxSAST, "../../etc"); ok {
		t.Fatal("a nonce with a path in it was accepted")
	}
	if _, ok := BoxCanaryFor(BoxSecrets, "0123456789abcdef"); ok {
		t.Fatal("secrets have no box sample")
	}
	fs := []BoxFinding{{Path: "a.py", RuleID: "x", Line: 1}, {Path: c.File, RuleID: "python.eval-request-input", Line: 5}}
	if !c.Flagged(fs) {
		t.Fatal("the sample's own finding was not seen")
	}
	if c.Flagged([]BoxFinding{{Path: c.File, RuleID: "other"}, {Path: "a.py", RuleID: "python.eval-request-input"}}) {
		t.Fatal("a finding in another file, or another rule, flagged the sample")
	}
	kept, n := c.Strip(fs)
	if n != 1 || len(kept) != 1 || kept[0].Path != "a.py" {
		t.Fatalf("%+v %d", kept, n)
	}
}

func sampleDoc() BoxDoc {
	return BoxDoc{
		RunID: "r1", Project: "demo | `x`\nnew", Source: "folder", Files: 12, Bytes: 4096, Excluded: 2,
		Started: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), BoxesDeleted: true,
		Steps: []BoxStepResult{
			{Step: BoxSAST, Status: BoxStatusFound, Engine: "Opengrep", Version: "1.30.1", Findings: []BoxFinding{{Step: BoxSAST, Engine: "Opengrep", RuleID: "python.eval-request-input", Level: "error", Path: "app.py", Line: 7, Message: "eval of request input | `bad`\nsecond line", CWE: []string{"CWE-95"}}}, Ignored: 0},
			{Step: BoxSCA, Status: BoxStatusNoneReported, Engine: "osv-scanner"},
			{Step: BoxIaC, Status: BoxStatusUnknown, Reason: "daemon_canary_missing", Ignored: 4},
			{Step: BoxSecrets, Status: BoxStatusNotRun, Reason: "cancelled"},
			{Step: BoxTests, Status: BoxStatusObserved, HasExit: true, Exit: 0, Seconds: 3, Evidence: []string{"ok  all tests passed ```", "second\x00line"}},
		},
		Witness: []BoxWitness{{Box: "scan", Read: true, Isolation: "hw_vm", Network: "none", Refused: 0, Described: "Vault"}},
	}
}

func TestBoxReportSaysWhatItDoesNotShow(t *testing.T) {
	md := BoxReportMarkdown(sampleDoc(), nil)
	for _, want := range []string{"no findings reported", "What this does not show", "evidence from code that could have lied", "unknown: Observer's own sample", "not run: the run was stopped", "were not used"} {
		if !strings.Contains(md, want) {
			t.Errorf("the report lacks %q:\n%s", want, md)
		}
	}
	lower := strings.ToLower(md)
	for _, bad := range []string{" clean", "is safe", "no vulnerabilit", "secure"} {
		if strings.Contains(lower, bad) {
			t.Errorf("the report says %q", bad)
		}
	}
}

func TestBoxReportHostileTextStaysInItsCell(t *testing.T) {
	md := BoxReportMarkdown(sampleDoc(), nil)
	for _, line := range strings.Split(md, "\n") {
		if strings.HasPrefix(line, "| ") && strings.Count(line, "|") != 4 {
			t.Errorf("a table row broke: %q", line)
		}
	}
	if strings.Contains(md, "\x00") {
		t.Error("a control character reached the report")
	}
	if i := strings.Index(md, "```text"); i >= 0 {
		body := md[i+len("```text") : strings.Index(md[i+7:], "```")+i+7]
		if strings.Contains(body, "```") {
			t.Error("a fence closed early")
		}
	}
}

func TestBoxReportRedactsBoxText(t *testing.T) {
	md := BoxReportMarkdown(sampleDoc(), func(s string) string { return strings.ReplaceAll(s, "eval", "[redacted]") })
	if strings.Contains(md, "eval of") {
		t.Error("box text was not redacted")
	}
}

func TestBoxSARIFKeepsOnlyCountedFindingsAndPrepares(t *testing.T) {
	doc := sampleDoc()
	// A step that did not count never contributes, even with findings left in it.
	doc.Steps[2].Findings = []BoxFinding{{Step: BoxIaC, RuleID: "DS002", Level: "warning", Path: "Dockerfile", Line: 1}}
	data, n := BoxSARIF(doc.Steps)
	if n != 1 {
		t.Fatalf("kept %d", n)
	}
	var log map[string]any
	if json.Unmarshal(data, &log) != nil {
		t.Fatal("not JSON")
	}
	p, err := PrepareSARIF(data, BoxAssessment, "3fa9c2d17b0e4a56")
	if err != nil || p.Kept != 1 || len(p.Refused) != 0 {
		t.Fatalf("%v %+v", err, p)
	}
	if !strings.Contains(string(p.Data), "assess.box.3fa9c2d17b0e4a56.python.eval-request-input") {
		t.Fatalf("rule id not prefixed: %s", p.Data)
	}
	if _, n := BoxSARIF([]BoxStepResult{{Step: BoxSAST, Status: BoxStatusNoneReported}}); n != 0 {
		t.Fatal("a step with nothing wrote findings")
	}
}

func TestBoxKindRow(t *testing.T) {
	k, ok := KindByID(string(BoxAssessment))
	if !ok || !k.Launchable || !k.Box() || !k.DaemonRun() || k.Runner() || k.SARIFSource != SARIFDaemonFile || !k.HasSARIF() {
		t.Fatalf("%+v", k)
	}
	if _, err := BuildPrompt(PromptInput{Kind: BoxAssessment, RunID: "3fa9c2d17b0e4a56"}); err == nil {
		t.Fatal("the box kind has no prompt")
	}
}

func TestBoxProfileOffers(t *testing.T) {
	offers := BoxProfileOffers()
	if len(offers) != 3 || offers[0].Name != BoxProfileScan || offers[0].Network != "none" || len(offers[0].Packages) != 0 || len(offers[0].Allow) != 0 {
		t.Fatalf("%+v", offers[0])
	}
	if offers[1].Network != "limited" || len(offers[1].Allow) == 0 {
		t.Fatalf("%+v", offers[1])
	}
}

func TestBoxProfileOffersAreMinimal(t *testing.T) {
	got := map[string]BoxProfileSpec{}
	for _, o := range BoxProfileOffers() {
		got[o.Name] = o
	}
	if len(got) != 3 {
		t.Fatalf("offers: %+v", got)
	}
	if s := got[BoxProfileScan]; s.Network != "none" || len(s.Allow) != 0 || len(s.Packages) != 0 {
		t.Errorf("the scan profile is not network-less and package-less: %+v", s)
	}
	f := got[BoxProfileFetch]
	if f.Network != "limited" || len(f.Packages) != 0 || strings.Join(f.Allow, ",") != strings.Join(BoxGitHosts, ",") {
		t.Errorf("the fetch profile reaches more than the git hosts: %+v", f)
	}
	for _, o := range got {
		if o.TimeoutSeconds <= 0 || o.CPU == "" || o.Memory == "" {
			t.Errorf("%s has no limits: %+v", o.Name, o)
		}
	}
}

func TestBoxRepoHost(t *testing.T) {
	for raw, want := range map[string]string{"https://GitHub.com/a/b": "github.com", "http://github.com/a/b": "", "https://u@github.com/a/b": "", "": ""} {
		if got := BoxRepoHost(raw); got != want {
			t.Errorf("%q: %q", raw, got)
		}
	}
}

func TestBoxRefusesAProfileThatLinksASecret(t *testing.T) {
	for _, which := range []string{"scan", "run"} {
		f := boxGoodFacts()
		r := BoxRequest{Steps: []string{"sast", "tests"}, TestCommand: "make test"}
		if which == "scan" {
			f.Scan.Secrets = 1
		} else {
			f.Run.Secrets = 2
		}
		g := BoxEligible(f, r, false)
		if g.OK || g.Rule != "B7" || g.Code != BoxRefusalProfileSecrets || g.Reason == "" {
			t.Errorf("%s: %+v", which, g)
		}
	}
	// A profile that is not used by the plan does not matter.
	f := boxGoodFacts()
	f.Run.Secrets = 3
	if g := BoxEligible(f, BoxRequest{}, false); !g.OK {
		t.Errorf("a scan-only plan was refused for the run profile's secrets: %+v", g)
	}
}

// No sentence Observer builds for the box assessment reads as a clearance: the
// shared list of words and phrases (testdata/clearance_words.json) is screened over
// the step words, every closed reason, the status words, the limits, the refusals
// the rules give and the report itself (the project's own text, which Observer does
// not write, is left out).
func TestBoxWordsAreNotAClearance(t *testing.T) {
	banned := rdBannedPattern(t)
	check := func(where, s string) {
		t.Helper()
		if m := banned.FindString(s); m != "" {
			t.Errorf("%s says %q: %s", where, m, s)
		}
	}
	for _, s := range BoxSteps() {
		check("step "+string(s.ID), s.Title+" "+s.Words)
	}
	for _, code := range []string{
		"engine_canary_missing", "daemon_canary_missing", "engine_failed", "engine_unknown", "not_installed", BoxRefusalNoEngine, "driver_unverified",
		"database_missing", "output_missing", "timeout", "budget_exceeded", "cancelled", "daemon_stopped", "box_failed", "upload_failed", "not_selected",
		BoxRefusalStepUnavailable, BoxReasonNotInBox, "fetch_failed", "no_findings_file", "app_not_ready", "scan_incomplete", "not_run",
		BoxReasonPartial, "self_test_failed", "no_self_test_for_ecosystem",
	} {
		check("reason "+code, BoxReasonWords(code))
	}
	for _, st := range []BoxStatus{BoxStatusFound, BoxStatusNoneReported, BoxStatusUnknown, BoxStatusNotRun, BoxStatusObserved} {
		check("status "+string(st), BoxStatusWords(BoxStepResult{Status: st, Reason: "engine_failed"}))
	}
	for _, l := range append(append([]string{}, BoxScanLimits...), BoxObservedLimits...) {
		check("limit", l)
	}
	if k, ok := KindByID(string(BoxAssessment)); ok {
		for _, l := range k.Boundary {
			check("boundary", l)
		}
		check("kind", k.Title+" "+k.Summary+" "+k.Note)
	} else {
		t.Error("no box kind")
	}
	good := boxGoodFacts()
	for name, mut := range map[string]func(*BoxFacts, *BoxRequest){
		"not connected": func(f *BoxFacts, r *BoxRequest) { f.Connected = false },
		"no project":    func(f *BoxFacts, r *BoxRequest) { f.ProjectOnDisk = false },
		"bad repo":      func(f *BoxFacts, r *BoxRequest) { r.RepoURL, r.Commit = "https://github.com/a/b", "main" },
		"clone off": func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit = "https://github.com/a/b", strings.Repeat("a", 40)
		},
		"host not listed": func(f *BoxFacts, r *BoxRequest) {
			r.RepoURL, r.Commit, f.RemoteCloneAllowed = "https://github.com/a/b", strings.Repeat("a", 40), true
		},
		"profile secret": func(f *BoxFacts, r *BoxRequest) { f.Scan.Secrets = 1 },
		"nothing runs": func(f *BoxFacts, r *BoxRequest) {
			f.Engines[BoxSCA] = BoxEngineFact{Code: "database_missing", Reason: "The vulnerability data is not installed on this machine."}
			r.Steps = []string{"sca"}
		},
		"memory":         func(f *BoxFacts, r *BoxRequest) { f.Scan.MemoryMiB = 512 },
	} {
		f, r := good, BoxRequest{}
		mut(&f, &r)
		if g := BoxEligible(f, r, false); !g.OK {
			check("refusal "+name, g.Reason)
		} else {
			t.Errorf("%s was not refused", name)
		}
	}
	d := sampleDoc()
	for i := range d.Steps {
		d.Steps[i].Evidence = nil
		for j := range d.Steps[i].Findings {
			d.Steps[i].Findings[j].Message = "a finding"
		}
	}
	d.Source, d.Repo, d.Commit = "repository", "https://github.com/a/b", strings.Repeat("a", 40)
	d.Witness = append(d.Witness, BoxWitness{Box: "fetch", Read: true, Isolation: "hw_vm", Network: "limited"})
	check("report", BoxReportMarkdown(d, nil))
}

func TestBoxCleanSubdir(t *testing.T) {
	for in, want := range map[string]string{
		"": "", ".": "", "./": "", "  ": "", "app": "app", "./app/": "app", "a//b/./c": "a/b/c", `a\b`: "a/b", " crates/app ": "crates/app",
	} {
		if got, ok := BoxCleanSubdir(in); !ok || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"..", "../x", "a/../b", "a/..", "/abs", "a/.git", ".git", "a\x00b", "a\nb", strings.Repeat("a/", 200)} {
		if got, ok := BoxCleanSubdir(in); ok {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
	req, _ := BoxNormalize(BoxRequest{Steps: []string{"secrets"}, Subdir: " ./crates//app/ "})
	if req.Subdir != "crates/app" {
		t.Errorf("normalized to %q", req.Subdir)
	}
}
