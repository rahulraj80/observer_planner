package secassesssvc

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/marmutapp/superbased-observer/internal/secassess"
)

// box_store.go is the node-local state of the box assessment (W2): the record a
// run carries, the checkpoint of the steps already done (so a daemon that dies
// mid-run still reports what it had), the SandHold witness the run keeps, and the
// writer of the two result files. Like the LLM red team's, it is node-local files:
// no migration, no org wire.

// The side files of a box run.
const (
	// SideBoxRaw is the steps done so far as the box returned them (BoxStepRaw,
	// one JSON array, replaced after each step). It holds findings the box
	// reported and bounded evidence; it never holds a file's contents.
	SideBoxRaw = "box-raw.json"
	// SideBoxWitness is SandHold's own report of each box, by box name, as the
	// node sent it.
	SideBoxWitness = "box-witness.json"

	maxSideBoxRaw     = 8 << 20
	maxSideBoxWitness = 1 << 20
)

// BoxStepRec is a step's row on the run record: closed words and counts, never a
// finding or a path.
type BoxStepRec struct {
	Step     string `json:"step"`
	Status   string `json:"status"`
	Reason   string `json:"reason,omitempty"`
	Findings int    `json:"findings,omitempty"`
	Ignored  int    `json:"ignored,omitempty"`
	Engine   string `json:"engine,omitempty"`
	Version  string `json:"version,omitempty"`
	Seconds  int    `json:"seconds,omitempty"`
	Exit     int    `json:"exit,omitempty"`
	HasExit  bool   `json:"has_exit,omitempty"`
	// Model, Comments and Cost are the review step's: the model that wrote it, how
	// many comments the daemon kept and what the call cost (never the comments).
	Model    string                   `json:"model,omitempty"`
	Comments int                      `json:"comments,omitempty"`
	Cost     *secassess.BoxReviewCost `json:"cost,omitempty"`
	// HostHTTP and HostMessage are what the model's host answered when it refused the
	// request: its status and a short, key-free excerpt of its error (Q6a).
	HostHTTP    int    `json:"host_http,omitempty"`
	HostMessage string `json:"host_message,omitempty"`
	// Files is how many files the step read (0 when it did not say): the true count
	// of a step that ran on this machine, where no file was copied into a box (Q6c).
	Files int `json:"files,omitempty"`
}

// BoxRecord is the part of a run the daemon's box job keeps. All fields are
// additive: a run recorded before the box assessment has none.
type BoxRecord struct {
	// Phase is the runner phase (secassess.RunnerPhase): running, ended or
	// interrupted.
	Phase string `json:"phase"`
	// Steps are the steps planned, in order; Done how many have a result; Current
	// the step going now ("" when none).
	Planned []string `json:"planned"`
	Done    int      `json:"done"`
	Current string   `json:"current,omitempty"`
	// Results are the judged steps, written when the job ends.
	Results []BoxStepRec `json:"results,omitempty"`
	// Source is "folder" or "repository"; Repo and Commit name a repository.
	Source string `json:"source"`
	Repo   string `json:"repo,omitempty"`
	Commit string `json:"commit,omitempty"`
	// Subdir is the folder inside the project the run used as its root ("" is the whole
	// project); the files the steps read, and the places findings cite, are relative to it.
	Subdir string `json:"subdir,omitempty"`
	Sealed bool   `json:"sealed,omitempty"`
	// Files, Bytes and Excluded describe the upload.
	Files    int   `json:"files,omitempty"`
	Bytes    int64 `json:"bytes,omitempty"`
	Excluded int   `json:"excluded,omitempty"`
	// ScanProfile and RunProfile are the profile names used.
	ScanProfile string `json:"scan_profile,omitempty"`
	RunProfile  string `json:"run_profile,omitempty"`
	// ReviewProfile and ReviewModel name the review box's profile and the model of
	// the review step ("provider:model"); both empty when the run has no review.
	ReviewProfile string `json:"review_profile,omitempty"`
	ReviewModel   string `json:"review_model,omitempty"`
	// ShowUSD says the developer's cost display showed dollars when the run was
	// launched (T-204); the report's review cost sentence carries a dollar figure only then.
	ShowUSD bool `json:"show_usd,omitempty"`
	// ExtraHostsOff says the extra hosts were off for this run (the person's choice or
	// the setting): every box reached only its strict list. ExtraHosts are the extra
	// hosts the run's boxes were allowed to reach, written when the job ends.
	ExtraHostsOff bool     `json:"extra_hosts_off,omitempty"`
	ExtraHosts    []string `json:"extra_hosts,omitempty"`
	// Isolation and Network are the node's words for the scan box.
	Isolation string `json:"isolation,omitempty"`
	// Nonce names this run's samples; it is the daemon's own and never leaves the
	// machine. The restart pass needs it to judge what the checkpoint holds.
	Nonce string `json:"nonce,omitempty"`
	// StopWhy is why the job ended: "" finished, "cancelled", "daemon_stopped" or
	// "box_failed".
	StopWhy string `json:"stop_why,omitempty"`
	// BoxesGone says every box the job made is confirmed deleted.
	BoxesGone bool `json:"boxes_gone,omitempty"`
	// StartedAt and EndedAt bound the job.
	StartedAt time.Time `json:"started_at"`
	EndedAt   time.Time `json:"ended_at,omitzero"`
	// Owner is the process whose job runs this record (see RunnerOwner).
	Owner *RunnerOwner `json:"owner,omitempty"`
}

// Running says the job is recorded as going.
func (b *BoxRecord) Running() bool {
	return b != nil && b.Phase == string(secassess.RunnerRunning)
}

// jobOf is whether a run's Observer-run job is recorded as going, and its owner,
// for either kind of job.
func jobOf(r Run) (running bool, owner *RunnerOwner) {
	switch {
	case r.Runner != nil:
		return r.Runner.Running(), r.Runner.Owner
	case r.Box != nil:
		return r.Box.Running(), r.Box.Owner
	}
	return false, nil
}

// capBox bounds the strings and lists of a box record.
func capBox(b *BoxRecord) *BoxRecord {
	if b == nil {
		return nil
	}
	c := *b
	for _, p := range []*string{&c.Phase, &c.Current, &c.Source, &c.Repo, &c.Commit, &c.ScanProfile, &c.RunProfile, &c.ReviewProfile, &c.ReviewModel, &c.Isolation, &c.Nonce, &c.StopWhy} {
		*p = clip(*p, maxField)
	}
	if len(c.Planned) > 16 {
		c.Planned = c.Planned[:16]
	}
	for i := range c.Planned {
		c.Planned[i] = clip(c.Planned[i], 24)
	}
	if len(c.Results) > 16 {
		c.Results = c.Results[:16]
	}
	for i := range c.Results {
		r := &c.Results[i]
		r.Step, r.Status, r.Reason, r.Engine, r.Version = clip(r.Step, 24), clip(r.Status, 24), clip(r.Reason, 60), clip(r.Engine, 40), clip(r.Version, 40)
		r.Model = clip(r.Model, 80)
	}
	if c.Owner != nil {
		o := *c.Owner
		o.Start = clip(o.Start, maxField)
		c.Owner = &o
	}
	return &c
}

// BoxPhaseOf is the phase of a run for the state derivation: "" for a run that is
// not a box job.
func BoxPhaseOf(r Run) secassess.RunnerPhase {
	if r.Box == nil {
		return ""
	}
	return secassess.RunnerPhase(r.Box.Phase)
}

// ---- the checkpoint and the witness ----

// PutBoxRaw replaces a run's checkpoint with the steps done so far.
func (d *SideData) PutBoxRaw(runID string, raw []secassess.BoxStepRaw) error {
	if d == nil || d.dir == "" {
		return nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("secassesssvc.SideData.PutBoxRaw: %w", err)
	}
	return d.Put(runID, SideBoxRaw, data)
}

// ReadBoxRaw reads a run's checkpoint; a missing or unreadable file reads as
// none (the run then reports every step as not run).
func ReadBoxRaw(side *SideData, runID string) []secassess.BoxStepRaw {
	data, ok := side.Get(runID, SideBoxRaw)
	if !ok {
		return nil
	}
	var raw []secassess.BoxStepRaw
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	return raw
}

// PutBoxWitness keeps SandHold's report of each box (by name: "scan", "run").
func (d *SideData) PutBoxWitness(runID string, reports map[string]json.RawMessage) error {
	if d == nil || d.dir == "" || len(reports) == 0 {
		return nil
	}
	data, err := json.Marshal(reports)
	if err != nil {
		return fmt.Errorf("secassesssvc.SideData.PutBoxWitness: %w", err)
	}
	if len(data) > maxSideBoxWitness {
		return ErrSideTooLarge
	}
	return d.Put(runID, SideBoxWitness, data)
}

// ReadBoxWitness reads the kept reports.
func ReadBoxWitness(side *SideData, runID string) map[string]json.RawMessage {
	data, ok := side.Get(runID, SideBoxWitness)
	if !ok {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	return m
}

// ---- the result files ----

// WriteBoxFiles writes report.md and, when there is one, findings.sarif into the
// run folder under the project root (PrepareRunDir made it). Both go through
// os.Root with O_CREATE|O_EXCL and mode 0600; a file already there (a second pass
// of the same run) is removed first, because for this kind the files are
// Observer's own. A run with no SARIF removes a stale one.
func WriteBoxFiles(projectRoot, runID string, report, sarif []byte) error {
	p := secassess.ResultPaths(runID)
	if p.Dir == "" || projectRoot == "" {
		return ErrSideRun
	}
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return fmt.Errorf("secassesssvc.WriteBoxFiles: %w", err)
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Stat(p.Dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("secassesssvc.WriteBoxFiles: the run folder is not there: %w", ErrProbeRun)
	}
	write := func(rel string, data []byte) error {
		if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if data == nil {
			return nil
		}
		fh, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, werr := fh.Write(data)
		cerr := fh.Close()
		return errors.Join(werr, cerr)
	}
	if err := errors.Join(write(p.SARIF, sarif), write(p.Report, report)); err != nil {
		return fmt.Errorf("secassesssvc.WriteBoxFiles: %w", err)
	}
	return nil
}

// DeleteBoxFiles removes a box run's result files from its run folder (what
// delete-data does beside deleting the side data).
func DeleteBoxFiles(projectRoot, runID string) error {
	p := secassess.ResultPaths(runID)
	if p.Dir == "" || projectRoot == "" {
		return nil
	}
	root, err := os.OpenRoot(projectRoot)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	var errs []error
	for _, rel := range []string{p.Report, p.SARIF} {
		if err := root.Remove(rel); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("secassesssvc.DeleteBoxFiles: %w", err)
	}
	return nil
}
