package main

import (
	"context"
	"io"
	"log/slog"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/cloudcred"
	"github.com/marmutapp/superbased-observer/internal/cloudgateway"
	"github.com/marmutapp/superbased-observer/internal/cloudsignin"
	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/telemetry"
	"github.com/marmutapp/superbased-observer/internal/telemetry/contract"
	"github.com/marmutapp/superbased-observer/internal/telemetrygate"
)

// telemetry_fork_baseline_test.go pins the fork delta of Rahul's rulings
// (2026-12-14: baseline usage telemetry is the default everywhere, signed in
// to SuperBased Cloud or not; 2026-12-15: the one-time notice never holds a
// batch back) against the real records on disk, so an upstream sync that
// brings back upstream's signed-in rule (942fb8e71d, dc265da514) or its
// notice gate fails here, not only in internal/telemetrygate. It carries no
// build tag: every edition links the sender (tests/invariant
// TestEveryEditionLinksTheTelemetrySender).

// signInForTelemetryTest stores a SuperBased Cloud sign-in (an API token)
// beside cfg's store for the telemetry endpoint's host and the default cloud
// base URL's host, the two scopes upstream's sign-in check read, and checks
// the gateway reads it as signed in.
func signInForTelemetryTest(t *testing.T, cfg config.Config) {
	t.Helper()
	for _, base := range []string{cfg.Telemetry.EffectiveEndpoint(), "https://cloud.superbased.app"} {
		u, err := url.Parse(base)
		if err != nil {
			t.Fatal(err)
		}
		host := strings.ToLower(u.Hostname())
		cred := cloudcred.OpenForHost(cloudCredDir(cfg), host, nil)
		t.Cleanup(func() { _ = cred.Clear() })
		if err := cred.SaveAPIToken("tok-fork-pin"); err != nil {
			t.Fatal(err)
		}
		gw, err := cloudgateway.Open(cloudgateway.Options{CredDir: cloudCredDir(cfg), BaseURL: base})
		if err != nil {
			t.Fatal(err)
		}
		if st := gw.SignInView().State; st == cloudsignin.StateSignedOut {
			t.Fatalf("setup: %s reads signed out after storing a sign-in", base)
		}
	}
}

// TestForkTelemetryBaselineDefaultEverywhere is the table the ruling asks
// for: signed in or not, the notice recorded or not, baseline is on by
// default, the notice is due exactly while it is not recorded, and every
// status surface says it runs.
func TestForkTelemetryBaselineDefaultEverywhere(t *testing.T) {
	for _, tc := range []struct {
		name     string
		signedIn bool
		notice   bool
	}{
		{"not signed in, notice not recorded", false, false},
		{"not signed in, notice recorded", false, true},
		{"signed in, notice not recorded", true, false},
		{"signed in, notice recorded", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := switchHome(t, "tier = \"baseline\"\nenabled = true\n")
			cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
			if err != nil {
				t.Fatal(err)
			}
			if tc.signedIn {
				signInForTelemetryTest(t, cfg)
			}
			if tc.notice {
				recordTelemetryNoticeForTest(t, cfg)
			}
			d := telemetryDecision(cfg)
			if !d.On || d.Tier != contract.TierBaseline || d.Rule != telemetrygate.RuleOnByDefault {
				t.Fatalf("decision %+v, want on by default at baseline", d)
			}
			if !telemetryShouldStart(cfg) {
				t.Fatal("telemetry would not start")
			}
			n := telemetryNoticeFor(cfg)
			if !n.Active || n.Pending == tc.notice || n.Recorded != tc.notice {
				t.Fatalf("notice view active=%v pending=%v recorded=%v; want active, pending=%v, recorded=%v", n.Active, n.Pending, n.Recorded, !tc.notice, tc.notice)
			}
			if s := telemetrySettingsFor(cfg); !s.Active || !s.LocalActive || s.EffectiveTier != contract.TierBaseline {
				t.Fatalf("settings view active=%v local=%v tier=%s; want active at baseline", s.Active, s.LocalActive, s.EffectiveTier)
			}
			if row := usageTelemetryRow(cfg); !row.Active {
				t.Fatalf("privacy row inactive: %s", row.Detail)
			}
		})
	}
}

// TestForkTelemetrySignedInFirstBatchLeavesWithoutTheNotice runs the loop on
// the hardest case of the table: a machine signed in to SuperBased Cloud,
// with no consent and no notice recorded, sends its first batch.
func TestForkTelemetrySignedInFirstBatchLeavesWithoutTheNotice(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")
	t.Setenv("OBSERVER_OS_KEYCHAIN", "0")

	database := telemetryLoopTestDB(t)
	c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
	srv, _, ingest := countingServer(t)
	cfg := gateLoopConfig(t, srv, true)
	signInForTelemetryTest(t, cfg)
	cfgPath := telemetryLoopConfigFile(t, contract.TierBaseline)

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runTelemetryLoop(ctx, c, cfg, cfgPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	if !waitTelemetry(func() bool { return ingest.Load() > 0 }, 8*time.Second) {
		t.Fatal("a signed-in machine with no consent and no notice recorded sent nothing: the 2026-12-14 ruling makes baseline the default everywhere")
	}
	cancel()
	<-done
}
