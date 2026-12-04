package secassess

import (
	"strings"
	"testing"
)

const testNonce = "0123456789abcdef"

func sastRaw(fs ...BoxFinding) BoxStepRaw {
	return BoxStepRaw{Step: BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Version: "1.30.1", Digest: "D3195B9D8D5AE93179F6AA5F5DAAB", Findings: fs}
}

func canaryFinding(t *testing.T) BoxFinding {
	t.Helper()
	c, ok := BoxCanaryFor(BoxSAST, testNonce)
	if !ok {
		t.Fatal("no canary")
	}
	return BoxFinding{Path: c.File, RuleID: c.RuleIDs[0], Level: "error", Line: 5}
}

func real1() BoxFinding {
	return BoxFinding{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 7, Message: "eval of request input", CWE: []string{"CWE-95", "bogus"}}
}

func one(t *testing.T, raw BoxStepRaw, in BoxAssembleIn) BoxStepResult {
	t.Helper()
	in.Raw, in.Nonce = []BoxStepRaw{raw}, testNonce
	out := BoxAssemble(in)
	if len(out) != 1 {
		t.Fatalf("%d results", len(out))
	}
	return out[0]
}

func TestBoxAssembleCountsAScanWithBothSelfTests(t *testing.T) {
	r := one(t, sastRaw(real1(), canaryFinding(t)), BoxAssembleIn{})
	if r.Status != BoxStatusFound || len(r.Findings) != 1 || r.Findings[0].Path != "app.py" {
		t.Fatalf("%+v", r)
	}
	if r.EngineCanary != BoxCanaryFlagged || r.DaemonCanary != BoxCanaryFlagged {
		t.Errorf("%+v", r)
	}
	if r.Digest != "d3195b9d8d5a" {
		t.Errorf("digest %q", r.Digest)
	}
	if len(r.Findings[0].CWE) != 1 || r.Findings[0].CWE[0] != "CWE-95" {
		t.Errorf("cwe %v", r.Findings[0].CWE)
	}
	// The sample's own finding never reaches a result.
	for _, f := range r.Findings {
		if strings.HasPrefix(f.Path, "observer-canary-") {
			t.Fatal("the sample's finding reached the result")
		}
	}
}

func TestBoxAssembleNoneReportedNeedsBothSelfTests(t *testing.T) {
	raw := sastRaw(canaryFinding(t))
	raw.EngineOutcome = "clean"
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusNoneReported || len(r.Findings) != 0 {
		t.Fatalf("%+v", r)
	}
}

// Mutation check of the never-clean rule: each self-test, taken away alone, turns
// the step to unknown and drops its findings; no output is never a clean step.
func TestBoxAssembleNeverCleanFromABox(t *testing.T) {
	// the daemon's sample missing
	if r := one(t, sastRaw(real1()), BoxAssembleIn{}); r.Status != BoxStatusUnknown || r.Reason != "daemon_canary_missing" || r.Ignored != 1 || len(r.Findings) != 0 || r.DaemonCanary != BoxCanaryMissing {
		t.Fatalf("no sample: %+v", r)
	}
	// the engine's own self-test missing
	raw := sastRaw(real1(), canaryFinding(t))
	raw.EngineCanary = false
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown || r.Reason != "engine_canary_missing" || len(r.Findings) != 0 {
		t.Fatalf("no engine self-test: %+v", r)
	}
	// the sample's place right, its rule wrong (a scanner told to skip the rule)
	wrong := canaryFinding(t)
	wrong.RuleID = "python.something-else"
	if r := one(t, sastRaw(wrong), BoxAssembleIn{}); r.Status != BoxStatusUnknown {
		t.Fatalf("wrong rule: %+v", r)
	}
	// the sample found in another file (a box that echoes a path it was told)
	moved := canaryFinding(t)
	moved.Path = "app.py"
	if r := one(t, sastRaw(moved), BoxAssembleIn{}); r.Status != BoxStatusUnknown {
		t.Fatalf("moved: %+v", r)
	}
	// nothing came back
	raw = BoxStepRaw{Step: BoxSAST, Ran: false, NotRunReason: "output_missing"}
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusNotRun || r.Reason != "output_missing" {
		t.Fatalf("no output: %+v", r)
	}
	// ran, said nothing, both self-tests absent
	raw = BoxStepRaw{Step: BoxSAST, Ran: true}
	if r := one(t, raw, BoxAssembleIn{}); r.Status == BoxStatusNoneReported || r.Status == BoxStatusFound {
		t.Fatalf("empty output counted: %+v", r)
	}
	// a nonce the box did not see: a stale sample from another run does not count
	other, _ := BoxCanaryFor(BoxSAST, "fedcba9876543210")
	raw = sastRaw(BoxFinding{Path: other.File, RuleID: other.RuleIDs[0], Level: "error", Line: 5})
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown {
		t.Fatalf("another run's sample counted: %+v", r)
	}
}

func TestBoxAssembleReferenceCheck(t *testing.T) {
	missing := BoxFinding{Path: "nowhere.py", RuleID: "python.eval-request-input", Level: "error", Line: 3}
	check := func(f BoxFinding) bool { return f.Path == "app.py" }
	r := one(t, sastRaw(real1(), missing, canaryFinding(t)), BoxAssembleIn{Check: check})
	if r.Status != BoxStatusFound || len(r.Findings) != 1 || r.Dropped["reference_missing"] != 1 {
		t.Fatalf("%+v", r)
	}
	// Everything cited a place the files do not have: unknown, never "nothing found".
	r = one(t, sastRaw(missing, canaryFinding(t)), BoxAssembleIn{Check: check})
	if r.Status != BoxStatusUnknown || r.Reason != "references_refused" {
		t.Fatalf("%+v", r)
	}
}

func TestBoxAssembleHostileFindings(t *testing.T) {
	bad := []BoxFinding{
		{Path: "../etc/passwd", RuleID: "r", Level: "error", Line: 1},
		{Path: "/abs/x.py", RuleID: "r", Line: 1},
		{Path: "a\\b.py", RuleID: "r", Line: 1},
		{Path: "a//b.py", RuleID: "r", Line: 1},
		{Path: "ok.py", RuleID: "", Line: 1},
		{Path: "ok\x00.py", RuleID: "r", Line: 1},
	}
	good := BoxFinding{Path: "ok.py", RuleID: "r.id", Level: "CRITICAL", Line: -4, EndLine: 2, Message: "a\x00b\n`c`"}
	r := one(t, sastRaw(append(bad, good, canaryFinding(t))...), BoxAssembleIn{})
	if r.Status != BoxStatusFound || len(r.Findings) != 1 || r.Dropped["malformed"] != len(bad) {
		t.Fatalf("%+v", r)
	}
	f := r.Findings[0]
	if f.Level != "warning" || f.Line != 0 || f.EndLine != 0 || strings.ContainsAny(f.Message, "\x00\n") {
		t.Errorf("%+v", f)
	}
}

func TestBoxAssembleRedactsAndCapsEvidence(t *testing.T) {
	var ev []string
	for i := 0; i < 100; i++ {
		ev = append(ev, "line SECRET-"+strings.Repeat("x", 500))
	}
	raw := BoxStepRaw{Step: BoxTests, Ran: true, Exit: 1, HasExit: true, Evidence: ev, Findings: []BoxFinding{{Path: "a.py", RuleID: "t", Level: "error"}}}
	r := one(t, raw, BoxAssembleIn{Redact: func(s string) string { return strings.ReplaceAll(s, "SECRET", "[redacted]") }})
	if r.Status != BoxStatusObserved || !r.HasExit || r.Exit != 1 || len(r.Evidence) != BoxMaxEvidenceLines {
		t.Fatalf("%+v", r)
	}
	for _, l := range r.Evidence {
		if strings.Contains(l, "SECRET") || len(l) > BoxMaxEvidenceLine+4 {
			t.Fatalf("%q", l)
		}
	}
	// An observed step never makes a scan's finding: its findings are kept as
	// evidence only, and the SARIF takes none.
	if _, n := BoxSARIF([]BoxStepResult{r}); n != 0 {
		t.Fatal("an observed step reached the SARIF")
	}
	if r := one(t, BoxStepRaw{Step: BoxTests, Ran: false, NotRunReason: "cancelled"}, BoxAssembleIn{}); r.Status != BoxStatusNotRun {
		t.Fatalf("%+v", r)
	}
}

func TestBoxAssembleSecretsStepHasNoBoxSample(t *testing.T) {
	raw := BoxStepRaw{Step: BoxSecrets, Ran: true, EngineOutcome: "clean", EngineCanary: true}
	r := one(t, raw, BoxAssembleIn{})
	if r.Status != BoxStatusNoneReported || r.DaemonCanary != BoxCanaryNA {
		t.Fatalf("%+v", r)
	}
	raw.EngineCanary = false
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown {
		t.Fatalf("%+v", r)
	}
}

func TestBoxAssembleUnknownStepIsNotRun(t *testing.T) {
	out := BoxAssemble(BoxAssembleIn{Raw: []BoxStepRaw{{Step: "nope", Ran: true}}, Nonce: testNonce})
	if len(out) != 1 || out[0].Status != BoxStatusNotRun {
		t.Fatalf("%+v", out)
	}
}

// scaRaw is a dependency step as the cmd layer returns it: the engine's outcome is
// "findings" whenever the daemon's own sample (a known-vulnerable package) came
// back, so a project with nothing wrong still reads as findings until the sample
// is taken out.
func scaRaw(reason string, fs ...BoxFinding) BoxStepRaw {
	return BoxStepRaw{Step: BoxSCA, Ran: true, EngineOutcome: "findings", EngineReason: reason, EngineCanary: true, Engine: "osv-scanner", Version: "2.6.0", Findings: fs}
}

func scaCanary(t *testing.T) BoxFinding {
	t.Helper()
	c, ok := BoxCanaryFor(BoxSCA, testNonce)
	if !ok {
		t.Fatal("no dependency sample")
	}
	return BoxFinding{Path: c.File, RuleID: "GHSA-hf6r-cwx9-9x4w", Level: "error", Line: 1}
}

// TestBoxAssembleDependencyPartialCoverageIsNeverClean: the sample makes the engine
// say "findings" even for a clean project, so the engine's own "partial coverage"
// must still turn a project with no finding of its own into unknown. Only the sample
// and a partial run is the false clean this guards against.
func TestBoxAssembleDependencyPartialCoverageIsNeverClean(t *testing.T) {
	real := BoxFinding{Path: "package-lock.json", RuleID: "GHSA-r9p9-mrjm-926w", Level: "error", Line: 0, Message: "Known vulnerability in a npm dependency (GHSA-r9p9-mrjm-926w)."}
	cases := []struct {
		name       string
		raw        BoxStepRaw
		wantStatus BoxStatus
		wantReason string
		wantKept   int
	}{
		{"complete, nothing of its own", scaRaw("", scaCanary(t)), BoxStatusNoneReported, "", 0},
		{"complete, one finding", scaRaw("", scaCanary(t), real), BoxStatusFound, "", 1},
		{"partial, nothing of its own", scaRaw(BoxReasonPartial, scaCanary(t)), BoxStatusUnknown, BoxReasonPartial, 0},
		{"partial, one finding still counts", scaRaw(BoxReasonPartial, scaCanary(t), real), BoxStatusFound, "", 1},
		{"sample missing", scaRaw("", real), BoxStatusUnknown, "daemon_canary_missing", 0},
	}
	for _, c := range cases {
		r := one(t, c.raw, BoxAssembleIn{})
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

// TestBoxAssembleIaCSampleIsTrivysOwnRule: the infrastructure sample is flagged by the
// rule Trivy really reports for it (DS-0002 in v0.75.0, found by running the pinned
// program on the sample), not by any finding in the file.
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
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusNoneReported || len(r.Findings) != 0 {
		t.Fatalf("a project with no weak setting of its own: %+v", r)
	}
	raw.Findings = []BoxFinding{{Path: "deploy/Dockerfile", RuleID: "DS-0002", Level: "error", Line: 3}}
	if r := one(t, raw, BoxAssembleIn{}); r.Status != BoxStatusUnknown || r.Reason != "daemon_canary_missing" {
		t.Fatalf("without the sample the step cannot count: %+v", r)
	}
}
