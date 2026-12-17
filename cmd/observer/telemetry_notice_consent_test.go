package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/telemetry"
	"github.com/marmutapp/superbased-observer/internal/telemetry/contract"
	"github.com/marmutapp/superbased-observer/internal/telemetrygate"
)

// telemetry_notice_consent_test.go: a consent recorded under v1.49.1 (notice
// 3) does not stand for the current notice, so that notice is still shown
// once and says the person turned it on, not that it runs on the default
// (review R2-M1). Fork delta (2026-12-15 ruling): the notice never holds a
// batch back, so such a machine keeps sending while its notice is due.

// writeV1491ConsentRecords leaves what `observer telemetry consent <tier>`
// left on v1.49.1: notice 3 recorded with the consent, and the consent
// receipt.
func writeV1491ConsentRecords(t *testing.T, cfg config.Config, tier string) {
	t.Helper()
	dir := telemetryRecordDir(cfg)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	v3 := filepath.Join(dir, "telemetry_notice_v3")
	if err := os.WriteFile(v3, []byte(at+"\n"+telemetryViaConsent+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !validTelemetryNoticeMarker(v3) {
		t.Fatal("setup: the v3 record is not one a v1.49.1 install wrote")
	}
	if err := os.WriteFile(filepath.Join(dir, telemetryConsentReceiptFile), []byte(tier+"\n"+at+"\n"+telemetryViaConsent+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unwrapNotice undoes the notice's wrapping, so a sentence can be matched whole.
func unwrapNotice(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestTelemetryV1491ConsentSendsWhileItsNoticeIsDue(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")

	database := telemetryLoopTestDB(t)
	c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
	srv, _, ingest := countingServer(t)
	cfg := gateLoopConfig(t, srv, true)
	writeV1491ConsentRecords(t, cfg, contract.TierBaseline)

	view := telemetryRunningView(config.Config{Telemetry: cfg.Telemetry}, cfg)
	f := telemetryFacts(view)
	if !f.Consented() {
		t.Fatal("setup: the v1.49.1 consent receipt is not read as a consent")
	}
	if telemetryNoticeRecorded(view) {
		t.Fatal("a notice 3 recorded with a consent counts as the current notice")
	}
	if got := telemetryDecision(view).Rule; got != telemetrygate.RuleOnByConsent {
		t.Fatalf("rule %s with a v1.49.1 consent and notice 3, want on_by_consent (the notice never blocks)", got)
	}

	n := telemetryNoticeFor(view)
	if !n.Pending || !n.Active || !n.Consented {
		t.Fatalf("notice view pending=%v active=%v consented=%v, want pending (still to be shown), active, consented",
			n.Pending, n.Active, n.Consented)
	}
	text := unwrapNotice(n.Text)
	if !strings.Contains(text, "Usage telemetry is on (baseline tier) because you turned it on") {
		t.Fatalf("the notice does not say the person turned it on:\n%s", n.Text)
	}
	if strings.Contains(text, "by default") || strings.Contains(text, "signed in to SuperBased Cloud") {
		t.Fatalf("a consented machine is told it runs on the default, or about a sign-in:\n%s", n.Text)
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
		t.Fatal("no batch while the current notice is due: the notice must not hold a batch back")
	}
	if telemetryNoticeRecorded(view) {
		t.Fatal("sending recorded the notice: only a person seeing it records it")
	}
	cancel()
	<-done
}

// TestTelemetryNotice4RecordedSends: an install that recorded the current
// notice sends, with a consent or on the default, and the notice is not due.
func TestTelemetryNotice4RecordedSends(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")
	for _, tc := range []struct {
		name    string
		consent bool
		rule    telemetrygate.Rule
	}{
		{"default", false, telemetrygate.RuleOnByDefault},
		{"consent", true, telemetrygate.RuleOnByConsent},
	} {
		t.Run(tc.name, func(t *testing.T) {

			database := telemetryLoopTestDB(t)
			c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
			srv, _, ingest := countingServer(t)
			cfg := gateLoopConfig(t, srv, true)
			if tc.consent {
				writeV1491ConsentRecords(t, cfg, contract.TierBaseline)
			}
			recordTelemetryNoticeForTest(t, cfg)
			view := telemetryRunningView(config.Config{Telemetry: cfg.Telemetry}, cfg)
			if got := telemetryDecision(view).Rule; got != tc.rule {
				t.Fatalf("rule %s with notice 4 recorded, want %s", got, tc.rule)
			}
			if n := telemetryNoticeFor(view); n.Pending {
				t.Fatal("notice pending with notice 4 recorded")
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
				t.Fatal("no batch with notice 4 recorded")
			}
			cancel()
			<-done
		})
	}
}

// TestTelemetryNoticeTextFollowsTheFacts: the opening says why it is on and
// the "What is sent" paragraph follows the tier; every composed line fits
// the notice's width. Fork delta (2026-12-14 ruling): no opening names a
// SuperBased Cloud sign-in or says the default depends on one.
func TestTelemetryNoticeTextFollowsTheFacts(t *testing.T) {
	consented := func(tier string) telemetrygate.Facts {
		return telemetrygate.Facts{Enabled: true, Tier: tier, ConsentTier: tier}
	}
	for _, tc := range []struct {
		name    string
		tier    string
		f       telemetrygate.Facts
		legacy  bool
		want    []string
		notWant []string
	}{
		{
			name:    "default",
			tier:    contract.TierBaseline,
			f:       telemetrygate.Facts{Enabled: true, Tier: contract.TierBaseline},
			want:    []string{"Usage telemetry is on (baseline tier) by default, on every install.", "a turn id (made on this machine from a random key"},
			notWant: []string{"you turned it on", "device key", "signed in", "waits for your consent"},
		},
		{
			name:    "default at the error tier",
			tier:    contract.TierError,
			f:       telemetrygate.Facts{Enabled: true, Tier: contract.TierError},
			want:    []string{"Usage telemetry is on (error tier) by default", "content-free error reports only"},
			notWant: []string{"daily activity", "turn id"},
		},
		{
			name:    "consent",
			tier:    contract.TierBaseline,
			f:       consented(contract.TierBaseline),
			want:    []string{"Usage telemetry is on (baseline tier) because you turned it on"},
			notWant: []string{"by default", "signed in to SuperBased Cloud"},
		},
		{
			name:    "deep consent",
			tier:    contract.TierDeep,
			f:       consented(contract.TierDeep),
			want:    []string{"Usage telemetry is on (deep tier) because you turned it on", "shortened, scrubbed command lines; this version sends none yet"},
			notWant: []string{"project names or commands"},
		},
		{
			name: "enrichment consent",
			tier: contract.TierEnrichment,
			f:    consented(contract.TierEnrichment),
			want: []string{"Usage telemetry is on (enrichment tier)", "this version sends nothing more at it than at baseline"},
		},
		{
			name:   "a record under the device key is still to be deleted",
			tier:   contract.TierBaseline,
			f:      consented(contract.TierBaseline),
			legacy: true,
			want:   []string{"Version 1.49.1 sent it under this machine's SuperBased Cloud device key", "before it sends again, this version deletes what was sent under that key"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := telemetryNoticeOpening(tc.tier, tc.f, tc.legacy) + "\n" + telemetryNoticeSent(tc.tier)
			text := unwrapNotice(raw)
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("missing %q in:\n%s", w, raw)
				}
			}
			for _, w := range tc.notWant {
				if strings.Contains(text, w) {
					t.Errorf("unexpected %q in:\n%s", w, raw)
				}
			}
			for i, line := range strings.Split(raw, "\n") {
				if len(line) > telemetryNoticeWidth {
					t.Errorf("line %d is %d columns, over %d: %q", i, len(line), telemetryNoticeWidth, line)
				}
				if i > 0 && !strings.HasPrefix(line, "  ") {
					t.Errorf("line %d is not indented: %q", i, line)
				}
			}
		})
	}
}
