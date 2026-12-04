//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

// security_assess_box_lifecycle.go makes and deletes the boxes of one box
// assessment (W2). It uses the terminals' own state: a teardown record written
// BEFORE the create call and moved with the vendor's answers (so a killed daemon
// leaves the truth behind and `observer sandbox hosted` lists a leftover), and
// the daily box-minute ledger (reserve before the create, settle at the delete).
// A record is named <run id>-scan, -run, -fetch or -review; its box carries the same word
// as its label, so a create whose answer was lost is found by label and deleted.

// boxKind names the two boxes.
type boxKind string

const (
	boxKindScan boxKind = "scan"
	boxKindRun  boxKind = "run"
	// boxKindFetch is the third box of a repository run: it fetches the commit.
	boxKindFetch boxKind = "fetch"
	// boxKindReview is the box of the model review (W3): its profile links the model's
	// key, bound to the model's host.
	boxKindReview boxKind = "review"
)

// boxRecordID is a box's teardown record name (and label value).
func boxRecordID(runID string, k boxKind) string { return runID + "-" + string(k) }

// boxMaker is the connection to the node for one assessment.
type boxMaker struct {
	obsDir string
	cfg    boxLimits
	client *sandhold.Box
	cred   sandboxremote.Credential
	now    func() time.Time
}

// boxLimits are the box-minute limits in force ([terminal.sandbox.hosted]).
type boxLimits struct {
	Provider      string
	DailyMinutes  int
	MaxRunMinutes int
}

// madeBox is one live box and what its record needs to end it.
type madeBox struct {
	maker   *boxMaker
	kind    boxKind
	id      string
	rec     sandboxremote.Record
	started time.Time
	// Isolation and Network are the words the node said the box got; described is
	// how it says the box runs.
	Isolation, Network, described string
	// allow are the hosts the node said the box may reach (nil when it did not say).
	allow []string
}

// newBoxMaker opens the connection with this machine's SandHold credential.
func newBoxMaker(obsDir string, lim boxLimits, now func() time.Time) (*boxMaker, error) {
	v, err := hostedVendorArg(sandboxremote.VendorSandHold)
	if err != nil {
		return nil, err
	}
	cred, err := hostedResolveCredential(obsDir, v)
	if err != nil {
		return nil, err
	}
	if err := sandboxremote.CheckBinding(cred, v, cred.Endpoint); err != nil {
		return nil, err
	}
	b, err := sandhold.NewBox(cred.Endpoint, cred.Get(sandhold.EnvKey))
	if err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	lim.Provider = sandboxremote.VendorSandHold
	return &boxMaker{obsDir: obsDir, cfg: lim, client: b, cred: cred, now: now}, nil
}

// makeSpec is the part of a create the caller chooses.
type makeSpec struct {
	Kind    boxKind
	Profile string
	Minutes int
	Sealed  bool
	// Tier is the network tier: none for the scan box, internet for the run box (the
	// profile's allow list is what its network is; the tier only lets the node say
	// limited).
	Tier vocab.Tier
	// WithoutHosts are hosts of the profile's network this box leaves out (the extra
	// hosts that are off or do not apply, secassess.BoxHostPlan.Drop).
	WithoutHosts []string
}

// create reserves the minutes, writes the intent, makes the box and records its
// id. A refused or lost create settles or deletes as the terminals' does.
func (m *boxMaker) create(ctx context.Context, runID string, s makeSpec) (*madeBox, error) {
	recID := boxRecordID(runID, s.Kind)
	now := m.now()
	minutes := s.Minutes
	if err := hostedUpdateLedger(m.obsDir, now, func(l *sandboxremote.Ledger) error {
		got, err := sandboxremote.PlanTimeout(minutes, m.cfg.DailyMinutes, l.Used(m.cfg.Provider, sandboxremote.DayOf(now)))
		if err != nil {
			return err
		}
		minutes = got
		l.Reserve(m.cfg.Provider, sandboxremote.DayOf(now), recID, minutes)
		return nil
	}); err != nil {
		return nil, err
	}
	rec := sandboxremote.NewIntent(recID, m.cfg.Provider, m.cred.Endpoint, sandboxremote.RegionSandHoldNode, recID, now, time.Duration(minutes)*time.Minute)
	// The daemon's own pid: while it lives the box is not a leftover; once it is
	// gone the leftover list (and the restart pass) may delete it.
	rec.Extra = map[string]string{hostedHelperPIDKey: strconv.Itoa(os.Getpid())}
	if err := hostedSaveRecord(m.obsDir, rec); err != nil {
		m.settleNone(recID)
		return nil, fmt.Errorf("record the create intent: %w", err)
	}
	class := vocab.ClassHWVM
	if s.Sealed {
		class = vocab.ClassUserspaceKernel
	}
	info, err := m.client.Create(ctx, sandboxremote.BoxSpec{
		RunID: recID, Labels: map[string]string{sandboxremote.LabelKey: recID}, Template: s.Profile,
		TimeoutSeconds: minutes * 60, Tier: s.Tier, Isolation: class, WithoutHosts: s.WithoutHosts, ReadAllow: true,
	})
	switch {
	case errors.Is(err, sandboxremote.ErrCreateUnknown):
		_ = rec.Apply(sandboxremote.EvCreateLost)
		_ = hostedSaveRecord(m.obsDir, rec)
		m.resolveLost(context.WithoutCancel(ctx), &rec)
		return nil, fmt.Errorf("the create answer was lost; any box made under this run's label was deleted: %w", err)
	case err != nil:
		_ = rec.Apply(sandboxremote.EvCreateFailed)
		_ = hostedRemoveRecord(m.obsDir, rec)
		m.settleNone(recID)
		return nil, fmt.Errorf("create the %s box: %w", s.Kind, err)
	}
	rec.VendorID = info.ID
	for k, v := range info.Extra {
		if k != hostedHelperPIDKey {
			rec.Extra[k] = v
		}
	}
	_ = rec.Apply(sandboxremote.EvCreateOK)
	if err := hostedSaveRecord(m.obsDir, rec); err != nil {
		// The box exists and its id is not on disk: delete it now.
		_ = hostedDeleteConfirmed(context.WithoutCancel(ctx), m.client, info.ID)
		m.settleNone(recID)
		return nil, fmt.Errorf("record the box id: %w", err)
	}
	mb := &madeBox{maker: m, kind: s.Kind, id: info.ID, rec: rec, started: now, Isolation: info.Extra["isolation"], Network: info.Extra["network"], described: info.Described}
	if a := info.Extra["allow"]; a != "" {
		mb.allow = strings.Split(a, ",")
	}
	return mb, nil
}

// delete ends the box and confirms it is gone, then removes the record and
// settles the ledger to the minutes it ran. It reports whether the box is
// confirmed gone; when it is not, the record stays (the leftover list shows it)
// and the box stops at its own timeout.
func (b *madeBox) delete(ctx context.Context) bool {
	m := b.maker
	_ = b.rec.Apply(sandboxremote.EvDeleteSent)
	_ = hostedSaveRecord(m.obsDir, b.rec)
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	defer cancel()
	if err := hostedDeleteConfirmed(dctx, m.client, b.id); err != nil {
		_ = b.rec.Apply(sandboxremote.EvDeleteFailed)
		b.rec.LastError = sandboxremote.Redact(err.Error(), m.cred.Secrets())
		_ = hostedSaveRecord(m.obsDir, b.rec)
		return false
	}
	_ = b.rec.Apply(sandboxremote.EvDeleteConfirm)
	_ = hostedRemoveRecord(m.obsDir, b.rec)
	ran := m.now().Sub(b.started)
	_ = hostedUpdateLedger(m.obsDir, m.now(), func(l *sandboxremote.Ledger) error {
		l.Settle(b.rec.RunID, ran)
		return nil
	})
	return true
}

// resolveLost lists the label of a create whose answer was lost: a box found is
// deleted (it never started work), none found ends the record.
func (m *boxMaker) resolveLost(ctx context.Context, rec *sandboxremote.Record) {
	list, err := m.client.ListByLabel(ctx, sandboxremote.LabelKey, rec.RunID)
	if err != nil {
		return // the record stays create_lost: the leftover list shows it
	}
	for _, b := range list {
		if derr := hostedDeleteConfirmed(ctx, m.client, b.ID); derr != nil {
			return
		}
	}
	_ = rec.Apply(sandboxremote.EvNotFound)
	_ = hostedRemoveRecord(m.obsDir, *rec)
	_ = hostedUpdateLedger(m.obsDir, m.now(), func(l *sandboxremote.Ledger) error {
		l.Settle(rec.RunID, 0)
		return nil
	})
}

// settleNone settles a reservation to nothing (no box was made).
func (m *boxMaker) settleNone(recID string) {
	_ = hostedUpdateLedger(m.obsDir, m.now(), func(l *sandboxremote.Ledger) error {
		l.Settle(recID, 0)
		return nil
	})
}

// boxCleanup deletes every box a run's records name (the restart pass): each
// record goes through the terminals' own leftover delete, which finds a lost
// create by label and removes the record once the node confirms. Nil when none is
// left.
func boxCleanup(ctx context.Context, obsDir, runID string) error {
	var errs []error
	removeBoxSrc(runID)
	for _, rec := range hostedLoadRecords(obsDir) {
		if rec.RunID != boxRecordID(runID, boxKindScan) && rec.RunID != boxRecordID(runID, boxKindRun) && rec.RunID != boxRecordID(runID, boxKindFetch) && rec.RunID != boxRecordID(runID, boxKindReview) {
			continue
		}
		if err := hostedDeleteLeftover(ctx, obsDir, rec.RunID); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", strings.TrimPrefix(rec.RunID, runID+"-"), err))
		}
	}
	return errors.Join(errs...)
}
