//go:build !sbo_omit_security

package secsvc

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/policy"
	"github.com/marmutapp/superbased-observer/internal/secposture"
	"github.com/marmutapp/superbased-observer/internal/store"
)

type stubFindingStore struct {
	blocking map[string][]string
}

func (s *stubFindingStore) SecBlockingKeys(_ context.Context, q store.SecBlockingQuery, _ int) ([]string, error) {
	if q.HistoryOnly {
		return nil, nil
	}
	return s.blocking[q.ProjectRootHash], nil
}
func (s *stubFindingStore) SecHeldHistory(_ context.Context, _ store.SecBlockingQuery, _ int) ([]store.SecHeldRow, error) {
	return nil, nil
}
func (s *stubFindingStore) SecOpenCounts(_ context.Context, _ string) ([]store.SecCount, error) {
	return nil, nil
}
func (s *stubFindingStore) SecLastScan(_ context.Context, _ string) (time.Time, error) {
	return time.Time{}, nil
}

func TestEnsureProjectSignsAndSurvivesWriteAllPrune(t *testing.T) {
	now := time.Date(2026, 12, 16, 1, 22, 0, 0, time.UTC)
	layout := secposture.Layout{Dir: filepath.Join(t.TempDir(), secposture.DirName)}
	crossRepo := "/home/u/scripts/opencode_knowledge"
	svc, err := New(context.Background(), Options{
		Layout:   layout,
		Store:    &stubFindingStore{},
		Projects: func(context.Context, time.Time) ([]string, error) { return []string{"/home/u/scripts/PSync"}, nil },
		Packs:    func() []string { return []string{"security", "security.secrets"} },
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.WriteAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := secposture.Load(layout, crossRepo, secposture.ModuleActive, now, secposture.Versions{}); r.State.Posture != policy.SecurityPostureUnknown {
		t.Fatalf("before EnsureProject: got %s, want unknown", r.State.Posture)
	}
	if err := svc.EnsureProject(context.Background(), crossRepo); err != nil {
		t.Fatal(err)
	}
	if r := secposture.Load(layout, crossRepo, secposture.ModuleActive, now, secposture.Versions{}); r.State.Posture != policy.SecurityPostureClean {
		t.Fatalf("after EnsureProject: got %s (%s), want clean", r.State.Posture, r.State.Reason)
	}
	// A subsequent WriteAll must keep the EnsureProject posture unpruned.
	now = now.Add(time.Minute)
	if _, err := svc.WriteAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r := secposture.Load(layout, crossRepo, secposture.ModuleActive, now, secposture.Versions{}); r.State.Posture != policy.SecurityPostureClean {
		t.Fatalf("after WriteAll: got %s (%s), want clean", r.State.Posture, r.State.Reason)
	}
}
