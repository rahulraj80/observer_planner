//go:build !sbo_omit_security && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/sandboxremote"
	vocab "github.com/marmutapp/superbased-observer/internal/sandboxvocab"
)

// security_assess_box_lifecycle_test.go pins the box's own lifecycle at the maker, below
// the run: what a create reserves and writes, what a refused or a lost create leaves, and
// what the restart pass's cleanup deletes (every kind of box of one run, the copy of a
// fetched repository, and nothing of another run).

// lifecycleMaker is a maker over the fake node of a machine with the box assessment on.
func lifecycleMaker(t *testing.T) (*boxE2E, *boxMaker) {
	t.Helper()
	e := newBoxE2E(t, "box_enabled = true\n", nil)
	m := &boxMaker{
		obsDir: e.obs, dailyMinutes: 200, now: time.Now,
		conn: boxConn{Client: e.node, Provider: sandboxremote.VendorE2B, Endpoint: "https://api.e2b.app", Region: "us-west-1"},
	}
	return e, m
}

func ledgerEntryOf(t *testing.T, obs, recID string) (sandboxremote.LedgerEntry, bool) {
	t.Helper()
	raw, err := os.ReadFile(hostedLedgerPath(obs))
	if err != nil {
		return sandboxremote.LedgerEntry{}, false
	}
	var l sandboxremote.Ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	for _, en := range l.Entries {
		if en.RunID == recID {
			return en, true
		}
	}
	return sandboxremote.LedgerEntry{}, false
}

func TestBoxLifecycleReservesRecordsAndSettles(t *testing.T) {
	e, m := lifecycleMaker(t)
	const run = "3fa9c2d17b0e4a56"
	b, err := m.create(context.Background(), run, makeSpec{Kind: boxKindScan, Minutes: 15})
	if err != nil {
		t.Fatal(err)
	}
	recID := boxRecordID(run, boxKindScan)
	if en, ok := ledgerEntryOf(t, e.obs, recID); !ok || en.Minutes != 15 || en.Settled {
		t.Errorf("reserved: %+v %v", en, ok)
	}
	recs := hostedLoadRecords(e.obs)
	if len(recs) != 1 || recs[0].RunID != recID || recs[0].VendorID != b.id || recs[0].Extra[hostedHelperPIDKey] == "" {
		t.Fatalf("records: %+v", recs)
	}
	if got := e.node.boxes[b.id].spec; got.Tier != vocab.TierNone || got.FromProfile {
		t.Errorf("a scan box was asked for %+v: it has no profile and no network", got)
	}
	if !b.delete(context.Background()) {
		t.Fatal("the box was not confirmed gone")
	}
	if recs := hostedLoadRecords(e.obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if en, ok := ledgerEntryOf(t, e.obs, recID); !ok || !en.Settled || en.Minutes > 1 {
		t.Errorf("settled: %+v %v", en, ok)
	}
	if !e.node.boxes[b.id].deleted {
		t.Error("the node still holds the box")
	}
}

func TestBoxLifecycleABoxFromAProfileNeedsTheHostsItMayReach(t *testing.T) {
	e, m := lifecycleMaker(t)
	_, err := m.create(context.Background(), "3fa9c2d17b0e4a56", makeSpec{Kind: boxKindFetch, Minutes: 10, Profile: "assess-fetch"})
	if err == nil || !strings.Contains(err.Error(), "no hosts") {
		t.Fatalf("a profile box asked for no hosts: %v", err)
	}
	if e.node.created.Load() != 0 {
		t.Error("a box was made for no hosts")
	}
	if recs := hostedLoadRecords(e.obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if _, ok := ledgerEntryOf(t, e.obs, boxRecordID("3fa9c2d17b0e4a56", boxKindFetch)); ok {
		t.Error("minutes were reserved for a box that was never asked for")
	}
}

func TestBoxLifecycleARefusedCreateLeavesNothing(t *testing.T) {
	e, m := lifecycleMaker(t)
	e.node.createErr = errors.New("the node refused the create")
	const run = "3fa9c2d17b0e4a56"
	if _, err := m.create(context.Background(), run, makeSpec{Kind: boxKindRun, Minutes: 20, Profile: "assess-run", AllowHosts: []string{"pypi.org"}}); err == nil {
		t.Fatal("a refused create succeeded")
	}
	if recs := hostedLoadRecords(e.obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if en, ok := ledgerEntryOf(t, e.obs, boxRecordID(run, boxKindRun)); ok && !en.Settled {
		t.Errorf("minutes still reserved: %+v", en)
	}
}

func TestBoxLifecycleALostCreateIsResolvedByLabel(t *testing.T) {
	e, m := lifecycleMaker(t)
	e.node.loseCreate = true
	const run = "3fa9c2d17b0e4a56"
	_, err := m.create(context.Background(), run, makeSpec{Kind: boxKindScan, Minutes: 10})
	if err == nil || !strings.Contains(err.Error(), "lost") {
		t.Fatalf("err: %v", err)
	}
	e.node.fakeBoxClient.mu.Lock()
	made, gone := len(e.node.boxes), 0
	for _, b := range e.node.boxes {
		if b.deleted {
			gone++
		}
	}
	e.node.fakeBoxClient.mu.Unlock()
	if made != 1 || gone != 1 {
		t.Errorf("the box made under the label was not deleted: %d made, %d deleted", made, gone)
	}
	if recs := hostedLoadRecords(e.obs); len(recs) != 0 {
		t.Errorf("record left: %+v", recs)
	}
	if en, ok := ledgerEntryOf(t, e.obs, boxRecordID(run, boxKindScan)); !ok || !en.Settled {
		t.Errorf("the lost create's minutes are not settled: %+v %v", en, ok)
	}
}

// A lost create whose label cannot be listed keeps its record, no longer naming this
// process as its live helper, so the leftover list shows it.
func TestBoxLifecycleALostCreateThatCannotBeListedStaysALeftover(t *testing.T) {
	e, m := lifecycleMaker(t)
	e.node.loseCreate = true
	e.node.listErr = errors.New("the node could not list")
	if _, err := m.create(context.Background(), "3fa9c2d17b0e4a56", makeSpec{Kind: boxKindScan, Minutes: 10}); err == nil {
		t.Fatal("a lost create succeeded")
	}
	recs := hostedLoadRecords(e.obs)
	if len(recs) != 1 || recs[0].Extra[hostedHelperPIDKey] != "" {
		t.Fatalf("records: %+v, want one that names no live helper", recs)
	}
}

// The restart pass deletes every box of one run (scan, run, fetch, review), removes the
// copy of a fetched repository and touches nothing of another run.
func TestBoxCleanupDeletesEveryKindOfBoxAndTheFetchedTreeAndNothingElse(t *testing.T) {
	e, m := lifecycleMaker(t)
	const run, otherRun = "3fa9c2d17b0e4a56", "aaaaaaaaaaaaaaaa"
	ids := map[boxKind]string{}
	for _, k := range boxKinds {
		spec := makeSpec{Kind: k, Minutes: 10}
		if k != boxKindScan {
			spec.Profile, spec.AllowHosts = "assess-"+string(k), []string{"github.com"}
		}
		b, err := m.create(context.Background(), run, spec)
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		ids[k] = b.id
	}
	other, err := m.create(context.Background(), otherRun, makeSpec{Kind: boxKindScan, Minutes: 10})
	if err != nil {
		t.Fatal(err)
	}
	dir, err := boxSrcDir(run)
	if err != nil {
		t.Fatal(err)
	}
	otherDir, err := boxSrcDir(otherRun)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{dir, otherDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := boxCleanup(context.Background(), e.obs, run); err != nil {
		t.Fatal(err)
	}
	e.node.fakeBoxClient.mu.Lock()
	for k, id := range ids {
		if !e.node.boxes[id].deleted {
			t.Errorf("the %s box of the run was left", k)
		}
	}
	if e.node.boxes[other.id].deleted {
		t.Error("another run's box was deleted")
	}
	e.node.fakeBoxClient.mu.Unlock()
	if _, err := os.Stat(dir); err == nil {
		t.Error("the fetched tree was left")
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Errorf("another run's fetched tree was removed: %v", err)
	}
	if recs := hostedLoadRecords(e.obs); len(recs) != 1 || recs[0].VendorID != other.id {
		t.Errorf("records: %+v", recs)
	}
}
