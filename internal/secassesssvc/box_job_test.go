package secassesssvc

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/secassess"
)

const boxRunID = "3fa9c2d17b0e4a56"

type boxEnv struct {
	runs    *Store
	runners *Runners
	root    string
	deps    BoxDeps
}

func newBoxEnv(t *testing.T, exec func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut) *boxEnv {
	t.Helper()
	e := &boxEnv{runs: New(Path(filepath.Join(t.TempDir(), "observer.db"))), runners: &Runners{}, root: t.TempDir()}
	if err := os.WriteFile(filepath.Join(e.root, "app.py"), []byte("a\nb\nc\nd\ne\nf\ng\nh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e.deps = BoxDeps{Runs: e.runs, Runners: e.runners, Execute: exec, Nonce: func() string { return "0123456789abcdef" }}
	return e
}

func (e *boxEnv) launch(steps ...secassess.BoxStep) BoxLaunch {
	return BoxLaunch{RunID: boxRunID, ProjectRoot: e.root, ProjectRootHash: "h", ProjectName: "demo", Request: secassess.BoxRequest{}, Steps: steps}
}

func waitEnded(t *testing.T, e *boxEnv) Run {
	t.Helper()
	if !e.runners.Wait(10 * time.Second) {
		t.Fatal("the job did not end")
	}
	r, ok := e.runs.Get(boxRunID)
	if !ok {
		t.Fatal("run not recorded")
	}
	return r
}

func canaryRaw(t *testing.T, nonce string) secassess.BoxFinding {
	c, _ := secassess.BoxCanaryFor(secassess.BoxSAST, nonce)
	return secassess.BoxFinding{Path: c.File, RuleID: c.RuleIDs[0], Level: "error", Line: 5}
}

func TestBoxJobWritesTheFilesItsOwnWay(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Upload(8, 16, 1)
		h.Start(secassess.BoxSAST)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Version: "1.30.1", Findings: []secassess.BoxFinding{
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 3, Message: "eval of request input"},
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 99},  // a line the file does not have
			{Path: "ghost.py", RuleID: "python.eval-request-input", Level: "error", Line: 1}, // a file the tree does not have
			canaryRaw(t, in.Nonce),
		}})
		return BoxExecOut{BoxesGone: true, Witness: []secassess.BoxWitness{{Box: "scan", Read: true, Isolation: "hw_vm", Network: "none"}}, WitnessJSON: map[string]json.RawMessage{"scan": json.RawMessage(`{"id":"x"}`)}}
	})
	run, err := StartBox(context.Background(), e.launch(secassess.BoxSAST, secassess.BoxSecrets), e.deps)
	if err != nil {
		t.Fatal(err)
	}
	if run.Box == nil || !run.Box.Running() || run.Kind != string(secassess.BoxAssessment) {
		t.Fatalf("%+v", run)
	}
	r := waitEnded(t, e)
	b := r.Box
	if b.Phase != string(secassess.RunnerEnded) || b.StopWhy != "" || !b.BoxesGone || b.Files != 8 || r.EndedAt.IsZero() {
		t.Fatalf("%+v", b)
	}
	if len(b.Results) != 2 || b.Results[0].Status != string(secassess.BoxStatusFound) || b.Results[0].Findings != 1 {
		t.Fatalf("%+v", b.Results)
	}
	// secrets was planned and never ran: reported as not run, never as nothing found.
	if b.Results[1].Step != "secrets" || b.Results[1].Status != string(secassess.BoxStatusNotRun) {
		t.Fatalf("%+v", b.Results[1])
	}
	paths := secassess.ResultPaths(boxRunID)
	rep, err := ReadResult(e.root, paths.Report, 1<<20)
	if err != nil || !strings.Contains(string(rep), "python.eval-request-input") || strings.Contains(string(rep), "ghost.py") || strings.Contains(string(rep), "observer-canary") {
		t.Fatalf("%v\n%s", err, rep)
	}
	if !strings.Contains(string(rep), "were not used") {
		t.Errorf("the dropped references are not said:\n%s", rep)
	}
	sarif, err := ReadResult(e.root, paths.SARIF, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	p, perr := secassess.PrepareSARIF(sarif, secassess.BoxAssessment, boxRunID)
	if perr != nil || p.Kept != 1 {
		t.Fatalf("%v %+v", perr, p)
	}
	v := Describe(e.root, r)
	if v.State != secassess.StateFindingsReady {
		t.Fatalf("state %s", v.State)
	}
	if w := ReadBoxWitness(e.runs.Side(), boxRunID); len(w) != 1 {
		t.Fatalf("witness %v", w)
	}
}

func TestBoxJobNeverWritesNothingFoundForAScanThatCouldNotShowItsSamples(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		// Engine self-test ok, the daemon's sample missing: a tree that hid it.
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSAST, Ran: true, EngineOutcome: "clean", EngineCanary: true, Engine: "opengrep"})
		return BoxExecOut{BoxesGone: true}
	})
	if _, err := StartBox(context.Background(), e.launch(secassess.BoxSAST), e.deps); err != nil {
		t.Fatal(err)
	}
	r := waitEnded(t, e)
	if s := r.Box.Results[0]; s.Status != string(secassess.BoxStatusUnknown) || s.Reason != "daemon_canary_missing" {
		t.Fatalf("%+v", s)
	}
	rep, _ := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if strings.Contains(string(rep), "no findings reported") {
		t.Fatalf("an unproven scan reads as nothing found:\n%s", rep)
	}
	if _, err := ReadResult(e.root, secassess.ResultPaths(boxRunID).SARIF, 1<<20); err == nil {
		t.Fatal("a findings file was written for a run with no findings")
	}
}

func TestBoxJobStopCancelsAndStillWritesWhatItHas(t *testing.T) {
	started := make(chan struct{})
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSecrets, Ran: true, EngineOutcome: "clean", EngineCanary: true})
		h.Start(secassess.BoxSAST)
		close(started)
		<-ctx.Done()
		return BoxExecOut{BoxesGone: true}
	})
	if _, err := StartBox(context.Background(), e.launch(secassess.BoxSecrets, secassess.BoxSAST), e.deps); err != nil {
		t.Fatal(err)
	}
	<-started
	if !e.runners.Stop(boxRunID) {
		t.Fatal("stop found no job")
	}
	r := waitEnded(t, e)
	if r.Box.StopWhy != secassess.StopCancelled || r.EndWhy != secassess.EndStopped || r.Box.Phase != string(secassess.RunnerEnded) {
		t.Fatalf("%+v", r.Box)
	}
	if r.Box.Results[0].Status != string(secassess.BoxStatusNoneReported) || r.Box.Results[1].Status != string(secassess.BoxStatusNotRun) || r.Box.Results[1].Reason != secassess.StopCancelled {
		t.Fatalf("%+v", r.Box.Results)
	}
	rep, _ := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if !strings.Contains(string(rep), "did not finish") {
		t.Errorf("a stopped run does not say so:\n%s", rep)
	}
}

func TestBoxJobDaemonStopIsInterrupted(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		close(started)
		<-ctx.Done()
		return BoxExecOut{BoxesGone: true}
	})
	if _, err := StartBox(ctx, e.launch(secassess.BoxSAST), e.deps); err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	r := waitEnded(t, e)
	if r.Box.Phase != string(secassess.RunnerInterrupted) || r.Box.StopWhy != secassess.StopDaemonStopped {
		t.Fatalf("%+v", r.Box)
	}
	if v := Describe(e.root, r); v.State != secassess.StateInterrupted {
		t.Fatalf("state %s", v.State)
	}
}

func TestBoxJobIsOneAtATimeWithTheLLMRedTeam(t *testing.T) {
	release := make(chan struct{})
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		<-release
		return BoxExecOut{BoxesGone: true}
	})
	if _, err := StartBox(context.Background(), e.launch(secassess.BoxSAST), e.deps); err != nil {
		t.Fatal(err)
	}
	l := e.launch(secassess.BoxSAST)
	l.RunID = "aaaaaaaaaaaaaaaa"
	if _, err := StartBox(context.Background(), l, e.deps); !errors.Is(err, ErrRunnerBusy) {
		t.Fatalf("a second job started: %v", err)
	}
	// The record shows the first as live for the shared liveness check.
	r, _ := e.runs.Get(boxRunID)
	if !e.deps.live().RunLive(r) {
		t.Fatal("the running box job is not live")
	}
	if id, ok := e.deps.live().LiveRun(); !ok || id != boxRunID {
		t.Fatalf("%q %v", id, ok)
	}
	close(release)
	waitEnded(t, e)
}

// The restart pass: a run whose owner died is cleaned up (its boxes deleted),
// marked interrupted, and reported from the checkpoint, never left running.
func TestRestartBoxFinishesARunFromTheCheckpoint(t *testing.T) {
	e := newBoxEnv(t, nil)
	procs := &processes{tokens: map[int]string{100: "boot1:100"}}
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	if _, err := PrepareRunDir(e.root, boxRunID); err != nil {
		t.Fatal(err)
	}
	run := Run{ID: boxRunID, Kind: string(secassess.BoxAssessment), ProjectRootHash: "h", ProjectName: "demo", ConfirmedAt: now, Box: &BoxRecord{
		Phase: string(secassess.RunnerRunning), Planned: []string{"sast", "secrets"}, Source: "folder", Nonce: "0123456789abcdef", StartedAt: now,
		Owner: &RunnerOwner{PID: 100, Start: "boot1:100"},
	}}
	if _, err := e.runs.Record(run, now); err != nil {
		t.Fatal(err)
	}
	_ = e.runs.Side().PutBoxRaw(boxRunID, []secassess.BoxStepRaw{{Step: secassess.BoxSecrets, Ran: true, EngineOutcome: "findings", EngineCanary: true, Findings: []secassess.BoxFinding{{Path: "app.py", RuleID: "secret.aws", Level: "error", Line: 2}}}})
	var cleaned []string
	d := e.deps
	d.PID, d.StartToken = func() int { return 200 }, procs.token
	d.Cleanup = func(ctx context.Context, id string) error { cleaned = append(cleaned, id); return nil }
	// The owner is alive: the pass leaves the run alone.
	if n := RestartBox(context.Background(), d, func(Run) string { return e.root }, now); n != 0 || len(cleaned) != 0 {
		t.Fatalf("a live owner's run was taken: %d %v", n, cleaned)
	}
	procs.set(100, "")
	if n := RestartBox(context.Background(), d, func(Run) string { return e.root }, now); n != 1 {
		t.Fatalf("finished %d", n)
	}
	if len(cleaned) != 1 || cleaned[0] != boxRunID {
		t.Fatalf("boxes not cleaned: %v", cleaned)
	}
	r, _ := e.runs.Get(boxRunID)
	if r.Box.Phase != string(secassess.RunnerInterrupted) || !r.Box.BoxesGone || r.Box.StopWhy != secassess.StopDaemonStopped {
		t.Fatalf("%+v", r.Box)
	}
	if len(r.Box.Results) != 2 || r.Box.Results[0].Step != "sast" && r.Box.Results[1].Step != "sast" {
		t.Fatalf("%+v", r.Box.Results)
	}
	var sastStatus, secretsStatus string
	for _, s := range r.Box.Results {
		switch s.Step {
		case "sast":
			sastStatus = s.Status
		case "secrets":
			secretsStatus = s.Status
		}
	}
	if sastStatus != string(secassess.BoxStatusNotRun) || secretsStatus != string(secassess.BoxStatusFound) {
		t.Fatalf("sast %s secrets %s", sastStatus, secretsStatus)
	}
	if again := RestartBox(context.Background(), d, func(Run) string { return e.root }, now); again != 0 {
		t.Fatalf("a finished run was taken again: %d", again)
	}
}

func TestBoxRecordIsBounded(t *testing.T) {
	long := strings.Repeat("x", 5000)
	b := capBox(&BoxRecord{Phase: long, Planned: make([]string, 40), Results: make([]BoxStepRec, 40), Repo: long, Nonce: long})
	if len(b.Phase) > maxField || len(b.Planned) != 16 || len(b.Results) != 16 || len(b.Repo) > maxField {
		t.Fatalf("%d %d %d", len(b.Phase), len(b.Planned), len(b.Results))
	}
	if capBox(nil) != nil {
		t.Fatal("nil grew")
	}
}

func TestWriteBoxFilesReplacesAndRemoves(t *testing.T) {
	root := t.TempDir()
	if _, err := PrepareRunDir(root, boxRunID); err != nil {
		t.Fatal(err)
	}
	if err := WriteBoxFiles(root, boxRunID, []byte("one"), []byte("{}")); err != nil {
		t.Fatal(err)
	}
	if err := WriteBoxFiles(root, boxRunID, []byte("two"), nil); err != nil {
		t.Fatal(err)
	}
	p := secassess.ResultPaths(boxRunID)
	if b, _ := ReadResult(root, p.Report, 100); string(b) != "two" {
		t.Fatalf("%q", b)
	}
	if _, err := ReadResult(root, p.SARIF, 100); err == nil {
		t.Fatal("a stale findings file survived a run with none")
	}
	if err := DeleteBoxFiles(root, boxRunID); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadResult(root, p.Report, 100); err == nil {
		t.Fatal("the report survived delete")
	}
	// A project the folder of which is a link out cannot be written through.
	outside := t.TempDir()
	link := filepath.Join(root, "evil")
	if err := os.Symlink(outside, link); err == nil {
		if err := WriteBoxFiles(link, boxRunID, []byte("x"), nil); err == nil {
			if _, serr := os.Stat(filepath.Join(outside, p.Report)); serr == nil {
				t.Fatal("wrote through a link")
			}
		}
	}
}

// A repository run has no project folder to check the places findings cite
// against: the fetched tree this machine holds (RefRoot) is the reference, and the
// job removes it when it is done.
func TestBoxJobChecksARepositoryRunAgainstTheFetchedTree(t *testing.T) {
	tree := t.TempDir()
	if err := os.WriteFile(filepath.Join(tree, "app.py"), []byte("a\nb\nc\nd\ne\nf\ng\nh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		if in.Request.RepoURL != "https://github.com/acme/app" || in.Request.Commit != strings.Repeat("a", 40) {
			t.Errorf("the request did not reach the executor: %+v", in.Request)
		}
		h.Upload(1, 16, 0)
		h.Start(secassess.BoxSAST)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Version: "1.30.1", Findings: []secassess.BoxFinding{
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 3, Message: "eval of request input"},
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 99}, // a line the tree does not have
			{Path: "ghost.py", RuleID: "python.eval-request-input", Level: "error", Line: 1},
			canaryRaw(t, in.Nonce),
		}})
		return BoxExecOut{BoxesGone: true, RefRoot: tree}
	})
	l := e.launch(secassess.BoxSAST)
	l.Request.RepoURL, l.Request.Commit = "https://github.com/acme/app", strings.Repeat("a", 40)
	if _, err := StartBox(context.Background(), l, e.deps); err != nil {
		t.Fatal(err)
	}
	r := waitEnded(t, e)
	if r.Box.Source != "repository" || r.Box.Repo != l.Request.RepoURL || r.Box.Commit != l.Request.Commit {
		t.Fatalf("%+v", r.Box)
	}
	if len(r.Box.Results) != 1 || r.Box.Results[0].Status != string(secassess.BoxStatusFound) || r.Box.Results[0].Findings != 1 {
		t.Fatalf("%+v", r.Box.Results)
	}
	rep, err := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if err != nil || strings.Contains(string(rep), "ghost.py") || !strings.Contains(string(rep), "https://github.com/acme/app") {
		t.Fatalf("%v\n%s", err, rep)
	}
	if _, err := os.Stat(tree); err == nil {
		t.Error("the fetched tree was left on this machine")
	}
}

// With no copy of the tree to check against, a repository run says so and keeps
// the findings it was handed unchecked, as a note.
func TestBoxJobSaysARepositoryRunWasNotCheckedWhenItHasNoTree(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Start(secassess.BoxSAST)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Findings: []secassess.BoxFinding{
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 3}, canaryRaw(t, in.Nonce),
		}})
		return BoxExecOut{BoxesGone: true}
	})
	l := e.launch(secassess.BoxSAST)
	l.Request.RepoURL, l.Request.Commit = "https://github.com/acme/app", strings.Repeat("b", 40)
	if _, err := StartBox(context.Background(), l, e.deps); err != nil {
		t.Fatal(err)
	}
	r := waitEnded(t, e)
	rep, _ := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if !strings.Contains(string(rep), "not checked against a local copy") {
		t.Fatalf("%v\n%s", r.Box.Results, rep)
	}
}

func TestBoxJobKeepsAModelReviewApartFromTheFindings(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Start(secassess.BoxReview)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxReview, Ran: true, Review: &secassess.BoxReviewRaw{
			Provider: "nvidia", Host: "integrate.api.nvidia.com", Model: "nvidia/x", Summary: "eval of input", KeyIsPlaceholder: true,
			Seen:  []secassess.BoxReviewSeen{{Path: "app.py", Lines: 8}},
			Cost:  secassess.BoxReviewCost{Paid: true, PromptTokens: 700, CompletionTokens: 90},
			Bytes: 16,
			Comments: []secassess.BoxReviewComment{
				{Path: "app.py", Line: 3, Severity: "high", Text: "eval runs request data."},
				{Path: "ghost.py", Line: 1, Severity: "high", Text: "a file the model was never shown"},
			},
		}})
		return BoxExecOut{BoxesGone: true}
	})
	l := e.launch(secassess.BoxReview)
	l.Request.ReviewModel, l.ReviewProfile = "nvidia:nvidia/x", "assess-review-nvidia"
	run, err := StartBox(context.Background(), l, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	if run.Box.ReviewModel != "nvidia:nvidia/x" || run.Box.ReviewProfile != "assess-review-nvidia" {
		t.Fatalf("the record does not name the model and profile: %+v", run.Box)
	}
	r := waitEnded(t, e)
	if len(r.Box.Results) != 1 {
		t.Fatalf("%+v", r.Box.Results)
	}
	s := r.Box.Results[0]
	if s.Status != string(secassess.BoxStatusReviewed) || s.Comments != 1 || s.Findings != 0 || s.Model != "nvidia/x" || s.Cost == nil || !s.Cost.Paid || s.Cost.PromptTokens != 700 {
		t.Fatalf("%+v", s)
	}
	paths := secassess.ResultPaths(boxRunID)
	rep, err := ReadResult(e.root, paths.Report, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## Model-generated review (not a scanner result)", "`app.py:3` (high, the model's rating)", "1 model comments were dropped", "Paid: nvidia bills your key"} {
		if !strings.Contains(string(rep), want) {
			t.Errorf("the report lacks %q:\n%s", want, rep)
		}
	}
	if strings.Contains(string(rep), "ghost.py") {
		t.Errorf("a comment on a file the model was not shown is in the report:\n%s", rep)
	}
	// A model's comments are not findings: no SARIF is written for a review alone.
	if _, err := ReadResult(e.root, paths.SARIF, 1<<20); err == nil {
		t.Fatal("a findings file was written for a review")
	}
	// The record carries counts and words only, never a comment's text.
	data, _ := json.Marshal(r.Box)
	if strings.Contains(string(data), "eval runs request data") || strings.Contains(string(data), "eval of input") {
		t.Errorf("the record holds the model's words: %s", data)
	}
}

// Q6a: the host's reason for refusing the request is kept in the run row and the report, with
// the key, a masked key and the placeholder replaced.
func TestBoxJobKeepsWhyTheHostRefusedInTheRowAndReportWithoutTheKey(t *testing.T) {
	const key = "nvapi-Zk3Jq9Lm0Pq2Rs4Tu6Vw8Xy1Za3Bc5Dd7Ee9Ff"
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Start(secassess.BoxReview)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxReview, Ran: true, EngineReason: "model_key_refused", Review: &secassess.BoxReviewRaw{
			Provider: "nvidia", Host: "integrate.api.nvidia.com", Model: "nvidia/x", KeyIsPlaceholder: true, HTTP: 403,
			Seen:        []secassess.BoxReviewSeen{{Path: "app.py", Lines: 8}},
			Cost:        secassess.BoxReviewCost{Paid: true},
			HostMessage: "Authorization failed for " + key + " (nvapi-Zk***...9Ff) sandhold-ph-0f1e2d3c4b5a6978",
		}})
		return BoxExecOut{BoxesGone: true}
	})
	l := e.launch(secassess.BoxReview)
	l.Request.ReviewModel, l.ReviewProfile = "nvidia:nvidia/x", "assess-review-nvidia"
	if _, err := StartBox(context.Background(), l, e.deps); err != nil {
		t.Fatal(err)
	}
	r := waitEnded(t, e)
	s := r.Box.Results[0]
	if s.Status != string(secassess.BoxStatusUnknown) || s.Reason != "model_key_refused" || s.HostHTTP != 403 || !strings.Contains(s.HostMessage, "Authorization failed") {
		t.Fatalf("%+v", s)
	}
	rep, err := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rep), "The host answered HTTP 403 and said: Authorization failed") || !strings.Contains(string(rep), "the model's host refused the key") {
		t.Errorf("the report does not say why:\n%s", rep)
	}
	data, _ := json.Marshal(r.Box)
	for _, bad := range []string{key, "Zk3Jq9", "9Ff)", "sandhold-ph-", "0f1e2d3c"} {
		if strings.Contains(string(rep), bad) || strings.Contains(string(data), bad) {
			t.Errorf("%q is in the report or the run row", bad)
		}
	}
	// The raw checkpoint of a run that refused keeps what the step handed over (already scrubbed by the runner).
	if got := ReadBoxRaw(e.runs.Side(), boxRunID); len(got) == 0 {
		t.Error("no checkpoint")
	}
}

// Q6c: a step that ran on this machine copied no file into a box, and the row still says how many
// files it read; the review's count is the files it was shown.
func TestBoxJobKeepsTheTrueFileCountOfStepsThatRanOnThisMachine(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		h.Start(secassess.BoxSecrets)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSecrets, Ran: true, EngineOutcome: "clean", EngineCanary: true, Engine: "Observer detectors", Files: 2179})
		h.Start(secassess.BoxReview)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxReview, Ran: true, Review: &secassess.BoxReviewRaw{
			Provider: "nvidia", Host: "h", Model: "nvidia/x", Summary: "fine", KeyIsPlaceholder: true,
			Seen: []secassess.BoxReviewSeen{{Path: "app.py", Lines: 8}, {Path: "b.py", Lines: 1}}, Cost: secassess.BoxReviewCost{Paid: true},
		}})
		return BoxExecOut{BoxesGone: true}
	})
	l := e.launch(secassess.BoxSecrets, secassess.BoxReview)
	l.Request.ReviewModel, l.ReviewProfile = "nvidia:nvidia/x", "assess-review-nvidia"
	if _, err := StartBox(context.Background(), l, e.deps); err != nil {
		t.Fatal(err)
	}
	r := waitEnded(t, e)
	if r.Box.Files != 0 {
		t.Errorf("no file was copied into a box: %d", r.Box.Files)
	}
	var got []string
	for _, s := range r.Box.Results {
		got = append(got, s.Step+"="+strconv.Itoa(s.Files))
	}
	if strings.Join(got, ",") != "secrets=2179,review=2" {
		t.Errorf("rows: %v", got)
	}
	rep, err := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if err != nil || !strings.Contains(string(rep), "ran its own detectors over 2179 of this project's files on this machine; no file was copied into a scan or run box") {
		t.Errorf("%v\n%s", err, rep)
	}
}

// Q6d: a folder inside the project is the run's root: it is in the record, reaches the executor, the
// places findings cite are checked against that folder, and the report says so.
func TestBoxJobUsesAFolderInsideTheProjectAsItsRoot(t *testing.T) {
	e := newBoxEnv(t, func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut {
		if in.Request.Subdir != "crates/app" || in.ProjectRoot == "" {
			t.Errorf("the executor was not told the folder: %+v", in)
		}
		h.Upload(1, 16, 0)
		h.Start(secassess.BoxSAST)
		h.Done(secassess.BoxStepRaw{Step: secassess.BoxSAST, Ran: true, EngineOutcome: "findings", EngineCanary: true, Engine: "opengrep", Version: "1.30.1", Findings: []secassess.BoxFinding{
			{Path: "main.py", RuleID: "python.eval-request-input", Level: "error", Line: 2, Message: "eval of request input"}, // in the folder
			{Path: "app.py", RuleID: "python.eval-request-input", Level: "error", Line: 3},                                    // only at the project's root
			canaryRaw(t, in.Nonce),
		}})
		return BoxExecOut{BoxesGone: true}
	})
	if err := os.MkdirAll(filepath.Join(e.root, "crates", "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.root, "crates", "app", "main.py"), []byte("a\nb\nc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l := e.launch(secassess.BoxSAST)
	l.Request.Subdir = "crates/app"
	run, err := StartBox(context.Background(), l, e.deps)
	if err != nil {
		t.Fatal(err)
	}
	if run.Box.Subdir != "crates/app" || run.Box.Source != "folder" {
		t.Fatalf("%+v", run.Box)
	}
	r := waitEnded(t, e)
	if len(r.Box.Results) != 1 || r.Box.Results[0].Findings != 1 {
		t.Fatalf("a finding that cites a place outside the folder was kept, or the one inside was dropped: %+v", r.Box.Results)
	}
	rep, err := ReadResult(e.root, secassess.ResultPaths(boxRunID).Report, 1<<20)
	if err != nil || !strings.Contains(string(rep), "the folder `crates/app` inside the project as its root") || !strings.Contains(string(rep), "main.py") || strings.Contains(string(rep), "`app.py`") {
		t.Errorf("%v\n%s", err, rep)
	}
}
