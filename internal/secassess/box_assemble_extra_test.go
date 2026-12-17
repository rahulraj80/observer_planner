package secassess

import (
	"strings"
	"testing"
)

// These cases pin the assemble step's trust rules one by one: a finding that cites a
// place the files do not have, a hostile finding, evidence that is redacted and bounded,
// the secrets step with no sample in a box, an unknown step, the dependency step's
// partial coverage and the infrastructure sample's own rule.

func exSast(findings ...BoxFinding) BoxStepRaw {
	return BoxStepRaw{Step: BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "Opengrep", Version: "1.30.1", Findings: findings}
}

func exCanary(t *testing.T, step BoxStep) BoxFinding {
	t.Helper()
	c, ok := BoxCanaryFor(step, testNonce)
	if !ok {
		t.Fatalf("no sample for %s", step)
	}
	return BoxFinding{Path: c.File, RuleID: c.RuleIDs[0], Level: "error", Line: 5}
}

func exReal() BoxFinding {
	return BoxFinding{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 7, Message: "eval of request input", CWE: []string{"CWE-95", "bogus"}}
}

func exOne(t *testing.T, raw BoxStepRaw, in BoxAssembleIn) BoxStepResult {
	t.Helper()
	in.Raw, in.Nonce = []BoxStepRaw{raw}, testNonce
	out := BoxAssemble(in)
	if len(out) != 1 {
		t.Fatalf("%d results", len(out))
	}
	return out[0]
}

// A finding that cites a file the daemon's own copy does not have is refused and counted;
// when every finding was refused the step is unknown, never "nothing found".
func TestBoxAssembleReferenceCheck(t *testing.T) {
	missing := BoxFinding{Path: "nowhere.py", RuleID: "python.eval-request-input", Level: "error", Line: 3}
	check := func(f BoxFinding) bool { return f.Path == "app.py" }
	r := exOne(t, exSast(exReal(), missing, exCanary(t, BoxSAST)), BoxAssembleIn{Check: check})
	if r.Status != BoxStatusFound || len(r.Findings) != 1 || r.Dropped["reference_missing"] != 1 {
		t.Fatalf("%+v", r)
	}
	r = exOne(t, exSast(missing, exCanary(t, BoxSAST)), BoxAssembleIn{Check: check})
	if r.Status != BoxStatusUnknown || r.Reason != "references_refused" {
		t.Fatalf("%+v", r)
	}
}

// What a box returns is hostile input: a path that leaves the project, an absolute or a
// doubled path, a rule with no id and a control character are refused and counted; a kept
// finding has its level, lines and message made safe. A path with a backslash is kept but
// marked, and the report spells it out (this build's choice; the older fork dropped it).
func TestBoxAssembleHostileFindings(t *testing.T) {
	bad := []BoxFinding{
		{Path: "../etc/passwd", RuleID: "r", Level: "error", Line: 1},
		{Path: "/abs/x.py", RuleID: "r", Line: 1},
		{Path: "a//b.py", RuleID: "r", Line: 1},
		{Path: "ok.py", RuleID: "", Line: 1},
		{Path: "ok\x00.py", RuleID: "r", Line: 1},
	}
	good := BoxFinding{Path: "ok.py", RuleID: "r.id", Level: "CRITICAL", Line: -4, EndLine: 2, Message: "a\x00b\n`c`"}
	r := exOne(t, exSast(append(bad, good, exCanary(t, BoxSAST))...), BoxAssembleIn{})
	if r.Status != BoxStatusFound || len(r.Findings) != 1 || r.Dropped["malformed"] != len(bad) {
		t.Fatalf("%+v", r)
	}
	f := r.Findings[0]
	if f.Level != "warning" || f.Line != 0 || f.EndLine != 0 || strings.ContainsAny(f.Message, "\x00\n") {
		t.Errorf("%+v", f)
	}
	odd := exOne(t, exSast(BoxFinding{Path: "a\\b.py", RuleID: "r", Line: 1}, exCanary(t, BoxSAST)), BoxAssembleIn{})
	if odd.Status != BoxStatusFound || len(odd.Findings) != 1 || !odd.Findings[0].SuspiciousPath || odd.SuspiciousPaths != 1 {
		t.Errorf("a path with a backslash was not kept and marked: %+v", odd)
	}
}

// What the project's own code printed is evidence: redacted line by line, bounded in
// lines and in each line's length, and a finding of an observed step never reaches the
// SARIF file.
func TestBoxAssembleRedactsAndCapsEvidence(t *testing.T) {
	var ev []string
	for i := 0; i < 100; i++ {
		ev = append(ev, "line SECRET-"+strings.Repeat("x", 500))
	}
	raw := BoxStepRaw{Step: BoxTests, Ran: true, Exit: 1, HasExit: true, Evidence: ev, Findings: []BoxFinding{{Path: "a.py", RuleID: "t", Level: "error"}}}
	r := exOne(t, raw, BoxAssembleIn{Redact: func(s string) string { return strings.ReplaceAll(s, "SECRET", "[redacted]") }})
	if r.Status != BoxStatusObserved || !r.HasExit || r.Exit != 1 || len(r.Evidence) != BoxMaxEvidenceLines {
		t.Fatalf("%+v", r)
	}
	for _, l := range r.Evidence {
		if strings.Contains(l, "SECRET") || len(l) > BoxMaxEvidenceLine+4 {
			t.Fatalf("%q", l)
		}
	}
	if _, n, _ := BoxSARIF([]BoxStepResult{r}, nil); n != 0 {
		t.Fatal("an observed step reached the SARIF")
	}
	if r := exOne(t, BoxStepRaw{Step: BoxTests, Ran: false, NotRunReason: "cancelled"}, BoxAssembleIn{}); r.Status != BoxStatusNotRun {
		t.Fatalf("%+v", r)
	}
}

// The secrets step runs on this machine, so it has no sample in a box: it counts on its own
// self-test alone, and without it the step is unknown.
func TestBoxAssembleSecretsStepHasNoBoxSample(t *testing.T) {
	raw := BoxStepRaw{Step: BoxSecrets, Ran: true, EngineOutcome: "clean", EngineCanary: true}
	r := exOne(t, raw, BoxAssembleIn{})
	if r.Status != BoxStatusNoneReported || r.DaemonCanary != BoxCanaryNA {
		t.Fatalf("%+v", r)
	}
	raw.EngineCanary = false
	if r := exOne(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown {
		t.Fatalf("%+v", r)
	}
}

// A step this build's table does not know is reported as not run, never as a result.
func TestBoxAssembleUnknownStepIsNotRun(t *testing.T) {
	out := BoxAssemble(BoxAssembleIn{Raw: []BoxStepRaw{{Step: "nope", Ran: true}}, Nonce: testNonce})
	if len(out) != 1 || out[0].Status != BoxStatusNotRun {
		t.Fatalf("%+v", out)
	}
}

func exScaRaw(reason string, fs ...BoxFinding) BoxStepRaw {
	return BoxStepRaw{Step: BoxSCA, Ran: true, EngineOutcome: "findings", EngineReason: reason, EngineCanary: true, Engine: "osv-scanner", Version: "2.6.0", Findings: fs}
}

// The dependency step's own sample makes the engine say "findings" even for a clean
// project, so the engine's "partial coverage" must still turn a project with no finding of
// its own into unknown; a finding of its own still counts, with a note that the match was
// partial.
func TestBoxAssembleDependencyPartialCoverageIsNeverClean(t *testing.T) {
	sample := exCanary(t, BoxSCA)
	sample.RuleID = "GHSA-hf6r-cwx9-9x4w"
	real := BoxFinding{Path: "package-lock.json", RuleID: "GHSA-r9p9-mrjm-926w", Level: "error", Line: 0, Message: "Known vulnerability in a npm dependency (GHSA-r9p9-mrjm-926w)."}
	cases := []struct {
		name       string
		raw        BoxStepRaw
		wantStatus BoxStatus
		wantReason string
		wantKept   int
	}{
		{"complete, nothing of its own", exScaRaw("", sample), BoxStatusNoneReported, "", 0},
		{"complete, one finding", exScaRaw("", sample, real), BoxStatusFound, "", 1},
		{"partial, nothing of its own", exScaRaw(BoxReasonPartial, sample), BoxStatusUnknown, BoxReasonPartial, 0},
		{"partial, one finding still counts", exScaRaw(BoxReasonPartial, sample, real), BoxStatusFound, "", 1},
		{"sample missing", exScaRaw("", real), BoxStatusUnknown, "daemon_canary_missing", 0},
	}
	for _, c := range cases {
		r := exOne(t, c.raw, BoxAssembleIn{})
		if r.Status != c.wantStatus || r.Reason != c.wantReason || len(r.Findings) != c.wantKept {
			t.Errorf("%s: got %s/%q with %d findings, want %s/%q with %d", c.name, r.Status, r.Reason, len(r.Findings), c.wantStatus, c.wantReason, c.wantKept)
		}
		for _, f := range r.Findings {
			if strings.HasPrefix(f.Path, "observer-canary-") {
				t.Errorf("%s: the sample's finding reached the result", c.name)
			}
		}
		partialNote := strings.Contains(strings.Join(r.Notes, " "), "could not be matched in full")
		if partialNote != (c.wantStatus == BoxStatusFound && c.raw.EngineReason == BoxReasonPartial) {
			t.Errorf("%s: partial-coverage note present=%v (notes %v)", c.name, partialNote, r.Notes)
		}
	}
}

// The infrastructure sample is flagged by the rule Trivy really reports for it, not by any
// finding in the file; without the sample the step cannot count.
func TestBoxAssembleIaCSampleIsTrivysOwnRule(t *testing.T) {
	c, ok := BoxCanaryFor(BoxIaC, testNonce)
	if !ok {
		t.Fatal("no infrastructure sample")
	}
	if !c.Flagged([]BoxFinding{{Path: c.File, RuleID: "DS-0002"}}) {
		t.Fatal("Trivy's DS-0002 on the sample did not flag it")
	}
	if c.Flagged([]BoxFinding{{Path: c.File, RuleID: "DS-0026"}}) {
		t.Fatal("another rule on the sample flagged it")
	}
	raw := BoxStepRaw{
		Step: BoxIaC, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "Trivy",
		Findings: []BoxFinding{{Path: c.File, RuleID: "DS-0002", Level: "error", Line: 3}},
	}
	if r := exOne(t, raw, BoxAssembleIn{}); r.Status != BoxStatusNoneReported || len(r.Findings) != 0 {
		t.Fatalf("a project with no weak setting of its own: %+v", r)
	}
	raw.Findings = []BoxFinding{{Path: "deploy/Dockerfile", RuleID: "DS-0002", Level: "error", Line: 3}}
	if r := exOne(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown || r.Reason != "daemon_canary_missing" {
		t.Fatalf("without the sample the step cannot count: %+v", r)
	}
}
