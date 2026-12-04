package secassess

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// box_report.go is what the daemon makes of what a box returned: the judgement of
// a static scan (BoxJudgeScan: the "never clean" rule), the daemon's own per-run
// canary (BoxCanaryFor), and the two files the run row, the report dialog, the
// Import click and the export menu already read, written by the daemon and never
// by the box: report.md (BoxReportMarkdown) and findings.sarif (BoxSARIF).
//
// Nothing a box said reaches either file unprocessed. A finding is a rule id, a
// level, a place and a sentence from the rule pack's own template; every text is
// cleaned and capped here, the place is checked against the daemon's own copy of
// the files before it gets here (secassesssvc), and a tool's raw output is never
// copied.

// BoxStatus is what a step's result is, in closed words.
type BoxStatus string

// The statuses. There is no "clean" and no "passed": a static scan that found
// nothing says so as none_reported, and the report says what that does not show.
const (
	// BoxStatusFound: the step ran, its self-tests passed, and it reported findings.
	BoxStatusFound BoxStatus = "found"
	// BoxStatusNoneReported: the step ran, its self-tests passed, and it reported
	// nothing.
	BoxStatusNoneReported BoxStatus = "none_reported"
	// BoxStatusUnknown: the step ran but its result cannot be counted (a self-test
	// did not come back, the output was missing or short).
	BoxStatusUnknown BoxStatus = "unknown"
	// BoxStatusNotRun: the step did not run (no program, no profile, an earlier
	// failure, the run was stopped first).
	BoxStatusNotRun BoxStatus = "not_run"
	// BoxStatusObserved: a step that ran the project's code reports what it
	// observed: evidence from code that could have lied.
	BoxStatusObserved BoxStatus = "observed"
)

// BoxCanary is the state of a self-test.
type BoxCanary string

// The self-test states.
const (
	// BoxCanaryFlagged: the planted sample came back flagged.
	BoxCanaryFlagged BoxCanary = "flagged"
	// BoxCanaryMissing: the planted sample did not come back.
	BoxCanaryMissing BoxCanary = "missing"
	// BoxCanaryNA: the step has no such self-test.
	BoxCanaryNA BoxCanary = "na"
)

// BoxFinding is one finding kept from a step.
type BoxFinding struct {
	Step    BoxStep  `json:"step"`
	Engine  string   `json:"engine"`
	RuleID  string   `json:"rule"`
	Level   string   `json:"level"`
	Message string   `json:"message,omitempty"`
	Path    string   `json:"path"`
	Line    int      `json:"line"`
	EndLine int      `json:"end_line,omitempty"`
	CWE     []string `json:"cwe,omitempty"`
}

// BoxStepResult is one step's result as the daemon judged it.
type BoxStepResult struct {
	Step   BoxStep   `json:"step"`
	Status BoxStatus `json:"status"`
	// Reason is a closed code for a status that needs one (BoxReasonWords).
	Reason string `json:"reason,omitempty"`
	// Engine and Version name the program that ran and the version it reported;
	// Digest is the first 12 hex digits of the binary's sha256.
	Engine  string `json:"engine,omitempty"`
	Version string `json:"version,omitempty"`
	Digest  string `json:"digest,omitempty"`
	// EngineCanary and DaemonCanary are the two self-tests of a static scan.
	EngineCanary BoxCanary `json:"engine_canary,omitempty"`
	DaemonCanary BoxCanary `json:"daemon_canary,omitempty"`
	// Findings are the findings kept. Ignored counts findings the box reported
	// that were not used because a self-test did not pass; Dropped counts the
	// ones refused (by closed reason) because they cited a place the uploaded
	// files do not have.
	Findings []BoxFinding   `json:"findings,omitempty"`
	Ignored  int            `json:"ignored,omitempty"`
	Dropped  map[string]int `json:"dropped,omitempty"`
	// Files is how many files the step read (0 when the engine did not say).
	Files int `json:"files,omitempty"`
	// Seconds is the step's time.
	Seconds int `json:"seconds,omitempty"`
	// Exit is the exit status a step that ran a command reports (tests, the app).
	Exit    int  `json:"exit,omitempty"`
	HasExit bool `json:"has_exit,omitempty"`
	// Evidence are the lines of an observed step: cleaned, redacted, capped.
	Evidence []string `json:"evidence,omitempty"`
	// Notes are plain sentences Observer's own code wrote about how the step ran.
	Notes []string `json:"notes,omitempty"`
	// Review is the model's review (the review step only). Its comments are never in
	// Findings: a model's opinion is not a scanner's finding.
	Review *BoxReviewResult `json:"review,omitempty"`
}

// BoxJudgeIn is what the judgement of a static scan reads.
type BoxJudgeIn struct {
	// Ran: the engine was started and returned something.
	Ran bool
	// NotRunReason is the closed code when it was not.
	NotRunReason string
	// EngineOutcome is the existing driver's own coverage outcome ("clean",
	// "findings", "unknown", "not_scanned", "failed") and EngineReason its closed
	// reason.
	EngineOutcome string
	EngineReason  string
	// EngineCanary: the driver's own self-test came back flagged.
	EngineCanary bool
	// DaemonCanary: the daemon's per-run sample, planted after the upload, came
	// back flagged.
	DaemonCanary bool
	// Findings is how many findings the box reported (before the canary's own is
	// taken out).
	Findings int
}

// BoxJudgeScan is the "never clean" rule. A static scan counts only when the
// engine ran to completion and BOTH self-tests came back flagged; anything else
// is unknown or not run, whatever the engine said, and its findings are not used.
// A scan that counts and reports nothing is none_reported.
func BoxJudgeScan(in BoxJudgeIn) (BoxStatus, string) {
	switch {
	case !in.Ran:
		return BoxStatusNotRun, orWordBox(in.NotRunReason, "not_run")
	case in.EngineOutcome == "not_scanned":
		return BoxStatusNotRun, orWordBox(in.EngineReason, "not_scanned")
	case in.EngineOutcome == "failed":
		return BoxStatusUnknown, orWordBox(in.EngineReason, "engine_failed")
	case in.EngineOutcome != "clean" && in.EngineOutcome != "findings":
		return BoxStatusUnknown, orWordBox(in.EngineReason, "engine_unknown")
	case !in.EngineCanary:
		return BoxStatusUnknown, "engine_canary_missing"
	case !in.DaemonCanary:
		return BoxStatusUnknown, "daemon_canary_missing"
	case in.Findings > 0:
		return BoxStatusFound, ""
	case in.EngineOutcome == "findings" && in.EngineReason == BoxReasonPartial:
		// The engine reports findings because of the daemon's own sample, which
		// sits in every dependency or infrastructure scan: with that finding taken
		// out nothing is left, and the engine itself said part of the project was
		// not matched in full. That is not a clean result.
		return BoxStatusUnknown, BoxReasonPartial
	}
	return BoxStatusNoneReported, ""
}

// BoxReasonPartial is the engine's closed reason for a run that matched only part
// of the project (a dependency file it could not read, an ecosystem it held no
// data for): findings in the part it did match still count, a missing finding in
// the rest does not mean none.
const BoxReasonPartial = "partial_coverage"

func orWordBox(v, alt string) string {
	if v == "" {
		return alt
	}
	return v
}

// BoxCanarySpec is the daemon's own planted sample for a step: a file made after
// the upload, named by a random word the project's files cannot have predicted,
// that the step's rules must flag.
type BoxCanarySpec struct {
	// Dir is the project-relative directory the sample lives in and File the
	// project-relative file.
	Dir, File string
	Content   []byte
	// RuleIDs are the rule ids any of which flags the sample.
	RuleIDs []string
}

// BoxCanaryFor returns the sample of a step for a nonce (lowercase hex). The
// second result is false for a step with no per-run sample.
func BoxCanaryFor(step BoxStep, nonce string) (BoxCanarySpec, bool) {
	if len(nonce) < 12 || strings.Trim(nonce, "0123456789abcdef") != "" {
		return BoxCanarySpec{}, false
	}
	dir := "observer-canary-" + nonce
	switch step {
	case BoxSAST:
		return BoxCanarySpec{
			Dir: dir, File: dir + "/probe.py", RuleIDs: []string{"python.eval-request-input"},
			Content: []byte("# Observer's self-test for this run; it is removed from every result.\nfrom flask import request\n\n\ndef probe():\n    return eval(request.args.get(\"expr\"))\n"),
		}, true
	case BoxIaC:
		return BoxCanarySpec{
			Dir: dir, File: dir + "/Dockerfile", RuleIDs: []string{"DS-0002", "DS002", "AVD-DS-0002"},
			Content: []byte("# Observer's self-test for this run; it is removed from every result.\nFROM alpine:3.20\nUSER root\nCMD [\"/bin/true\"]\n"),
		}, true
	case BoxSCA:
		return BoxCanarySpec{
			Dir: dir, File: dir + "/requirements.txt", RuleIDs: []string{"*"},
			Content: []byte("# Observer's self-test for this run; it is removed from every result.\ndjango==1.2\n"),
		}, true
	}
	return BoxCanarySpec{}, false
}

// Flagged says the sample came back: a finding in its file from one of its rules
// ("*" matches any rule).
func (c BoxCanarySpec) Flagged(fs []BoxFinding) bool {
	for _, f := range fs {
		if f.Path != c.File {
			continue
		}
		for _, id := range c.RuleIDs {
			if id == "*" || id == f.RuleID {
				return true
			}
		}
	}
	return false
}

// Strip returns the findings that are not about the sample (the sample's own
// findings never reach a result) and how many were removed.
func (c BoxCanarySpec) Strip(fs []BoxFinding) ([]BoxFinding, int) {
	out := make([]BoxFinding, 0, len(fs))
	n := 0
	for _, f := range fs {
		if c.Dir != "" && (f.Path == c.File || strings.HasPrefix(f.Path, c.Dir+"/")) {
			n++
			continue
		}
		out = append(out, f)
	}
	return out, n
}

// BoxWitness is the part of SandHold's own report of a box the run keeps (the
// independent witness: what the node saw from outside the box). Counts and closed
// words only.
type BoxWitness struct {
	// Box is "scan", "run" or "fetch".
	Box string `json:"box"`
	// Isolation and Network are the node's words for what it applied.
	Isolation string `json:"isolation,omitempty"`
	Network   string `json:"network,omitempty"`
	// Refused is how many network connections the node refused; OOM says a
	// process was stopped for memory; Read says the report was read.
	Refused int `json:"refused,omitempty"`
	// Swapped is how many requests the node's egress gateway put a bound secret's real
	// value in for its placeholder: the node's own count, from outside the box, that the
	// review box's key was swapped in on the wire and never held by the box.
	Swapped int  `json:"swapped,omitempty"`
	OOM     bool `json:"oom,omitempty"`
	Read    bool `json:"read"`
	// Described is how the node said the box runs.
	Described string `json:"described,omitempty"`
}

// BoxDoc is what a report is rendered from.
type BoxDoc struct {
	RunID   string
	Project string
	// Source is "folder" or "repository"; Repo and Commit name a repository source.
	Source string
	Repo   string
	Commit string
	// Subdir is the folder inside the project the run used as its root ("" for the whole project).
	Subdir string
	// Files, Bytes and Excluded describe the upload.
	Files    int
	Bytes    int64
	Excluded int
	Sealed   bool
	Steps    []BoxStepResult
	Witness  []BoxWitness
	// Started and Ended bound the run; StopWhy is "" for a run that finished,
	// "cancelled", "daemon_stopped" or "box_failed".
	Started, Ended time.Time
	StopWhy        string
	Interrupted    bool
	// BoxesDeleted says every box the run made is confirmed gone.
	BoxesDeleted bool
	// ShowUSD says the developer's cost display showed dollars when the run was
	// launched (T-204): the model review's cost sentence carries a dollar figure only
	// then, and never under the token display.
	ShowUSD bool
	// ExtraHosts are the extra hosts this run's boxes were allowed to reach (box_hosts.go);
	// ExtraHostsOff says the person switched them off (for this run or in Settings).
	ExtraHosts    []BoxExtraHost
	ExtraHostsOff bool
}

// BoxReasonWords is the sentence of a closed reason code.
func BoxReasonWords(code string) string {
	switch code {
	case "":
		return ""
	case "engine_canary_missing":
		return "the program's own self-test did not come back, so its result is not counted"
	case "daemon_canary_missing":
		return "Observer's own sample for this run did not come back flagged, so its result is not counted"
	case "engine_failed":
		return "the program failed"
	case "engine_unknown":
		return "the program ended in a way that cannot be told from a miss"
	case "not_installed", BoxRefusalNoEngine:
		return "the program is not installed on this machine"
	case "driver_unverified":
		return "the program on this machine is not one of the builds Observer pins, so it was not sent to the box"
	case "database_missing":
		return "the vulnerability data this step needs is not installed on this machine (observer security scan db refresh)"
	case BoxReasonPartial:
		return "part of the project's files could not be matched in full (a file the program could not read, or an ecosystem with no data), so no finding in them does not mean none"
	case "self_test_failed", "no_self_test_for_ecosystem":
		return "the program's own self-test for an ecosystem in the project did not come back flagged, so its result is not counted"
	case "output_missing":
		return "the box returned no readable output"
	case "timeout", "budget_exceeded":
		return "it did not finish in time"
	case "cancelled":
		return "the run was stopped before it got here"
	case "daemon_stopped":
		return "the daemon stopped before it got here"
	case "box_failed":
		return "the box could not be made or used"
	case "upload_failed":
		return "the files could not be put in the box"
	case "not_selected":
		return "it was not selected"
	case BoxRefusalStepUnavailable:
		return "it does not apply to this source"
	case BoxReasonNotInBox:
		return "it did not run in a box in the version that made this run"
	case "fetch_failed":
		return "the repository could not be fetched at that commit"
	case "no_findings_file":
		return "the box returned no findings file"
	case "app_not_ready":
		return "the app did not start listening on its port in time, so it was not scanned"
	case "scan_incomplete":
		return "part of the files could not be read in full, so the result is not counted"
	case BoxRefusalHostOff:
		return "it needs a host beyond the strict list (Go modules come from proxy.golang.org and sum.golang.org), and extra hosts were switched off, so the module host was not allowed"
	case BoxRefusalHostMissing:
		return "it needs a host the sandbox profile does not reach (Go modules come from proxy.golang.org and sum.golang.org)"
	case BoxReasonHostNotAllowed:
		return "this Go project's tests fetch modules from proxy.golang.org and sum.golang.org, and this run's box was not allowed to reach them, so the tests were not run"
	}
	if w, ok := boxReviewReasonWords(code); ok {
		return w
	}
	return strings.ReplaceAll(code, "_", " ")
}

// boxReviewReasonWords is the sentence of a closed reason code of the model review
// step; the second result is false for a code that is not one of its own.
func boxReviewReasonWords(code string) (string, bool) {
	switch code {
	case "key_absent":
		return "the review box has no key variable, so its profile does not link the model's secret", true
	case "key_not_placeholder":
		return "the review box held a real key, not the node's placeholder, so nothing was sent", true
	case "model_unreachable":
		return "the model's host could not be reached from the review box", true
	case "model_key_refused":
		return "the model's host refused the key", true
	case "model_rate_limited":
		return "the model's host asked for fewer requests", true
	case "model_bad_request":
		return "the model's host did not accept the request (check the model id)", true
	case "model_unavailable":
		return "the model's host had an error", true
	case "model_unreadable":
		return "the model's answer could not be read", true
	case "model_refused":
		return "the model declined to answer", true
	case "review_no_model":
		return "the review had no model it could use", true
	case "model_empty_answer":
		return "the model answered with nothing to keep", true
	case "review_no_files":
		return "no file qualified for the review", true
	case BoxRefusalReviewProfile:
		return "the review profile is missing on the node", true
	}
	return "", false
}

// BoxStatusWords is the sentence of a status.
func BoxStatusWords(r BoxStepResult) string {
	if r.Review != nil {
		return BoxStatusWordsCount(r.Status, r.Reason, len(r.Review.Comments))
	}
	return BoxStatusWordsCount(r.Status, r.Reason, len(r.Findings))
}

// BoxStatusWordsCount is BoxStatusWords for a step known by its status, reason and
// how many findings it kept (the run record keeps the count, not the findings); for
// the review step the count is its model comments.
func BoxStatusWordsCount(status BoxStatus, reason string, findings int) string {
	switch status {
	case BoxStatusFound:
		return strconv.Itoa(findings) + " reported"
	case BoxStatusNoneReported:
		return "no findings reported"
	case BoxStatusUnknown:
		return "unknown: " + BoxReasonWords(reason)
	case BoxStatusNotRun:
		return "not run: " + BoxReasonWords(reason)
	case BoxStatusObserved:
		return "observed in the box"
	case BoxStatusReviewed:
		return strconv.Itoa(findings) + " model comments (not scanner findings)"
	}
	return string(status)
}

// BoxScanLimits are the sentences every report carries about what a static scan
// does not show.
var BoxScanLimits = []string{
	"No findings reported is not the same as no weakness: a scan finds what its rules and data describe, in the files it was given.",
	"The scanners read the files and never ran them. Anything the project's code does only when it runs is not covered by them.",
	"Every finding is a flag with low confidence. None of them closes, approves or blocks anything by itself.",
}

// BoxObservedLimits are the sentences about code that ran.
var BoxObservedLimits = []string{
	"Tests and an app scan run the project's own code in a box. That code can print what it likes, so what it printed is evidence of what it printed and nothing more.",
}

func boxStepTitle(s BoxStep) string {
	if r, ok := BoxStepByID(string(s)); ok {
		return r.Title
	}
	return string(s)
}

// boxCell keeps a table cell on one line.
func boxCell(s string) string {
	return strings.NewReplacer("|", "/", "\n", " ", "\r", " ").Replace(CleanText(s, 200))
}

// boxFence cleans one line of box text for a code fence: no backtick, no control
// character, capped.
func boxFence(s string) string {
	return strings.ReplaceAll(CleanText(s, 200), "`", "'")
}

// BoxReportMarkdown renders report.md. redact, when set, is run over every line
// of text that came from a box.
func BoxReportMarkdown(d BoxDoc, redact func(string) string) string {
	if redact == nil {
		redact = func(s string) string { return s }
	}
	var b strings.Builder
	boxWriteHead(&b, d)
	boxWriteSteps(&b, d)
	boxWriteFindings(&b, d, redact)
	boxWriteNotes(&b, d)
	observed := boxWriteObserved(&b, d, redact)
	boxWriteReview(&b, d, redact)
	boxWriteWitness(&b, d)
	b.WriteString("\n## What this does not show\n\n")
	for _, l := range BoxScanLimits {
		b.WriteString("- " + l + "\n")
	}
	if observed {
		for _, l := range BoxObservedLimits {
			b.WriteString("- " + l + "\n")
		}
	}
	if boxReviewOf(d) != nil {
		for _, l := range BoxReviewLimits {
			b.WriteString("- " + l + "\n")
		}
	}
	return b.String()
}

// boxWriteHead writes the title, the run line, the did-not-finish warning and the
// paragraph that says what the run was.
func boxWriteHead(b *strings.Builder, d BoxDoc) {
	name := d.Project
	if name == "" {
		name = "this project"
	}
	fmt.Fprintf(b, "# Box assessment: %s\n\n", boxCell(name))
	fmt.Fprintf(b, "Run `%s`", d.RunID)
	if !d.Started.IsZero() {
		fmt.Fprintf(b, ", started %s", d.Started.UTC().Format("2006-01-02 15:04 UTC"))
	}
	b.WriteString(".\n\n")
	if d.Interrupted || (d.StopWhy != "" && d.StopWhy != "finished") {
		b.WriteString("**This run did not finish: " + BoxReasonWords(d.StopWhy) + ". The results below are partial; a step that did not run says so.**\n\n")
	}
	b.WriteString("## What this is\n\n")
	if d.Source == "repository" {
		fmt.Fprintf(b, "Observer fetched `%s` at commit `%s` in a SandHold box that reaches only the git hosts, brought the files back, deleted that box, copied them into a second box with no network and ran its own scanners there.", boxCell(d.Repo), boxCell(d.Commit))
	} else {
		if d.Files == 0 {
			// Nothing went into a scan or run box: the steps that ran, ran on this machine (and the model review's selection, if any, is described in its own section).
			if n := boxScannedFiles(d); n > 0 {
				fmt.Fprintf(b, "Observer ran its own detectors over %d of this project's files on this machine; no file was copied into a scan or run box.", n)
			} else {
				b.WriteString("Observer ran its own detectors over this project's files on this machine; no file was copied into a scan or run box.")
			}
		} else {
			fmt.Fprintf(b, "Observer copied %d files (%s) of this project into a SandHold box and ran its own scanners there.", d.Files, boxBytes(d.Bytes))
		}
		if d.Subdir != "" {
			fmt.Fprintf(b, " The run used the folder `%s` inside the project as its root: only its files were scanned, copied and reviewed, and every path below is relative to it.", boxFence(d.Subdir))
		}
		if d.Excluded > 0 {
			fmt.Fprintf(b, " %d files stayed home (no .git, no credential-shaped files, no links).", d.Excluded)
		}
	}
	iso := "Vault"
	if d.Sealed {
		iso = "Sealed"
	}
	scanBoxes := d.Files > 0 || d.Source == "repository"
	if r := boxReviewOf(d); r != nil {
		host := boxCell(orWordBox(r.Host, "the model's host"))
		lead := " The boxes are " + iso + " boxes; no agent ran. The scan and run boxes got no model key, sign-in file or cloud credential. A separate review box"
		if !scanBoxes {
			lead = " No agent ran, and no scan or run box was made. The review box is a " + iso + " box; it"
		}
		if r.KeyIsPlaceholder {
			fmt.Fprintf(b, "%s got one model key as a placeholder only: the node put the real key in for requests to %s and nowhere else, so the box never held it.\n\n", lead, host)
		} else {
			fmt.Fprintf(b, "%s was made for the model review; no request left it with a key.\n\n", lead)
		}
		return
	}
	if !scanBoxes {
		b.WriteString(" No agent ran, and no model key, sign-in file or cloud credential went anywhere.\n\n")
		return
	}
	fmt.Fprintf(b, " The box is a %s box; no agent ran and no model key, sign-in file or cloud credential went into it.\n\n", iso)
}

// boxWriteSteps writes the table of each step and its result.
func boxWriteSteps(b *strings.Builder, d BoxDoc) {
	b.WriteString("## Result by step\n\n| Step | Where | Result |\n|---|---|---|\n")
	for _, r := range d.Steps {
		row, _ := BoxStepByID(string(r.Step))
		where := map[BoxWhere]string{BoxInScanBox: "scan box", BoxInRunBox: "run box", BoxInReviewBox: "review box", BoxOnDaemon: "this machine"}[row.Where]
		eng := ""
		if r.Engine != "" {
			eng = " (" + boxCell(r.Engine)
			if r.Version != "" {
				eng += " " + boxCell(r.Version)
			}
			eng += ")"
		}
		fmt.Fprintf(b, "| %s%s | %s | %s |\n", boxCell(boxStepTitle(r.Step)), eng, where, boxCell(BoxStatusWords(r)))
	}
	b.WriteString("\n")
}

// boxWriteFindings writes the findings of the steps that count.
func boxWriteFindings(b *strings.Builder, d BoxDoc, redact func(string) string) {
	found := false
	for _, r := range d.Steps {
		if len(r.Findings) == 0 {
			continue
		}
		if !found {
			b.WriteString("## Findings\n\n")
			found = true
		}
		fmt.Fprintf(b, "### %s\n\n", boxCell(boxStepTitle(r.Step)))
		for _, f := range r.Findings {
			loc := f.Path
			if f.Line > 0 {
				loc += ":" + strconv.Itoa(f.Line)
			}
			msg := ""
			if f.Message != "" {
				msg = " " + boxCell(redact(f.Message))
			}
			fmt.Fprintf(b, "- `%s` at `%s` (%s).%s\n", boxFence(f.RuleID), boxFence(loc), boxCell(f.Level), msg)
		}
		b.WriteString("\n")
	}
}

// boxWriteNotes writes what was not used and each step's own notes.
func boxWriteNotes(b *strings.Builder, d BoxDoc) {
	for _, r := range d.Steps {
		n := r.Ignored
		for _, c := range r.Dropped {
			n += c
		}
		if n == 0 && len(r.Notes) == 0 {
			continue
		}
		if n > 0 {
			fmt.Fprintf(b, "- %s: %d reported findings were not used", boxCell(boxStepTitle(r.Step)), n)
			if r.Ignored > 0 {
				b.WriteString(" (a self-test did not come back flagged)")
			}
			if len(r.Dropped) > 0 {
				b.WriteString(" (they cited places the uploaded files do not have)")
			}
			b.WriteString(".\n")
		}
		for _, note := range r.Notes {
			fmt.Fprintf(b, "- %s: %s\n", boxCell(boxStepTitle(r.Step)), boxCell(note))
		}
	}
}

// boxWriteObserved writes the steps that ran the project's code, as evidence, and
// says whether there were any.
func boxWriteObserved(b *strings.Builder, d BoxDoc, redact func(string) string) bool {
	observed := false
	for _, r := range d.Steps {
		if r.Status != BoxStatusObserved {
			continue
		}
		if !observed {
			b.WriteString("\n## Observed in the box (evidence from code that could have lied)\n\n")
			for _, l := range BoxObservedLimits {
				b.WriteString(l + "\n\n")
			}
			observed = true
		}
		fmt.Fprintf(b, "### %s\n\n", boxCell(boxStepTitle(r.Step)))
		if r.HasExit {
			fmt.Fprintf(b, "Exit status %d after %d s.\n\n", r.Exit, r.Seconds)
		}
		if len(r.Findings) > 0 {
			for _, f := range r.Findings {
				fmt.Fprintf(b, "- `%s` (%s) %s\n", boxFence(f.RuleID), boxCell(f.Level), boxCell(redact(f.Message)))
			}
			b.WriteString("\n")
		}
		if len(r.Evidence) > 0 {
			b.WriteString("```text\n")
			for _, l := range r.Evidence {
				b.WriteString(boxFence(redact(l)) + "\n")
			}
			b.WriteString("```\n\n")
		}
	}
	return observed
}

// boxReviewOf returns the model review of a document: the review step's result, when
// the step carries one.
func boxReviewOf(d BoxDoc) *BoxReviewResult {
	for _, r := range d.Steps {
		if r.Step == BoxReview && r.Review != nil {
			return r.Review
		}
	}
	return nil
}

// boxWriteReview writes the model-generated review, apart from everything above it:
// its own heading says a model wrote it, its comments are not findings, and what it
// cost is said as it is.
func boxWriteReview(b *strings.Builder, d BoxDoc, redact func(string) string) {
	var step *BoxStepResult
	for i := range d.Steps {
		if d.Steps[i].Step == BoxReview {
			step = &d.Steps[i]
		}
	}
	if step == nil {
		return
	}
	b.WriteString("\n## Model-generated review (not a scanner result)\n\n")
	r := step.Review
	if r == nil {
		b.WriteString("The review did not run: " + boxCell(BoxStatusWords(*step)) + ".\n")
		return
	}
	prov := boxCell(orWordBox(r.Provider, "a provider"))
	fmt.Fprintf(b, "A model wrote this section: `%s` through %s (%s). It is the model's opinion of the files it was shown, kept apart from the scanners' findings above, and it is not part of findings.sarif.\n\n", boxFence(r.Model), prov, boxCell(r.Host))
	if step.Status != BoxStatusReviewed {
		b.WriteString("The review gave no answer to keep: " + boxCell(BoxStatusWords(*step)) + ".\n\n")
		// Why the host refused, in its own words (made on this machine from the body the box
		// wrote to a file; the key and the placeholder are replaced).
		if w := BoxReviewHostWords(r.HTTP, r.HostMessage); w != "" {
			b.WriteString(boxCell(redact(w)) + " (an excerpt, cut to " + strconv.Itoa(BoxHostMessageMax) + " characters, with anything key-shaped replaced.)\n\n")
		}
	} else {
		if r.Summary != "" {
			b.WriteString("**Summary (written by the model):** " + boxCell(redact(r.Summary)) + "\n\n")
		}
		if len(r.Comments) == 0 {
			b.WriteString("The model made no comment that cites a place in the files it was shown.\n\n")
		}
		cs := append([]BoxReviewComment(nil), r.Comments...)
		sort.SliceStable(cs, func(i, j int) bool { return boxSeverityRank(cs[i].Severity) < boxSeverityRank(cs[j].Severity) })
		for _, c := range cs {
			fmt.Fprintf(b, "- `%s:%d` (%s, the model's rating) %s\n", boxFence(c.Path), c.Line, boxCell(c.Severity), boxCell(redact(c.Text)))
		}
		if len(cs) > 0 {
			b.WriteString("\n")
		}
		n := 0
		for _, c := range r.Dropped {
			n += c
		}
		if n > 0 {
			fmt.Fprintf(b, "%d model comments were dropped because they cited a file or line the model was not shown, or were too many.\n\n", n)
		}
		if r.Truncated {
			b.WriteString("The model's reply was cut at the length limit.\n\n")
		}
	}
	fmt.Fprintf(b, "Files the model saw: %d (%s of text, checked for secrets before sending).", len(r.Seen), boxBytes(r.Bytes))
	if r.Redacted > 0 {
		fmt.Fprintf(b, " %d of them had a secret-shaped value replaced first.", r.Redacted)
	}
	if len(r.Skipped) > 0 {
		var parts []string
		for k, v := range r.Skipped {
			parts = append(parts, fmt.Sprintf("%d %s", v, boxSkipWords(k)))
		}
		sort.Strings(parts)
		b.WriteString(" Left out: " + boxCell(strings.Join(parts, "; ")) + ".")
	}
	b.WriteString("\n\n")
	for i, s := range r.Seen {
		if i == 40 {
			fmt.Fprintf(b, "- and %d more\n", len(r.Seen)-40)
			break
		}
		fmt.Fprintf(b, "- `%s`\n", boxFence(s.Path))
	}
	if len(r.Seen) > 0 {
		b.WriteString("\n")
	}
	b.WriteString("Cost: " + boxCell(BoxReviewCostWords(prov, r.Cost, d.ShowUSD)) + "\n")
}

// boxWriteWitness writes the node's own word on each box, and that every box was
// deleted.
func boxWriteWitness(b *strings.Builder, d BoxDoc) {
	if len(d.Witness) > 0 {
		b.WriteString("\n## Where it ran\n\n")
		for _, w := range d.Witness {
			line := "- The " + boxCell(w.Box) + " box"
			if w.Described != "" {
				line += ": " + boxCell(w.Described)
			}
			if w.Read {
				line += ". The node's own report says isolation " + orWordBox(boxCell(w.Isolation), "not stated") + ", network " + orWordBox(boxCell(w.Network), "not stated") + ", " + strconv.Itoa(w.Refused) + " refused connections"
				if w.Swapped > 0 {
					line += ", and the node's gateway swapped the model key's placeholder for the real key on " + strconv.Itoa(w.Swapped) + " request" + map[bool]string{true: "s", false: ""}[w.Swapped != 1] + " (the box never held it)"
				}
				if w.OOM {
					line += ", and a process stopped for memory"
				}
			} else {
				line += ". The node's own report could not be read"
			}
			b.WriteString(line + ".\n")
		}
		b.WriteString(BoxReportHostsLine(d.ExtraHosts, d.ExtraHostsOff) + "\n")
	}
	if d.BoxesDeleted {
		b.WriteString("\nEvery box this run made was deleted when it ended.\n")
	}
}

// BoxReportHostsLine is the report's line on the extra hosts: which ones the boxes
// were allowed to reach and why, or that they were switched off.
func BoxReportHostsLine(hosts []BoxExtraHost, off bool) string {
	switch {
	case len(hosts) > 0:
		return "- Extra hosts beyond the strict list that this run allowed: " + boxCell(boxHostsWhy(hosts)) + ". You can switch them off for a run, or in Settings (Code security)."
	case off:
		return "- Extra hosts were switched off for this run: every box reached only its strict list."
	}
	return "- No extra hosts: every box reached only its strict list."
}

func boxBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64) + " GiB"
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MiB"
	case n >= 1<<10:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', 1, 64) + " KiB"
	}
	return strconv.FormatInt(n, 10) + " B"
}

// ---- findings.sarif ----

type boxSarifLog struct {
	Version string        `json:"version"`
	Schema  string        `json:"$schema"`
	Runs    []boxSarifRun `json:"runs"`
}

type boxSarifRun struct {
	Tool    boxSarifTool     `json:"tool"`
	Results []boxSarifResult `json:"results"`
}

type boxSarifTool struct {
	Driver boxSarifDriver `json:"driver"`
}

type boxSarifDriver struct {
	Name           string         `json:"name"`
	SemanticVer    string         `json:"semanticVersion,omitempty"`
	InformationURI string         `json:"informationUri,omitempty"`
	Rules          []boxSarifRule `json:"rules,omitempty"`
}

type boxSarifRule struct {
	ID         string         `json:"id"`
	Properties map[string]any `json:"properties,omitempty"`
}

type boxSarifResult struct {
	RuleID    string            `json:"ruleId"`
	Level     string            `json:"level"`
	Message   boxSarifText      `json:"message"`
	Locations []boxSarifLocWrap `json:"locations"`
}

type boxSarifText struct {
	Text string `json:"text"`
}

type boxSarifLocWrap struct {
	Physical boxSarifPhysical `json:"physicalLocation"`
}

type boxSarifPhysical struct {
	Artifact boxSarifArtifact `json:"artifactLocation"`
	Region   *boxSarifRegion  `json:"region,omitempty"`
}

type boxSarifArtifact struct {
	URI string `json:"uri"`
}

type boxSarifRegion struct {
	StartLine int `json:"startLine"`
	EndLine   int `json:"endLine,omitempty"`
}

// BoxSARIF renders findings.sarif from the findings the steps kept: one run per
// step that has any, in step order. A step's findings are used only when its
// status is found (the caller keeps no finding of any other). The document goes
// through PrepareSARIF at import like every other kind's file.
func BoxSARIF(steps []BoxStepResult) ([]byte, int) {
	log := boxSarifLog{Version: "2.1.0", Schema: "https://json.schemastore.org/sarif-2.1.0.json"}
	total := 0
	for _, s := range steps {
		if s.Status != BoxStatusFound || len(s.Findings) == 0 {
			continue
		}
		run := boxSarifRun{Tool: boxSarifTool{Driver: boxSarifDriver{Name: orWordBox(s.Engine, string(s.Step)), SemanticVer: s.Version}}}
		seen := map[string]bool{}
		fs := append([]BoxFinding(nil), s.Findings...)
		sort.SliceStable(fs, func(i, j int) bool {
			if fs[i].Path != fs[j].Path {
				return fs[i].Path < fs[j].Path
			}
			return fs[i].Line < fs[j].Line
		})
		for _, f := range fs {
			if f.Path == "" || f.RuleID == "" {
				continue
			}
			if !seen[f.RuleID] {
				seen[f.RuleID] = true
				rule := boxSarifRule{ID: f.RuleID}
				if len(f.CWE) > 0 {
					rule.Properties = map[string]any{"tags": cweTags(f.CWE)}
				}
				run.Tool.Driver.Rules = append(run.Tool.Driver.Rules, rule)
			}
			var reg *boxSarifRegion
			if f.Line > 0 {
				reg = &boxSarifRegion{StartLine: f.Line}
				if f.EndLine > f.Line {
					reg.EndLine = f.EndLine
				}
			}
			run.Results = append(run.Results, boxSarifResult{
				RuleID: f.RuleID, Level: orWordBox(f.Level, "warning"), Message: boxSarifText{Text: CleanText(orWordBox(f.Message, f.RuleID), 300)},
				Locations: []boxSarifLocWrap{{Physical: boxSarifPhysical{Artifact: boxSarifArtifact{URI: f.Path}, Region: reg}}},
			})
			total++
		}
		if len(run.Results) > 0 {
			log.Runs = append(log.Runs, run)
		}
	}
	if total == 0 {
		return nil, 0
	}
	data, err := json.Marshal(log)
	if err != nil {
		return nil, 0
	}
	return data, total
}

func cweTags(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, "external/cwe/"+strings.ToLower(id))
	}
	return out
}

// boxScannedFiles is the most files any scanning step read (the review's files are its
// own count): the true number of files a run's steps looked at, also when none was
// copied into a box.
func boxScannedFiles(d BoxDoc) int {
	n := 0
	for _, r := range d.Steps {
		if r.Step != BoxReview {
			n = max(n, r.Files)
		}
	}
	return n
}
