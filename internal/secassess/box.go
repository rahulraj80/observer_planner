package secassess

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// box.go is the pure core of the box assessment kind (W2 of the sandbox build):
// Observer copies a project into a hosted SandHold box, runs its own pinned
// scanners there, and writes the report itself. This file holds the step table,
// the request a person's launch carries, the facts a plan reads and the rules
// (B1 to B13) that judge them. It does no I/O: the machine's facts come in as
// values (BoxFacts) and the dashboard, the job and the cmd wiring act on the
// verdict.
//
// Trust, in one place. The box returns data and nothing in this package takes
// its word for a verdict: a static scan counts only when its engine self-test
// and the daemon's own per-run canary both came back flagged (BoxJudgeScan), a
// missing or short output reads unknown and never clean, and what a box says
// about code that ran in it (tests, an app scan) is evidence from code that
// could have lied, never a pass (BoxStatusObserved).

// BoxStep is one step of a box assessment.
type BoxStep string

// The steps.
const (
	// BoxSAST: code rules (Opengrep with the signed rule pack), in the scan box.
	BoxSAST BoxStep = "sast"
	// BoxSCA: dependencies (osv-scanner with the vulnerability data this machine
	// holds), in the scan box.
	BoxSCA BoxStep = "sca"
	// BoxIaC: infrastructure code (Trivy misconfiguration checks), in the scan box.
	BoxIaC BoxStep = "iac"
	// BoxSecrets: secrets in files, by Observer's own detectors on this machine's
	// copy of the same files (no engine is put in the box for it).
	BoxSecrets BoxStep = "secrets"
	// BoxTests: the project's tests, in a run box.
	BoxTests BoxStep = "tests"
	// BoxDAST: an app scan (pinned nuclei) against the app started inside the run
	// box.
	BoxDAST BoxStep = "dast"
)

// BoxWhere says where a step's work happens.
type BoxWhere string

// The places.
const (
	// BoxInScanBox: the scan box (network none; the project's code never runs).
	BoxInScanBox BoxWhere = "scan_box"
	// BoxInRunBox: the run box (the project's code runs in it).
	BoxInRunBox BoxWhere = "run_box"
	// BoxOnDaemon: this machine.
	BoxOnDaemon BoxWhere = "daemon"
)

// BoxTrust says what a step's result is worth.
type BoxTrust string

// The trust classes.
const (
	// BoxTrustScan: trusted tools read untrusted data; the project's code did not
	// run.
	BoxTrustScan BoxTrust = "scan"
	// BoxTrustObserved: the project's code ran; whatever it printed is what code
	// that could have lied showed.
	BoxTrustObserved BoxTrust = "observed"
)

// BoxStepRow is one row of the step table.
type BoxStepRow struct {
	ID    BoxStep
	Title string
	// Engine is the program that does the work ("" for Observer's own code).
	Engine string
	Where  BoxWhere
	Trust  BoxTrust
	// Default says a launch that names no steps runs it.
	Default bool
	// Phase is the build phase that added the step (1 to 4); 5 marks a step whose
	// engine does not run in a box yet (its row is kept so the plan says so).
	Phase int
	// Words says in one sentence what the step does.
	Words string
}

var boxSteps = []BoxStepRow{
	{
		ID: BoxSAST, Title: "Code rules", Engine: "Opengrep", Where: BoxInScanBox, Trust: BoxTrustScan, Default: true, Phase: 1,
		Words: "Opengrep reads the files with Observer's signed rules.",
	},
	{
		ID: BoxSCA, Title: "Dependencies", Engine: "osv-scanner", Where: BoxInScanBox, Trust: BoxTrustScan, Phase: 5,
		Words: "osv-scanner matches the project's lock files against the vulnerability data this machine holds. It does not run in a box yet.",
	},
	{
		ID: BoxIaC, Title: "Infrastructure code", Engine: "Trivy", Where: BoxInScanBox, Trust: BoxTrustScan, Phase: 5,
		Words: "Trivy checks Dockerfiles, Kubernetes files and Terraform for weak settings. It does not run in a box yet.",
	},
	{
		ID: BoxSecrets, Title: "Secrets in files", Where: BoxOnDaemon, Trust: BoxTrustScan, Default: true, Phase: 1,
		Words: "Observer's own detectors look for keys and tokens in the same files, on this machine.",
	},
	{
		ID: BoxTests, Title: "Tests", Where: BoxInRunBox, Trust: BoxTrustObserved, Phase: 2,
		Words: "The project's test command runs in a separate run box; what it prints is kept as evidence of what it printed, not as a result.",
	},
	{
		ID: BoxDAST, Title: "App scan", Engine: "nuclei", Where: BoxInRunBox, Trust: BoxTrustObserved, Phase: 3,
		Words: "The app is started in the run box and scanned from inside it with pinned nuclei; the app never leaves the box.",
	},
	{
		ID: BoxReview, Title: "Model review", Where: BoxInReviewBox, Trust: BoxTrustModel, Phase: 6,
		Words: "A model you choose reads a bounded selection of the files in a separate box, with its key bound to its host, and writes a review. It is the model's opinion, kept apart from the scanners' findings; the selected files go to the model's provider.",
	},
}

// BoxSteps returns the step table.
func BoxSteps() []BoxStepRow { return append([]BoxStepRow(nil), boxSteps...) }

// BoxStepByID returns a step's row.
func BoxStepByID(id string) (BoxStepRow, bool) {
	for _, r := range boxSteps {
		if string(r.ID) == id {
			return r, true
		}
	}
	return BoxStepRow{}, false
}

// RunsCode says the step runs the project's own code (a run box); the others
// read the files and never run them.
func (r BoxStepRow) RunsCode() bool { return r.Where == BoxInRunBox }

// Limits of a box assessment's input.
const (
	// BoxMinMemoryMiB is the least memory the scan box needs: Opengrep's own
	// resource cap is 2 GiB, and a smaller box cannot hold the program's cap.
	BoxMinMemoryMiB = 2048
	// BoxMaxTestCommand is the longest test or start command a plan takes.
	BoxMaxTestCommand = 300
	// BoxScanMinutes, BoxRunMinutes and BoxFetchMinutes are the most a scan box, a
	// run box and a fetch box live (the node's own timeout ends a box that Observer
	// could not delete).
	BoxScanMinutes  = 15
	BoxRunMinutes   = 30
	BoxFetchMinutes = 10
	// BoxMaxFindings bounds the findings kept from one step of a box.
	BoxMaxFindings = 2000
)

// The names of the three profiles Observer offers to create once.
const (
	BoxProfileScan = "assess-scan"
	BoxProfileRun  = "assess-run"
	// BoxProfileFetch is the profile of the box that clones a repository: it reaches
	// the git hosts and nothing else, runs no code of the repository, and is deleted
	// before the scan box is made.
	BoxProfileFetch = "assess-fetch"
)

// BoxGitHosts are the hosts the fetch profile reaches (the person may edit the
// profile; a repository on another host is refused with a sentence that says so).
var BoxGitHosts = []string{"github.com", "gitlab.com", "bitbucket.org"}

// BoxProfileSpec is a profile Observer offers to create on the node: plain values
// (the cmd layer turns it into the node's own shape).
type BoxProfileSpec struct {
	Name  string
	About string
	// Network is "none" or "limited"; Allow are the hosts a limited network
	// reaches.
	Network string
	Allow   []string
	// Packages are Debian packages installed before the box is handed over.
	Packages []string
	// Secrets are the org secrets the profile links (only a review profile links
	// one).
	Secrets        []string
	CPU, Memory    string
	TimeoutSeconds int64
}

// BoxProfileOffers are the three profiles, in the order they are offered. All are
// Vault boxes (the person's tick for Sealed is a launch choice, not a profile),
// carry no secret, and the scan profile has no network and no package; the fetch
// profile reaches the git hosts only.
func BoxProfileOffers() []BoxProfileSpec {
	return []BoxProfileSpec{
		{
			Name: BoxProfileScan, About: "Observer box assessment: static scan, no network", Network: "none",
			CPU: "1", Memory: "2Gi", TimeoutSeconds: BoxScanMinutes * 60,
		},
		{
			Name: BoxProfileRun, About: "Observer box assessment: tests and app scan, package hosts only", Network: "limited",
			Allow:    []string{"deb.debian.org", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org", "proxy.golang.org", "sum.golang.org"},
			Packages: []string{"git", "make", "python3", "python3-pip", "python3-venv", "nodejs", "npm", "golang-go", "ca-certificates"},
			CPU:      "1", Memory: "2Gi", TimeoutSeconds: BoxRunMinutes * 60,
		},
		{
			Name: BoxProfileFetch, About: "Observer box assessment: fetch one repository commit, git hosts only", Network: "limited",
			Allow: append([]string(nil), BoxGitHosts...),
			CPU:   "1", Memory: "1Gi", TimeoutSeconds: BoxFetchMinutes * 60,
		},
	}
}

// BoxRequest is what a person's plan and launch carry.
type BoxRequest struct {
	// Steps are step ids; empty reads as the default steps.
	Steps []string `json:"steps,omitempty"`
	// Sealed asks for the Sealed isolation class (a person's tick); the default is
	// Vault.
	Sealed bool `json:"sealed,omitempty"`
	// TestCommand is the project's test command (phase 2).
	TestCommand string `json:"test_command,omitempty"`
	// AppStart and AppPort start the app inside the run box and name its port
	// (phase 3); AppPath is the path the scan starts from ("" is "/").
	AppStart string `json:"app_start,omitempty"`
	AppPort  int    `json:"app_port,omitempty"`
	AppPath  string `json:"app_path,omitempty"`
	// RunConfirm is the tick that says the project's code will run in a box;
	// DASTAccept is the separate tick for an active scan of the app.
	RunConfirm bool `json:"run_confirm,omitempty"`
	DASTAccept bool `json:"dast_accept,omitempty"`
	// RepoURL and Commit name a repository at a pinned commit instead of the
	// project's folder (phase 4).
	RepoURL string `json:"repo_url,omitempty"`
	Commit  string `json:"commit,omitempty"`
	// ReviewModel names the model of the review step as "provider:model" (the model's
	// key must be a SandHold secret bound to the provider's host); ReviewConfirm is
	// the tick that the selected files go to that provider (W3).
	ReviewModel   string `json:"review_model,omitempty"`
	ReviewConfirm bool   `json:"review_confirm,omitempty"`
	// Subdir is a folder inside the project, slash-separated and relative to its root,
	// that the run uses as its root instead of the whole project (Q6d): only that folder's
	// files are scanned, copied and reviewed, and paths in the report are relative to it.
	// "" is the whole project. It applies to the project's own folder, not to a repository.
	Subdir string `json:"subdir,omitempty"`
	// NoExtraHosts switches the extra hosts off for this run (box_hosts.go): every box
	// reaches only its strict list. The setting security.assessments.box_extra_hosts
	// switches them off for every run; this choice can only narrow, never widen.
	NoExtraHosts bool `json:"no_extra_hosts,omitempty"`
	// Confirm is the upload scope key the plan showed (a launch only): a stale
	// plan, or a body an agent assembled, does not match it.
	Confirm string `json:"confirm,omitempty"`
}

// BoxCleanSubdir cleans a folder inside a project: slashes, no "./" start, no "..", no
// absolute path, no .git folder, no control character. The second result is false for a
// path that is not a folder inside the project; "" and "." read as the whole project.
func BoxCleanSubdir(s string) (string, bool) {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\\", "/"))
	if s == "" || s == "." || s == "./" {
		return "", true
	}
	if len(s) > 300 || strings.HasPrefix(s, "/") || strings.ContainsAny(s, "\x00\n\r") {
		return "", false
	}
	var parts []string
	for _, p := range strings.Split(s, "/") {
		switch p {
		case "", ".":
			continue
		case "..", ".git":
			return "", false
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, "/"), true
}

// BoxEngineFact says whether a step's program can be used now.
type BoxEngineFact struct {
	Available bool
	// Code and Reason say why not (closed code, one sentence).
	Code   string
	Reason string
}

// BoxProfileFact is what the node says about a profile.
type BoxProfileFact struct {
	Exists bool
	// MemoryMiB is the profile's memory (0 when it does not say).
	MemoryMiB int
	// Network is "none", "limited" or "open" as the profile sets it.
	Network string
	// Hosts are the hosts a limited network reaches (the network a box from the
	// profile gets: its own hosts and its bound secrets').
	Hosts []string
	// Secrets counts the secrets the profile links: an assessment box carries none.
	Secrets int
}

// BoxFacts are the plain facts the rules read.
type BoxFacts struct {
	// Connected: this machine is connected to a SandHold node it can use.
	Connected bool
	// Node is the node's address for the plan to show (never a key).
	Node string
	// ProjectOnDisk: the project's folder exists (a local source).
	ProjectOnDisk bool
	// RunInProgress: another Observer-run job is going on this node.
	RunInProgress bool
	// Engines are the programs of the steps; a step with no entry reads as
	// unavailable.
	Engines map[BoxStep]BoxEngineFact
	// Scan, Run and Fetch are the three profiles.
	Scan, Run, Fetch BoxProfileFact
	// SealedOffered: the node offers the Sealed isolation class.
	SealedOffered bool
	// PlanMemoryMiB is the memory the account's plan allows a sandbox (0 when it
	// is not known).
	PlanMemoryMiB int
	// MaxRunMinutes, DailyMinutes and UsedMinutes are the box-minute limits and
	// what today has used (the same ledger the terminals use).
	MaxRunMinutes, DailyMinutes, UsedMinutes int
	// ManifestCount and ManifestBytes are the upload's size; ManifestRefused says
	// the upload rules refused the folder (too large, the home folder, ...).
	ManifestCount   int
	ManifestBytes   int64
	ManifestExcl    int
	ManifestRefused string
	// ScopeKey names the upload scope the plan showed.
	ScopeKey string
	// RemoteCloneAllowed: the node's row offers the remote_clone delivery and this
	// machine's settings allow a box to clone a repository at all.
	RemoteCloneAllowed bool
	// RepoHostListed: the request's repository host is one the person listed as
	// allowed for a remote clone (an empty list allows none for a box).
	RepoHostListed bool
	// Review are the node's facts about each provider's key and review profile, by
	// provider id (the model review, W3).
	Review map[string]BoxReviewFact
	// ExtraHostsOff: the setting security.assessments.box_extra_hosts is off, so no
	// run uses an extra host (box_hosts.go).
	ExtraHostsOff bool
	// GoModules: the project's folder is a Go project whose tests fetch modules
	// (BoxGoNeedsModules).
	GoModules bool
}

// The refusal codes of a box plan.
const (
	BoxRefusalNotConnected    = "box_not_connected"
	BoxRefusalNoSteps         = "box_no_steps"
	BoxRefusalBadStep         = "box_bad_step"
	BoxRefusalNoProject       = "box_project_not_on_disk"
	BoxRefusalUpload          = "box_upload_refused"
	BoxRefusalRunInProgress   = "box_run_in_progress"
	BoxRefusalNoEngine        = "box_no_engine"
	BoxRefusalProfileMissing  = "box_profile_missing"
	BoxRefusalProfileSecrets  = "box_profile_secrets" //nolint:gosec // G101: a refusal code, not a credential
	BoxRefusalMemory          = "box_memory_too_small"
	BoxRefusalSealed          = "box_sealed_unavailable"
	BoxRefusalDailyCap        = "box_daily_cap"
	BoxRefusalNeedsInput      = "box_needs_input"
	BoxRefusalNeedsConfirm    = "box_needs_confirm"
	BoxRefusalRepoNotAllowed  = "box_repo_not_allowed"
	BoxRefusalBadRepo         = "box_bad_repo"
	BoxRefusalRepoHost        = "box_repo_host"
	BoxRefusalStaleScope      = "box_stale_scope"
	BoxRefusalStepUnavailable = "box_step_unavailable"
	// BoxReasonNotInBox is the closed reason of a step this version does not run in a
	// box (Phase 5): it is said, never reported as clean.
	BoxReasonNotInBox = "not_in_box"
)

// BoxSkip is a selected step that will not run, with the reason.
type BoxSkip struct {
	Step   BoxStep
	Code   string
	Reason string
}

// BoxGate is the verdict of the rules.
type BoxGate struct {
	OK     bool
	Rule   string
	Code   string
	Reason string
	// Request is the request as the rules read it (steps in table order, defaults
	// filled, texts trimmed).
	Request BoxRequest
	// Run are the steps that will run; Skipped the selected ones that will not
	// (each is reported as not run, never as a finding of nothing).
	Run     []BoxStep
	Skipped []BoxSkip
	// ScanBox, RunBox and FetchBox say which boxes the run creates; Minutes are the
	// box minutes it may use (each box's own timeout, summed).
	ScanBox, RunBox, FetchBox bool
	Minutes                   int
	// ReviewBox says the run creates the review box; Review is its model and profile.
	ReviewBox bool
	Review    BoxReviewGate
	// Hosts are the extra hosts this run's boxes may reach and why (box_hosts.go).
	Hosts BoxHostsGate
}

func boxRefuse(rule, code, reason string, req BoxRequest) BoxGate {
	return BoxGate{Rule: rule, Code: code, Reason: reason, Request: req}
}

var boxSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

// BoxPlainLine reports whether s is one line of printable text (no control
// character, no newline) of at most max bytes.
func BoxPlainLine(s string, max int) bool {
	if s == "" || len(s) > max {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// BoxRepoURL checks a repository address a box may clone: https, a host with no
// credentials, no query, no fragment. It returns the cleaned address.
func BoxRepoURL(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if !BoxPlainLine(raw, 300) {
		return "", false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	if strings.ContainsAny(u.Host, " \\") || strings.HasPrefix(u.Hostname(), ".") {
		return "", false
	}
	if !strings.HasPrefix(u.Path, "/") || strings.Contains(u.Path, "..") || len(u.Path) < 3 {
		return "", false
	}
	return u.String(), true
}

// BoxRepoHost is the lowercase host name of a repository address ("" when it is
// not one BoxRepoURL accepts).
func BoxRepoHost(raw string) string {
	clean, ok := BoxRepoURL(raw)
	if !ok {
		return ""
	}
	u, err := url.Parse(clean)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// BoxNormalize reads a request: steps in table order with defaults filled, texts
// trimmed. It returns the first problem with a step id.
func BoxNormalize(req BoxRequest) (BoxRequest, string) {
	req.TestCommand, req.AppStart = strings.TrimSpace(req.TestCommand), strings.TrimSpace(req.AppStart)
	req.AppPath, req.RepoURL, req.Commit = strings.TrimSpace(req.AppPath), strings.TrimSpace(req.RepoURL), strings.ToLower(strings.TrimSpace(req.Commit))
	req.ReviewModel = strings.TrimSpace(req.ReviewModel)
	if c, ok := BoxCleanSubdir(req.Subdir); ok {
		req.Subdir = c
	}
	want := map[string]bool{}
	if len(req.Steps) == 0 {
		for _, r := range boxSteps {
			if r.Default {
				want[string(r.ID)] = true
			}
		}
	}
	for _, s := range req.Steps {
		if _, ok := BoxStepByID(s); !ok {
			return req, s
		}
		want[s] = true
	}
	req.Steps = nil
	for _, r := range boxSteps {
		if want[string(r.ID)] {
			req.Steps = append(req.Steps, string(r.ID))
		}
	}
	return req, ""
}

// BoxEligible judges a plan or a launch (launch true adds the confirmations).
// The rules, in order:
//
//	B1  connected to a SandHold node
//	B2  at least one known step
//	B3  a source: the project's folder, or a repository at a pinned commit
//	B4  the upload rules accept the files
//	B5  no other Observer-run job is going
//	B6  every selected step has what it needs; a step whose program is missing is
//	    skipped, and a plan with nothing left to run is refused
//	B7  the profiles exist
//	B8  the scan box has the memory its programs need
//	B9  Sealed only where the node offers it
//	B10 the day's box-minute cap leaves room
//	B11 a step that runs the project's code names its command and port
//	B12 (launch) the ticks: the code will run in a box, the app scan is active
//	B13 (launch) the scope key is the one the plan showed
//	B14 the review step names a known model (W3)
//	B15 the model's key is a SandHold secret bound to the model's host
//	B16 the provider's review profile links that secret only and reaches that host only
//	B17 (launch) the tick that the selected files go to the model's provider
func BoxEligible(f BoxFacts, req BoxRequest, launch bool) BoxGate {
	req, bad := BoxNormalize(req)
	if refusal, ok := boxCheckSource(f, req, bad); ok {
		return refusal
	}
	local := boxIsLocal(req)
	g := BoxGate{Request: req}
	boxPickSteps(f, req, &g)
	if len(g.Run) == 0 {
		first := g.Skipped[0]
		return boxRefuse("B6", first.Code, "Nothing can run: "+first.Reason, req)
	}
	for _, s := range g.Run {
		row, _ := BoxStepByID(string(s))
		switch row.Where {
		case BoxInScanBox:
			g.ScanBox = true
		case BoxInRunBox:
			g.RunBox = true
		case BoxInReviewBox:
			g.ReviewBox = true
		}
	}
	g.FetchBox = !local
	if refusal, ok := boxCheckProfiles(f, req, g); ok {
		return refusal
	}
	if f.ExtraHostsOff {
		// The setting switches the extra hosts off for every run: the request says so,
		// so the run that starts from it reaches only the strict lists.
		req.NoExtraHosts = true
		g.Request.NoExtraHosts = true
	}
	g.Hosts = boxHostsGate(f, req, g)
	if code, reason := boxGoTestsBlocked(g.Hosts); code != "" && containsStep(g.Run, BoxTests) {
		// A Go project's tests that cannot fetch their modules are not run: they would
		// fail for want of a host, and that is said, never read as a result.
		g.Run = slices.DeleteFunc(g.Run, func(s BoxStep) bool { return s == BoxTests })
		g.Skipped = append(g.Skipped, BoxSkip{BoxTests, code, reason})
		g.RunBox = containsStep(g.Run, BoxDAST)
		if len(g.Run) == 0 {
			return boxRefuse("B6", code, "Nothing can run: "+reason, req)
		}
	}
	if req.Sealed && !f.SealedOffered {
		return boxRefuse("B9", BoxRefusalSealed, "This node does not offer the Sealed isolation class. Untick Sealed to use Vault.", req)
	}
	if g.ReviewBox {
		rg, refusal := boxCheckReview(f, req)
		if refusal != nil {
			return *refusal
		}
		g.Review = rg
	}
	g.Minutes = 0
	if g.ScanBox {
		g.Minutes += BoxScanMinutes
	}
	if g.RunBox {
		g.Minutes += BoxRunMinutes
	}
	if g.FetchBox {
		g.Minutes += BoxFetchMinutes
	}
	if g.ReviewBox {
		g.Minutes += BoxReviewMinutes
	}
	if f.DailyMinutes > 0 && f.DailyMinutes-f.UsedMinutes < g.Minutes {
		return boxRefuse("B10", BoxRefusalDailyCap, "Today's box-minute cap leaves too little room for this assessment: "+strconv.Itoa(f.UsedMinutes)+" of "+strconv.Itoa(f.DailyMinutes)+" minutes are used and it may need "+strconv.Itoa(g.Minutes)+".", req)
	}
	if refusal, ok := boxCheckInput(g, req); ok {
		return refusal
	}
	if launch {
		if refusal, ok := boxCheckLaunch(f, g, req); ok {
			return refusal
		}
	}
	g.OK, g.Request = true, req
	return g
}

// boxIsLocal says the files come from the project's folder (no repository named).
func boxIsLocal(req BoxRequest) bool { return req.RepoURL == "" && req.Commit == "" }

// boxCheckSource is rules B1 to B5: a node, known steps, a source that exists and
// is allowed, files the upload rules accept, and no other Observer-run job.
func boxCheckSource(f BoxFacts, req BoxRequest, bad string) (BoxGate, bool) {
	if !f.Connected {
		return boxRefuse("B1", BoxRefusalNotConnected, "This machine is not connected to a SandHold node. Connect first (Terminals > Sandboxes > Use SandHold, or `observer sandbox connect`).", req), true
	}
	if bad != "" {
		return boxRefuse("B2", BoxRefusalBadStep, "That is not a step of this assessment.", req), true
	}
	if len(req.Steps) == 0 {
		return boxRefuse("B2", BoxRefusalNoSteps, "Pick at least one step.", req), true
	}
	local := boxIsLocal(req)
	if req.Subdir != "" {
		if c, ok := BoxCleanSubdir(req.Subdir); !ok || c != req.Subdir {
			return boxRefuse("B4", BoxRefusalUpload, "That is not a folder inside the project: write it relative to the project's root, with no .. and no .git.", req), true
		}
		if !local {
			return boxRefuse("B3", BoxRefusalBadRepo, "A folder inside the project applies to the project's own folder, not to a repository. Clear the folder, or clear the repository.", req), true
		}
	}
	if local && !f.ProjectOnDisk {
		return boxRefuse("B3", BoxRefusalNoProject, "This project's folder is not on this machine, so there are no files to copy into a box.", req), true
	}
	if !local {
		if _, ok := BoxRepoURL(req.RepoURL); !ok || !boxSHA.MatchString(req.Commit) {
			return boxRefuse("B3", BoxRefusalBadRepo, "A repository needs an https address and a full 40-character commit; a branch name moves, a commit does not.", req), true
		}
		if !f.RemoteCloneAllowed {
			return boxRefuse("B3", BoxRefusalRepoNotAllowed, "Cloning a repository into a box is off. Turn on \"Allow cloning a remote repository\" in the sandbox settings and list the git host there, then plan again.", req), true
		}
		if !f.RepoHostListed {
			return boxRefuse("B3", BoxRefusalRepoHost, "The sandbox settings do not list "+BoxRepoHost(req.RepoURL)+" as a host a box may clone from. Add it to the allowed hosts, then plan again.", req), true
		}
	}
	if local && f.ManifestRefused != "" {
		return boxRefuse("B4", BoxRefusalUpload, f.ManifestRefused, req), true
	}
	if f.RunInProgress {
		return boxRefuse("B5", BoxRefusalRunInProgress, "An Observer-run assessment is already going on this node. Wait for it to end, or stop it, then start another.", req), true
	}
	return BoxGate{}, false
}

// boxPickSteps is the first half of rule B6: every selected step either runs or is
// skipped with its closed reason (a step this version does not run in a box, or one
// whose program is missing).
func boxPickSteps(f BoxFacts, req BoxRequest, g *BoxGate) {
	for _, id := range req.Steps {
		row, _ := BoxStepByID(id)
		step := row.ID
		if row.Phase == 5 {
			g.Skipped = append(g.Skipped, BoxSkip{step, BoxReasonNotInBox, row.Title + " does not run in a box in this version."})
			continue
		}
		if row.Engine != "" {
			if e, ok := f.Engines[step]; !ok || !e.Available {
				code, reason := BoxRefusalNoEngine, row.Engine+" is not available on this machine."
				if ok && e.Reason != "" {
					code, reason = orBoxCode(e.Code, code), e.Reason
				}
				g.Skipped = append(g.Skipped, BoxSkip{step, code, reason})
				continue
			}
		}
		g.Run = append(g.Run, step)
	}
}

// boxCheckProfiles is rules B7 and B8: the profiles the plan's boxes are made from
// exist, carry no secret and reach what the plan needs, and the scan box has the
// memory its programs need.
func boxCheckProfiles(f BoxFacts, req BoxRequest, g BoxGate) (BoxGate, bool) {
	// An assessment box carries no secret: a profile that links one is refused, so
	// code that runs in the box (and a scanner that reads it) never meets a value
	// or a placeholder of the person's.
	for _, c := range []struct {
		used bool
		name string
		prof BoxProfileFact
	}{{g.ScanBox, BoxProfileScan, f.Scan}, {g.RunBox, BoxProfileRun, f.Run}, {g.FetchBox, BoxProfileFetch, f.Fetch}} {
		if c.used && c.prof.Exists && c.prof.Secrets > 0 {
			return boxRefuse("B7", BoxRefusalProfileSecrets, "The sandbox profile \""+c.name+"\" links "+strconv.Itoa(c.prof.Secrets)+" secret(s). An assessment box carries none, so unlink them (Terminals, Sandboxes, Profiles) or use a profile without any, then plan again.", req), true
		}
	}
	if g.FetchBox {
		repoHost := BoxRepoHost(req.RepoURL)
		_, extra := BoxExtraHostOf(repoHost)
		switch {
		case extra && (req.NoExtraHosts || f.ExtraHostsOff):
			return boxRefuse("B7", BoxRefusalHostOff, "Fetching a repository from "+repoHost+" needs an extra host, and extra hosts are switched off "+BoxHostsOffWhere(f.ExtraHostsOff)+", so "+repoHost+" is not allowed. Turn the extra hosts on to fetch it.", req), true
		case !f.Fetch.Exists:
			return boxRefuse("B7", BoxRefusalProfileMissing, "The sandbox profile \""+BoxProfileFetch+"\" does not exist on the node yet. Create it from this plan (it reaches only the git hosts), then plan again.", req), true
		case extra && !boxHostIn(f.Fetch.Hosts, repoHost):
			return boxRefuse("B7", BoxRefusalHostMissing, "The sandbox profile \""+BoxProfileFetch+"\" does not reach "+repoHost+". Create profiles in this plan adds it where your organization's network list allows, then plan again.", req), true
		case !boxHostIn(f.Fetch.Hosts, BoxRepoHost(req.RepoURL)):
			return boxRefuse("B7", BoxRefusalRepoHost, "The sandbox profile \""+BoxProfileFetch+"\" does not reach "+BoxRepoHost(req.RepoURL)+". Add the host to that profile's network (Terminals, Sandboxes, Profiles), then plan again.", req), true
		}
	}
	if g.ScanBox && !f.Scan.Exists {
		return boxRefuse("B7", BoxRefusalProfileMissing, "The sandbox profile \""+BoxProfileScan+"\" does not exist on the node yet. Create it from this plan (it has no network and no packages), then plan again.", req), true
	}
	if g.RunBox && !f.Run.Exists {
		return boxRefuse("B7", BoxRefusalProfileMissing, "The sandbox profile \""+BoxProfileRun+"\" does not exist on the node yet. Create it from this plan (it reaches only the package hosts), then plan again.", req), true
	}
	if g.ScanBox && containsStep(g.Run, BoxSAST) {
		mem := f.Scan.MemoryMiB
		if f.PlanMemoryMiB > 0 && (mem == 0 || f.PlanMemoryMiB < mem) {
			mem = f.PlanMemoryMiB
		}
		if mem > 0 && mem < BoxMinMemoryMiB {
			return boxRefuse("B8", BoxRefusalMemory, "The code-rules step needs a box with 2 GiB of memory, and this plan or profile gives less. Raise the profile's memory, or leave out the code-rules step.", req), true
		}
	}
	return BoxGate{}, false
}

// boxCheckInput is rule B11: a step that runs the project's code names its command
// and port in plain, bounded words.
func boxCheckInput(g BoxGate, req BoxRequest) (BoxGate, bool) {
	if containsStep(g.Run, BoxTests) && !BoxPlainLine(req.TestCommand, BoxMaxTestCommand) {
		return boxRefuse("B11", BoxRefusalNeedsInput, "Type the command that runs the project's tests (one line, up to 300 characters).", req), true
	}
	if containsStep(g.Run, BoxDAST) {
		if !BoxPlainLine(req.AppStart, BoxMaxTestCommand) || req.AppPort < 1024 || req.AppPort > 65535 {
			return boxRefuse("B11", BoxRefusalNeedsInput, "The app scan needs the command that starts the app and the port it listens on (1024 to 65535).", req), true
		}
		if req.AppPath != "" && (!strings.HasPrefix(req.AppPath, "/") || !BoxPlainLine(req.AppPath, 200) || strings.ContainsAny(req.AppPath, " \"'`$\\")) {
			return boxRefuse("B11", BoxRefusalNeedsInput, "The path the app scan starts from must begin with / and hold no spaces or quotes.", req), true
		}
	}
	return BoxGate{}, false
}

// boxCheckLaunch is rules B12 and B13: the ticks and the scope key of a launch.
func boxCheckLaunch(f BoxFacts, g BoxGate, req BoxRequest) (BoxGate, bool) {
	if g.RunBox && !req.RunConfirm {
		return boxRefuse("B12", BoxRefusalNeedsConfirm, "Tick that you understand the project's code will run in a box.", req), true
	}
	if containsStep(g.Run, BoxDAST) && !req.DASTAccept {
		return boxRefuse("B12", BoxRefusalNeedsConfirm, "Tick that you accept an active scan of the app inside the box.", req), true
	}
	if g.ReviewBox && !req.ReviewConfirm {
		return boxRefuse("B17", BoxRefusalReviewConfirm, "Tick that you accept the selected files being sent to "+g.Review.Choice.Provider.Host+" through a review box, with your key for it.", req), true
	}
	if f.ScopeKey != "" && req.Confirm != f.ScopeKey {
		return boxRefuse("B13", BoxRefusalStaleScope, "The files this plan listed have changed or the plan is out of date: read the plan again.", req), true
	}
	return BoxGate{}, false
}

func boxHostIn(hosts []string, host string) bool {
	for _, h := range hosts {
		if strings.EqualFold(strings.TrimSpace(h), host) && host != "" {
			return true
		}
	}
	return false
}

func containsStep(steps []BoxStep, s BoxStep) bool {
	for _, x := range steps {
		if x == s {
			return true
		}
	}
	return false
}

func orBoxCode(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// BoxRuleIDs lists the rules in order (a test pins that every code above is
// returned by exactly one rule).
func BoxRuleIDs() []string {
	return []string{"B1", "B2", "B3", "B4", "B5", "B6", "B7", "B8", "B9", "B10", "B11", "B12", "B13", "B14", "B15", "B16", "B17"}
}
