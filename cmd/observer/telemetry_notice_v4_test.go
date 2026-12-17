package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/telemetry"
	"github.com/marmutapp/superbased-observer/internal/telemetry/contract"
	"github.com/marmutapp/superbased-observer/internal/telemetrygate"
)

// telemetry_notice_v4_test.go pins the v1.49.2 notice bump (operator
// ruling): the notice is version 4 and its record follows the version, so an
// install that recorded notice 3 is shown notice 4 once. Fork delta
// (2026-12-15 ruling): it keeps sending while notice 4 is due.

func TestTelemetryNoticeIsVersion4(t *testing.T) {
	if telemetryNoticeVersion != 4 {
		t.Fatalf("telemetryNoticeVersion = %d, want 4", telemetryNoticeVersion)
	}
	if telemetryNoticeMarker != "telemetry_notice_v4" {
		t.Fatalf("telemetryNoticeMarker = %q, want telemetry_notice_v4", telemetryNoticeMarker)
	}
	if v := telemetryNoticeFor(config.Config{}).Version; v != telemetryNoticeVersion {
		t.Fatalf("GET /api/telemetry/notice version = %d, want %d (the banner's dismissal key follows it)", v, telemetryNoticeVersion)
	}
}

// TestTelemetryNotice3RecordSendsWhileNotice4IsDue: a v1.49.1 install
// recorded telemetry_notice_v3. After the upgrade notice 4 is due, and the
// loop sends anyway; recording notice 4 only stops it being due.
func TestTelemetryNotice3RecordSendsWhileNotice4IsDue(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")

	database := telemetryLoopTestDB(t)
	c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
	srv, _, ingest := countingServer(t)
	cfg := gateLoopConfig(t, srv, true)
	dir := telemetryRecordDir(cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	v3 := filepath.Join(dir, "telemetry_notice_v3")
	if err := os.WriteFile(v3, []byte(time.Now().UTC().Format(time.RFC3339)+"\n"+telemetryViaTerminal+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !validTelemetryNoticeMarker(v3) {
		t.Fatal("setup: the v3 record is not one a v1.49.1 install wrote")
	}
	if telemetryNoticeRecorded(cfg) {
		t.Fatal("a recorded notice 3 counts as notice 4")
	}
	view := telemetryRunningView(config.Config{Telemetry: cfg.Telemetry}, cfg)
	dec := telemetryDecision(view)
	if dec.Rule != telemetrygate.RuleOnByDefault || !telemetryNoticeDue(view, dec) {
		t.Fatalf("with only notice 3 recorded: rule %s, due %v; want on_by_default and notice 4 due", dec.Rule, telemetryNoticeDue(view, dec))
	}

	cfgPath := telemetryLoopConfigFile(t, contract.TierBaseline)
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runTelemetryLoop(ctx, c, cfg, cfgPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	if !waitTelemetry(func() bool { return ingest.Load() > 0 }, 8*time.Second) {
		t.Fatal("no batch while notice 4 is due: the notice must not hold a batch back")
	}
	recordTelemetryNoticeForTest(t, cfg)
	if telemetryNoticeDue(view, telemetryDecision(view)) {
		t.Fatal("notice 4 still due after it was recorded")
	}
	cancel()
	<-done
}
