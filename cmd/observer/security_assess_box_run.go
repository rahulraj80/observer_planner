//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// security_assess_box_run.go is one box assessment, start to finish (W2): the
// boxes are made (the scan box with no network; the run box, when a step runs the
// project's code, with the profile's allow list), the files go in through the
// upload manifest, the daemon plants its per-run samples, each step runs, the
// node's own report of each box is read, and every box is deleted before Run
// returns. Every step's answer is a BoxStepRaw: what the program said, never
// what the daemon decided; the judgement (the never-clean rule) is the pure
// core's, in the job.

// boxScanEngine is one static step that runs in the scan box.
type boxScanEngine struct {
	// avail says whether the step's program can be used on this machine now.
	avail func(w *boxWire) dashapi.BoxEngine
	// run runs the step over the uploaded tree.
	run func(ctx context.Context, r *assessBoxRun, s *boxSession) dashapi.BoxStepRaw
}

// boxScanEngines are the scan-box steps by step id; each engine's file registers
// itself, so a build without an engine's module has no entry (not installed).
var boxScanEngines = map[string]boxScanEngine{}

// boxUploadBatch is how many files go in one call (the client packs each call in
// tar parts of its own).
const boxUploadBatch = 1500

// assessBoxRun is the state of one assessment.
type assessBoxRun struct {
	w     *boxWire
	in    dashapi.BoxRunIn
	h     dashapi.BoxRunHooks
	maker *boxMaker
	now   func() time.Time

	// m is the upload plan of the project's folder.
	m sandboxremote.Manifest

	scan   *boxScanState
	run    *boxRunState
	review *boxReviewState
	// flagged are the paths earlier steps reported something in (the review reads
	// them first); withheld are the paths the secrets step flagged (the review never
	// sends them).
	flagged, withheld map[string]bool
	// stop is the run's stop word ("" when every step was tried).
	stop string
	// witness and witnessJSON are the node's reports, read before each box is
	// deleted.
	witness     []dashapi.BoxWitness
	witnessJSON map[string][]byte
	boxes       []*madeBox
	// fetchAllow are the hosts the fetch box may reach (it is deleted before the
	// other boxes are made, so it is not in boxes); the report names its extra hosts.
	fetchAllow []string
	deleted    bool
	// reported: the upload hook has been called (the run box's upload is the same
	// files).
	reported bool
	// srcRoot is this machine's copy of a fetched repository (a repository run);
	// "" for a run on the project's own folder. leftover: the fetch box is not
	// confirmed deleted.
	srcRoot  string
	leftover bool
	// goModules: the tree is a Go project whose tests fetch modules (read when the run
	// box is made).
	goModules bool
}

// boxScanState is the scan box once it is made (or the reason it was not).
type boxScanState struct {
	box  *madeBox
	sess *boxSession
	// code is the closed reason every scan step reports when the box or the upload
	// failed ("" when ready).
	code string
}

// boxRunState is the run box once it is made (or the reason it was not).
type boxRunState struct {
	box  *madeBox
	sess *boxSession
	code string
}

// runBoxAssessment does a whole assessment. Its name is not "run": the hook-path invariant follows methods by name, and a method called run is one the hook command names.
func (w *boxWire) runBoxAssessment(ctx context.Context, in dashapi.BoxRunIn, h dashapi.BoxRunHooks) dashapi.BoxRunOut {
	r := &assessBoxRun{w: w, in: in, h: h, now: time.Now, witnessJSON: map[string][]byte{}}
	// A panic must not leave a box behind: the deferred delete runs on its own
	// context.
	defer func() {
		if !r.deleted {
			r.deleteAll(context.WithoutCancel(ctx))
		}
	}()
	obs, err := hostedObserverDir()
	if err == nil {
		r.maker, err = newBoxMaker(obs, w.limits(), nil)
	}
	fetchFailed := ""
	if err == nil && r.in.RepoURL != "" {
		fetchFailed = r.fetchTree(ctx)
	}
	r.planUpload(ctx, err, fetchFailed)
	r.runSteps(ctx)
	r.readWitnesses(ctx)
	gone := r.deleteAll(ctx) && !r.leftover
	return dashapi.BoxRunOut{Witness: r.witness, WitnessJSON: r.witnessJSON, StopWhy: r.stop, BoxesGone: gone, RefRoot: r.srcRoot, ExtraHosts: r.extraHostsReached()}
}

// planUpload plans the upload of the project's folder; a failure is every step's
// reason (the run goes on so each step says it was not run).
func (r *assessBoxRun) planUpload(ctx context.Context, connErr error, fetchFailed string) {
	r.scan, r.run, r.review = &boxScanState{}, &boxRunState{}, &boxReviewState{}
	if connErr != nil {
		r.scan.code, r.run.code, r.review.code = "box_failed", "box_failed", "box_failed"
		r.stop = "box_failed"
		return
	}
	if fetchFailed != "" {
		r.scan.code, r.run.code, r.review.code = fetchFailed, fetchFailed, fetchFailed
		return
	}
	var m sandboxremote.Manifest
	var err error
	if r.in.RepoURL != "" {
		m, err = boxPlanManifest(ctx, r.treeRoot(), r.w.cfg)
	} else {
		m, err = boxPlanManifestSub(ctx, r.in.Root, r.in.Subdir, r.w.cfg)
	}
	if err != nil {
		r.scan.code, r.run.code, r.review.code = "upload_failed", "upload_failed", "upload_failed"
		return
	}
	r.m = m
}

func (r *assessBoxRun) runSteps(ctx context.Context) {
	for _, step := range r.in.Steps {
		if ctx.Err() != nil {
			return
		}
		if r.h.Start != nil {
			r.h.Start(step)
		}
		started := r.now()
		var raw dashapi.BoxStepRaw
		switch spec, isScan := boxScanEngines[step]; {
		case step == string(secassess.BoxSecrets):
			raw = r.runSecrets(ctx)
		case isScan:
			raw = r.runScanStep(ctx, step, spec)
		case step == string(secassess.BoxTests) || step == string(secassess.BoxDAST):
			raw = r.runRunBoxStep(ctx, step)
		case step == string(secassess.BoxReview):
			raw = r.runReview(ctx)
		default:
			raw = boxNotRun(step, "not_installed")
		}
		raw.Step = step
		r.noteFindings(step, raw)
		// A step that ran the project's code says how long that code took (the box's
		// own making and filling are not part of it); the others, the step's time.
		if raw.Seconds == 0 && step != string(secassess.BoxTests) && step != string(secassess.BoxDAST) {
			raw.Seconds = int(r.now().Sub(started).Seconds())
		}
		if r.h.Done != nil {
			r.h.Done(raw)
		}
	}
}

// boxNotRun is a step that did not start, with its closed reason.
func boxNotRun(step, reason string) dashapi.BoxStepRaw {
	return dashapi.BoxStepRaw{Step: step, NotRunReason: reason}
}

// runScanStep makes and fills the scan box on first use and runs the step in it.
func (r *assessBoxRun) runScanStep(ctx context.Context, step string, spec boxScanEngine) dashapi.BoxStepRaw {
	s := r.scanSession(ctx)
	if s == nil {
		return boxNotRun(step, r.scan.code)
	}
	return spec.run(ctx, r, s)
}

// scanSession makes the scan box, uploads the tree and plants the samples, once.
func (r *assessBoxRun) scanSession(ctx context.Context) *boxSession {
	if r.scan.sess != nil {
		return r.scan.sess
	}
	if r.scan.code != "" {
		return nil
	}
	b, err := r.maker.create(ctx, r.in.RunID, makeSpec{
		Kind: boxKindScan, Profile: secassess.BoxProfileScan, Minutes: secassess.BoxScanMinutes, Sealed: r.in.Sealed, Tier: vocab.TierNone,
	})
	if err != nil {
		r.scan.code, r.stop = "box_failed", "box_failed"
		return nil
	}
	r.boxes = append(r.boxes, b)
	r.scan.box = b
	if r.h.Boxes != nil {
		r.h.Boxes(boxIsolationWords(b))
	}
	sess, err := newBoxSession(ctx, r.maker.client, b.id)
	if err != nil {
		r.scan.code = "box_failed"
		return nil
	}
	if err := r.uploadTree(ctx, sess, true); err != nil {
		r.scan.code = "upload_failed"
		return nil
	}
	r.scan.sess = sess
	return sess
}

// boxIsolationWords is how the node said the box runs.
func boxIsolationWords(b *madeBox) string {
	if b.Isolation != "" {
		return sandhold.TierTitle(b.Isolation)
	}
	return ""
}

// uploadTree puts the project's files and the per-run samples in the box and
// checks the count there against what was sent.
func (r *assessBoxRun) uploadTree(ctx context.Context, s *boxSession, samples bool) error {
	if err := s.mkdirs(ctx, s.L.Src); err != nil {
		return err
	}
	var batch []sandboxremote.UploadFile
	var sent int
	var total int64
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		err := s.Client.WriteFiles(ctx, s.ID, batch)
		batch = batch[:0]
		return err
	}
	for _, f := range r.m.Files {
		abs := filepath.Join(r.treeRoot(), filepath.FromSlash(f.Path))
		mode := uint32(0o644)
		if fi, err := os.Lstat(abs); err == nil && fi.Mode().Perm()&0o111 != 0 {
			mode = 0o755
		}
		batch = append(batch, sandboxremote.UploadFile{Path: path.Join(s.L.Src, f.Path), Mode: mode, Size: f.Size, Open: hostedOpenNoFollow(abs)})
		sent++
		total += f.Size
		if len(batch) >= boxUploadBatch {
			if err := flush(); err != nil {
				return err
			}
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	// The daemon's own samples, made after the project's files and named by this
	// run's random word: the project cannot have predicted the names.
	for _, step := range []secassess.BoxStep{secassess.BoxSAST, secassess.BoxIaC, secassess.BoxSCA} {
		if !samples || !r.hasStep(string(step)) {
			continue
		}
		spec, ok := secassess.BoxCanaryFor(step, r.in.Nonce)
		if !ok {
			continue
		}
		content := spec.Content
		batch = append(batch, sandboxremote.UploadFile{
			Path: path.Join(s.L.Src, spec.File), Mode: 0o644, Size: int64(len(content)),
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(content)), nil },
		})
		sent++
	}
	if err := flush(); err != nil {
		return err
	}
	out, code, err := s.Ex.Output(ctx, []string{"/bin/sh", "-c", `find "$1" -type f | wc -l`, "sh", s.L.Src}, 64)
	if err != nil || code != 0 {
		return errors.New("the box could not count the files it received")
	}
	got, _ := strconv.Atoi(strings.TrimSpace(string(out)))
	if got != sent {
		return fmt.Errorf("the box holds %d files, %d were sent", got, sent)
	}
	if r.h.Upload != nil && !r.reported {
		r.reported = true
		r.h.Upload(len(r.m.Files), total, len(r.m.Excluded))
	}
	return nil
}

func (r *assessBoxRun) hasStep(step string) bool {
	for _, s := range r.in.Steps {
		if s == step {
			return true
		}
	}
	return false
}

// readWitnesses reads the node's own report of each box (what it saw from
// outside) before the box is deleted. A report that cannot be read says so.
func (r *assessBoxRun) readWitnesses(ctx context.Context) {
	for _, b := range r.boxes {
		r.readWitness(ctx, b)
	}
}

// readWitness reads the node's report of one box and keeps what it says.
func (r *assessBoxRun) readWitness(ctx context.Context, b *madeBox) {
	w := dashapi.BoxWitness{Box: string(b.kind), Described: b.described}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	rep, err := r.maker.client.Report(rctx, b.id)
	cancel()
	if err == nil && rep != nil {
		wt := rep.Witness()
		w.Isolation, w.Network, w.Refused, w.Swapped, w.OOM, w.Read = wt.Isolation, wt.Network, wt.Refused, wt.Swapped, wt.OOM, true
		r.witnessJSON[string(b.kind)] = rep.JSON()
	}
	r.witness = append(r.witness, w)
}

// deleteAll deletes every box the run made and reports whether the node
// confirmed each one gone.
func (r *assessBoxRun) deleteAll(ctx context.Context) bool {
	r.deleted = true
	all := true
	for _, b := range r.boxes {
		if !b.delete(ctx) {
			all = false
		}
	}
	return all
}
