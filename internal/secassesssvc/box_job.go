package secassesssvc

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// box_job.go is the box assessment's job (W2): Observer's own run of a project's
// scan in hosted SandHold boxes. It shares the node's one runner slot with the
// LLM red team (Runners: one Observer-run job per node), the owner and restart
// pattern, and the single record. Everything that touches a box or an engine is
// behind BoxDeps.Execute (the cmd layer owns it); this file owns the record, the
// single-flight claim, the checkpoint after every step, and the end: the trust
// path (secassess.BoxAssemble), the two result files, and the restart pass that
// finishes a run whose daemon died.

// ErrBoxStopped is the cancel cause of the developer's Stop of a box job (the
// registry's ErrRunnerStopped).
var ErrBoxStopped = ErrRunnerStopped

// BoxLaunch is one run to start: the validated request and the choices the plan
// showed.
type BoxLaunch struct {
	RunID           string
	ProjectRoot     string
	ProjectRootHash string
	ProjectName     string
	// Request is the normalized request and Steps the steps that will run;
	// Skipped are the selected steps that will not, each recorded as not run.
	Request secassess.BoxRequest
	Steps   []secassess.BoxStep
	Skipped []secassess.BoxSkip
	// ScanProfile and RunProfile name the profiles used.
	ScanProfile, RunProfile string
	// ReviewProfile names the review box's profile ("" when the run has no review).
	ReviewProfile string
	// ShowUSD says the developer's cost display shows dollars (T-204); false is token
	// usage, the safe default.
	ShowUSD bool
	// Reported and Tenancy are the audit routing the run record keeps.
	Reported bool
	Tenancy  string
	Now      time.Time
}

// BoxExecIn is what the cmd layer's Execute is handed.
type BoxExecIn struct {
	RunID       string
	ProjectRoot string
	Request     secassess.BoxRequest
	Steps       []secassess.BoxStep
	// Nonce names this run's samples (lowercase hex, 16 characters).
	Nonce string
}

// BoxHooks are what Execute calls as it goes.
type BoxHooks struct {
	// Start says a step began; Done hands over a finished step (it is checkpointed
	// at once).
	Start func(step secassess.BoxStep)
	Done  func(raw secassess.BoxStepRaw)
	// Upload reports the upload's counts once the files are listed.
	Upload func(files int, bytes int64, excluded int)
	// Boxes reports the isolation words of the scan box.
	Boxes func(isolation string)
}

// BoxExecOut is what Execute returns.
type BoxExecOut struct {
	// Witness and WitnessJSON are SandHold's report of each box.
	Witness     []secassess.BoxWitness
	WitnessJSON map[string]json.RawMessage
	// StopWhy is "" when every step was tried, else "cancelled", "daemon_stopped"
	// or "box_failed".
	StopWhy string
	// BoxesGone says every box the job made is confirmed deleted.
	BoxesGone bool
	// RefRoot is this machine's copy of a fetched repository's files; the reference
	// check reads it and FinishBox removes it. "" for a run on the project's folder.
	RefRoot string
	// ExtraHosts are the extra hosts the run's boxes were allowed to reach, for the
	// report (secassess/box_hosts.go).
	ExtraHosts []secassess.BoxExtraHost
}

// BoxDeps are the injected ports of the job.
type BoxDeps struct {
	Runs    *Store
	Runners *Runners
	// Execute does everything that touches a box and an engine. It must delete the
	// boxes it made before it returns, whatever ctx says (it is handed a context
	// that ends with Stop or the daemon's stop and must clean up on a context of
	// its own).
	Execute func(ctx context.Context, in BoxExecIn, h BoxHooks) BoxExecOut
	// Cleanup deletes any box of a run that the record says may still exist (the
	// restart pass). It returns nil when none is left.
	Cleanup func(ctx context.Context, runID string) error
	// Redact is the redactor every box text goes through; nil applies none.
	Redact func(string) string
	// OnEnd is called once after the job ended and its result was written (the
	// content-free audit row). It is not called for a run the restart pass
	// finished.
	OnEnd func(ctx context.Context, run Run)
	Logf  func(msg string, kv ...any)
	// Now is the clock; PID and StartToken name the owner as LLMRTDeps does.
	Now        func() time.Time
	PID        func() int
	StartToken func(pid int) (string, bool)
	// Nonce returns the run's sample word (16 lowercase hex characters); nil reads
	// crypto/rand.
	Nonce func() string
}

func (d BoxDeps) now() time.Time {
	if d.Now != nil {
		return d.Now().UTC()
	}
	return time.Now().UTC()
}

// live is the dependency set the single-flight and owner checks share with the
// LLM red team.
func (d BoxDeps) live() LLMRTDeps {
	return LLMRTDeps{Runs: d.Runs, Runners: d.Runners, PID: d.PID, StartToken: d.StartToken}
}

func (d BoxDeps) nonce() string {
	if d.Nonce != nil {
		return d.Nonce()
	}
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// StartBox records the run, claims the node's one runner slot and starts the job
// on its own goroutine under a context derived from parent (the daemon's own: a
// daemon stop cancels it). The run is recorded with phase "running" before any
// box is made, so a run never exists unrecorded and never reads running after its
// daemon died (RestartBox fixes it).
func StartBox(parent context.Context, l BoxLaunch, d BoxDeps) (Run, error) {
	if d.Runs == nil || d.Runners == nil || d.Execute == nil {
		return Run{}, errors.New("secassesssvc.StartBox: the job has no run record, registry or executor")
	}
	ctx, job, err := d.Runners.claim(parent, l.RunID)
	if err != nil {
		return Run{}, err
	}
	started := false
	defer func() {
		if !started {
			d.Runners.release(job)
		}
	}()
	if err := d.Runs.CanRecord(); err != nil {
		return Run{}, fmt.Errorf("secassesssvc.StartBox: %w", err)
	}
	cleanup, err := PrepareRunDir(l.ProjectRoot, l.RunID)
	if err != nil {
		return Run{}, fmt.Errorf("secassesssvc.StartBox: %w", err)
	}
	now := l.Now
	if now.IsZero() {
		now = d.now()
	}
	now = now.UTC()
	rec := &BoxRecord{
		Phase: string(secassess.RunnerRunning), Source: "folder", Sealed: l.Request.Sealed, Nonce: d.nonce(),
		ScanProfile: l.ScanProfile, RunProfile: l.RunProfile, ReviewProfile: l.ReviewProfile, ShowUSD: l.ShowUSD, StartedAt: now,
		ExtraHostsOff: l.Request.NoExtraHosts,
	}
	if l.ReviewProfile != "" {
		rec.ReviewModel = l.Request.ReviewModel
	}
	if l.Request.RepoURL != "" {
		rec.Source, rec.Repo, rec.Commit = "repository", l.Request.RepoURL, l.Request.Commit
	} else {
		rec.Subdir = l.Request.Subdir
	}
	for _, s := range l.Steps {
		rec.Planned = append(rec.Planned, string(s))
	}
	rec.Owner = d.live().owner()
	run := Run{
		ID: l.RunID, Kind: string(secassess.BoxAssessment), ProjectRootHash: l.ProjectRootHash, ProjectName: l.ProjectName,
		ConfirmedAt: now, Reported: l.Reported, Tenancy: l.Tenancy, PromptVersion: "box.1", Audit: string(secassess.AuditNotAudited), Box: rec,
	}
	live := d.live()
	saved, err := d.Runs.RecordGuarded(run, now, func(existing []Run) error {
		for _, r := range existing {
			if live.runLive(r) {
				return ErrRunnerBusy
			}
		}
		return nil
	})
	if err != nil {
		cleanup()
		if errors.Is(err, ErrRunnerBusy) {
			return Run{}, ErrRunnerBusy
		}
		return Run{}, fmt.Errorf("secassesssvc.StartBox: %w", err)
	}
	// The steps that will not run are on the checkpoint from the start, so every
	// ending (a finish, a stop, a restart) reports them.
	var raw []secassess.BoxStepRaw
	for _, sk := range l.Skipped {
		raw = append(raw, secassess.BoxStepRaw{Step: sk.Step, NotRunReason: sk.Code})
	}
	_ = d.Runs.Side().PutBoxRaw(l.RunID, raw)
	job.planned.Store(int64(len(l.Steps)))
	started = true
	go func() {
		defer d.Runners.release(job)
		runBox(ctx, job, l, saved, raw, d)
	}()
	return saved, nil
}

// runBox is the goroutine's body: execute, checkpoint each step, finish.
func runBox(ctx context.Context, job *runnerJob, l BoxLaunch, rec Run, raw []secassess.BoxStepRaw, d BoxDeps) {
	var mu sync.Mutex
	save := func() {
		mu.Lock()
		cp := append([]secassess.BoxStepRaw(nil), raw...)
		mu.Unlock()
		if err := d.Runs.Side().PutBoxRaw(l.RunID, cp); err != nil && d.Logf != nil {
			d.Logf("security assessments: the box checkpoint was not written", "error", err.Error())
		}
	}
	mutate := func(fn func(b *BoxRecord)) {
		_, _, _ = d.Runs.Mutate(l.RunID, func(r *Run) error {
			if r.Box != nil {
				fn(r.Box)
			}
			return nil
		})
	}
	hooks := BoxHooks{
		Start: func(step secassess.BoxStep) { mutate(func(b *BoxRecord) { b.Current = string(step) }) },
		Done: func(s secassess.BoxStepRaw) {
			mu.Lock()
			raw = append(raw, s)
			n := 0
			for _, r := range raw {
				if r.Ran || r.NotRunReason != "" {
					n++
				}
			}
			mu.Unlock()
			job.sent.Store(int64(n))
			save()
			mutate(func(b *BoxRecord) { b.Done, b.Current = n, "" })
		},
		Upload: func(files int, bytes int64, excluded int) {
			mutate(func(b *BoxRecord) { b.Files, b.Bytes, b.Excluded = files, bytes, excluded })
		},
		Boxes: func(isolation string) { mutate(func(b *BoxRecord) { b.Isolation = isolation }) },
	}
	out := d.Execute(ctx, BoxExecIn{RunID: l.RunID, ProjectRoot: l.ProjectRoot, Request: l.Request, Steps: l.Steps, Nonce: rec.Box.Nonce}, hooks)
	stop := out.StopWhy
	if stop == "" && ctx.Err() != nil {
		stop = secassess.StopCancelled
		if !errors.Is(context.Cause(ctx), ErrRunnerStopped) {
			stop = secassess.StopDaemonStopped
		}
	}
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	// The hooks moved the record on while the job ran (the upload's counts, the
	// isolation words): the result is built from the record as it is now.
	if cur, ok := d.Runs.Get(l.RunID); ok && cur.Box != nil {
		rec = cur
	}
	mu.Lock()
	final := append([]secassess.BoxStepRaw(nil), raw...)
	mu.Unlock()
	updated, err := FinishBox(fctx, d, l.ProjectRoot, rec, final, out, stop, stop == secassess.StopDaemonStopped, d.now())
	if err != nil && d.Logf != nil {
		d.Logf("security assessments: the box assessment result was not written", "error", err.Error())
	}
	if d.OnEnd != nil {
		d.OnEnd(fctx, updated)
	}
}

// FinishBox is the end of a job and the whole of the restart pass: it judges what
// the box returned (the trust path), writes report.md and findings.sarif into the
// run folder, keeps the witness, and moves the record to its final phase. Planned
// steps with no result read as not run, with the reason the job ended for.
func FinishBox(ctx context.Context, d BoxDeps, projectRoot string, run Run, raw []secassess.BoxStepRaw, out BoxExecOut, stopWhy string, interrupted bool, now time.Time) (Run, error) {
	b := run.Box
	if b == nil {
		return run, errors.New("secassesssvc.FinishBox: the run is not a box job")
	}
	now = now.UTC()
	have := map[secassess.BoxStep]bool{}
	for _, r := range raw {
		have[r.Step] = true
	}
	why := stopWhy
	if why == "" {
		why = "not_run"
	}
	for _, p := range b.Planned {
		if s := secassess.BoxStep(p); !have[s] {
			raw = append(raw, secassess.BoxStepRaw{Step: s, NotRunReason: why})
		}
	}
	redact := d.Redact
	var check func(secassess.BoxFinding) bool
	refRoot := ""
	switch {
	case b.Source == "folder":
		refRoot = projectRoot
		if projectRoot != "" && b.Subdir != "" {
			// The steps read the folder the run was told to use, so the places findings cite
			// are checked against it.
			refRoot = filepath.Join(projectRoot, filepath.FromSlash(b.Subdir))
		}
	case out.RefRoot != "":
		refRoot = out.RefRoot
		defer func() { _ = os.RemoveAll(out.RefRoot) }()
	}
	if refRoot != "" {
		if rc, err := NewRefChecker(refRoot, now.Add(time.Minute), time.Now); err == nil {
			defer rc.Close()
			check = func(f secassess.BoxFinding) bool {
				if f.Line == 0 {
					_, _, st := rc.Lines(f.Path, 1, 1)
					return st != secassess.LookupMissing
				}
				_, total, st := rc.Lines(f.Path, f.Line, f.Line)
				switch st {
				case secassess.LookupMissing:
					return false
				case secassess.LookupOK:
					return f.Line <= total
				}
				return true // a read budget used up proves nothing about the place
			}
		}
	}
	steps := secassess.BoxAssemble(secassess.BoxAssembleIn{Raw: raw, Nonce: b.Nonce, Check: check, Redact: redact})
	if check == nil {
		for i := range steps {
			if st := steps[i].Status; st == secassess.BoxStatusFound || st == secassess.BoxStatusNoneReported {
				steps[i].Notes = append(steps[i].Notes, "the places findings cite were not checked against a local copy of the files")
			}
		}
	}
	doc := secassess.BoxDoc{
		RunID: run.ID, Project: run.ProjectName, Source: b.Source, Repo: b.Repo, Commit: b.Commit,
		Subdir: b.Subdir, Files: b.Files, Bytes: b.Bytes, Excluded: b.Excluded, Sealed: b.Sealed, Steps: steps, Witness: out.Witness,
		Started: b.StartedAt, Ended: now, StopWhy: stopWhy, Interrupted: interrupted, BoxesDeleted: out.BoxesGone, ShowUSD: b.ShowUSD,
		ExtraHosts: out.ExtraHosts, ExtraHostsOff: b.ExtraHostsOff,
	}
	md := secassess.BoxReportMarkdown(doc, redact)
	sarif, _ := secassess.BoxSARIF(steps)
	var werr error
	if projectRoot != "" {
		werr = WriteBoxFiles(projectRoot, run.ID, []byte(md), sarif)
	} else {
		werr = ErrAbsent // the project's folder is gone: the record still ends
	}
	if len(out.WitnessJSON) > 0 {
		_ = d.Runs.Side().PutBoxWitness(run.ID, out.WitnessJSON)
	}
	phase := secassess.RunnerEnded
	if interrupted {
		phase = secassess.RunnerInterrupted
	}
	recs := make([]BoxStepRec, 0, len(steps))
	for _, s := range steps {
		rec := BoxStepRec{
			Step: string(s.Step), Status: string(s.Status), Reason: s.Reason, Findings: len(s.Findings), Ignored: s.Ignored,
			Engine: s.Engine, Version: s.Version, Seconds: s.Seconds, Exit: s.Exit, HasExit: s.HasExit,
		}
		if s.Review != nil {
			cost := s.Review.Cost
			rec.Model, rec.Comments, rec.Cost = s.Review.Model, len(s.Review.Comments), &cost
			rec.HostHTTP, rec.HostMessage = s.Review.HTTP, s.Review.HostMessage
			rec.Files = len(s.Review.Seen)
		} else {
			rec.Files = s.Files
		}
		recs = append(recs, rec)
	}
	updated, found, uerr := d.Runs.Mutate(run.ID, func(r *Run) error {
		if r.Box == nil {
			return nil
		}
		r.Box.Phase, r.Box.StopWhy, r.Box.EndedAt, r.Box.Current = string(phase), stopWhy, now, ""
		r.Box.Results, r.Box.BoxesGone = recs, out.BoxesGone
		r.Box.Done = len(recs)
		r.Box.ExtraHosts = boxHostNames(out.ExtraHosts)
		r.EndedAt = now
		if stopWhy == secassess.StopCancelled {
			r.EndWhy = secassess.EndStopped
		}
		return nil
	})
	if !found && uerr == nil {
		uerr = errors.New("the run is no longer recorded")
	}
	if uerr != nil {
		return run, fmt.Errorf("secassesssvc.FinishBox: %w", errors.Join(werr, uerr))
	}
	if werr != nil {
		return updated, fmt.Errorf("secassesssvc.FinishBox: %w", werr)
	}
	return updated, nil
}

// RestartBox is the restart pass: a run whose record says its box job is running
// and whose job is not going (its owner process stopped or died; a job another
// live process owns is left alone) has its boxes deleted, is marked interrupted
// and gets its result from the checkpoint. It reports how many runs it finished.
// rootOf resolves a run's project folder ("" when it is gone). A run is never
// left reading "running" after its daemon died, and a box is never left behind
// unseen.
func RestartBox(ctx context.Context, d BoxDeps, rootOf func(Run) string, now time.Time) int {
	live := d.live()
	n := 0
	for _, r := range d.Runs.All() {
		if r.Box == nil || !r.Box.Running() || live.runLive(r) {
			continue
		}
		out := BoxExecOut{}
		if d.Cleanup != nil {
			if err := d.Cleanup(ctx, r.ID); err != nil {
				if d.Logf != nil {
					d.Logf("security assessments: a box of an interrupted run could not be deleted", "error", err.Error())
				}
			} else {
				out.BoxesGone = true
			}
		}
		root := ""
		if rootOf != nil {
			root = rootOf(r)
		}
		raw := ReadBoxRaw(d.Runs.Side(), r.ID)
		if _, err := FinishBox(ctx, d, root, r, raw, out, secassess.StopDaemonStopped, true, now); err != nil && d.Logf != nil {
			d.Logf("security assessments: an interrupted box run was not finished", "error", err.Error())
		}
		n++
	}
	return n
}

// boxHostNames are the names of the extra hosts a run allowed, for its record.
func boxHostNames(hosts []secassess.BoxExtraHost) []string {
	var out []string
	for _, e := range hosts {
		out = append(out, e.Host)
	}
	return out
}
