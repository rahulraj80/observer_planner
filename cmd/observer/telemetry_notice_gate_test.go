package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/telemetry"
	"github.com/marmutapp/superbased-observer/internal/telemetry/contract"
	"github.com/marmutapp/superbased-observer/internal/telemetrygate"
)

// telemetry_notice_gate_test.go pins TEL-S1 as the fork rules it (Rahul,
// 2026-12-15, fork delta): the one-time notice is shown to a person and
// recorded, but it is a disclosure, never a gate; the first batch leaves
// whether or not it was recorded. The signed-in rule of upstream's v1.49.1
// ruling is gone (2026-12-14): see telemetry_fork_baseline_test.go.

// countingServer answers like a reporter and counts every request, so a
// request on any route (registration, consent, config, ingest) counts.
func countingServer(t *testing.T) (*httptest.Server, *atomic.Int64, *atomic.Int64) {
	t.Helper()
	var all, ingest atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		all.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/ingest":
			ingest.Add(1)
			_, _ = w.Write([]byte(`{"accepted":1,"last_seq":1,"duplicate":false}`))
		case "/v1/consent":
			_, _ = w.Write([]byte(`{"tier":"baseline"}`))
		case "/v1/consent/config":
			_, _ = w.Write([]byte(`{"max_tier":"deep"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &all, &ingest
}

// gateLoopConfig is a running daemon's config for these tests: baseline,
// on, sending every second to srv.
func gateLoopConfig(t *testing.T, srv *httptest.Server, reporter bool) config.Config {
	t.Helper()
	cfg := config.Config{}
	cfg.Observer.DBPath = filepath.Join(t.TempDir(), "obs.db")
	cfg.Telemetry.Tier = contract.TierBaseline
	cfg.Telemetry.Enabled = true
	cfg.Telemetry.Endpoint = srv.URL
	cfg.Telemetry.BatchIntervalSeconds = 1
	if reporter {
		cfg.Telemetry.InstallTokenFile = writeTestInstallToken(t)
	}
	return cfg
}

func waitTelemetry(cond func() bool, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return cond()
}

// TestTelemetryFirstBatchDoesNotWaitForTheNotice: on a fresh install
// telemetry is on by default and the loop sends its first batch while the
// notice has not been recorded; sending never records it.
func TestTelemetryFirstBatchDoesNotWaitForTheNotice(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")

	database := telemetryLoopTestDB(t)
	c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
	srv, _, ingest := countingServer(t)
	cfg := gateLoopConfig(t, srv, true)
	cfgPath := telemetryLoopConfigFile(t, contract.TierBaseline)
	view := telemetryRunningView(config.Config{Telemetry: cfg.Telemetry}, cfg)
	if got := telemetryDecision(view).Rule; got != telemetrygate.RuleOnByDefault {
		t.Fatalf("setup: rule %s, want on_by_default before the notice was recorded", got)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = runTelemetryLoop(ctx, c, cfg, cfgPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
	}()
	if !waitTelemetry(func() bool { return ingest.Load() > 0 }, 8*time.Second) {
		t.Fatal("no batch before the notice was recorded: the notice must not hold the first batch back")
	}
	if telemetryNoticeRecorded(cfg) {
		t.Fatal("sending recorded the notice: only a person seeing it records it")
	}
	cancel()
	<-done
}

// TestTelemetryNoticeRoute: the dashboard reads the due notice while
// telemetry already runs, and the banner's (or VS Code's) report records it
// once; a bad via is refused.
func TestTelemetryNoticeRoute(t *testing.T) {
	cfgPath := switchHome(t, "tier = \"baseline\"\nenabled = true\n")
	routes := telemetryDashboardRoutes(nil)

	code, n := callTelemetryRoute(t, routes, "GET", "/api/telemetry/notice", "", "")
	if code != 200 || n["pending"] != true || n["active"] != true || n["recorded"] == true || !strings.Contains(unwrapNotice(n["text"].(string)), "by default, on every install") {
		t.Fatalf("notice before: %d %v", code, n)
	}
	if code, res := callTelemetryRoute(t, routes, "POST", "/api/telemetry/notice/shown", "application/json", `{"via":"terminal"}`); code != http.StatusBadRequest {
		t.Fatalf("via terminal over HTTP: %d %v", code, res)
	}
	code, n = callTelemetryRoute(t, routes, "POST", "/api/telemetry/notice/shown", "application/json", `{"via":"vscode"}`)
	if code != 200 || n["pending"] == true || n["recorded"] != true {
		t.Fatalf("notice after: %d %v", code, n)
	}
	cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	if !telemetryNoticeRecorded(cfg) {
		t.Fatal("the notice was not recorded")
	}
	if d := telemetryDecision(cfg); !d.On || d.Rule != telemetrygate.RuleOnByDefault {
		t.Fatalf("decision after the notice: %+v", d)
	}
}

// TestOfferTelemetryNotice: the daemon records the notice only when it
// printed it to a terminal; a service log is not a person seeing it.
func TestOfferTelemetryNotice(t *testing.T) {
	origTerm := telemetryNoticeIsTerminal
	t.Cleanup(func() { telemetryNoticeIsTerminal = origTerm })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	for _, tc := range []struct {
		name     string
		terminal bool
	}{
		{"service log", false},
		{"terminal", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfgPath := switchHome(t, "tier = \"baseline\"\nenabled = true\n")
			telemetryNoticeIsTerminal = func(io.Writer) bool { return tc.terminal }
			var out bytes.Buffer
			offerTelemetryNotice(cfgPath, &out, logger)
			cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
			if err != nil {
				t.Fatal(err)
			}
			if got := telemetryNoticeRecorded(cfg); got != tc.terminal {
				t.Fatalf("recorded %v, want %v", got, tc.terminal)
			}
			if tc.terminal != (out.Len() > 0) {
				t.Fatalf("printed %q", out.String())
			}
		})
	}
}

// TestTelemetryLoopStopsOnStopAnswer (TEL-S4): a 403 or 410 from ingest
// stops the loop, with no retry on a timer, until the person changes the
// consent (here: a new consent recorded); then it sends again.
func TestTelemetryLoopStopsOnStopAnswer(t *testing.T) {
	t.Setenv(config.KillSwitchEnv, "")
	t.Setenv(config.TelemetryEndpointEnv, "")
	origBackoff := telemetryInitialBackoff
	telemetryInitialBackoff = 100 * time.Millisecond
	t.Cleanup(func() { telemetryInitialBackoff = origBackoff })

	for _, status := range []int{http.StatusForbidden, http.StatusGone} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var ingest atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/ingest":
					ingest.Add(1)
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"error":"stop"}`))
				case "/v1/consent":
					_, _ = w.Write([]byte(`{"tier":"baseline"}`))
				case "/v1/consent/config":
					_, _ = w.Write([]byte(`{"max_tier":"deep"}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(srv.Close)
			database := telemetryLoopTestDB(t)
			c := telemetry.NewCollector(telemetryStoreFor(database), telemetry.CollectorConfig{Tier: contract.TierBaseline, ClientVersion: "test"})
			cfg := gateLoopConfig(t, srv, true)
			recordTelemetryNoticeForTest(t, cfg)
			cfgPath := telemetryLoopConfigFile(t, contract.TierBaseline)

			ctx, cancel := context.WithTimeout(context.Background(), 14*time.Second)
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				_ = runTelemetryLoop(ctx, c, cfg, cfgPath, slog.New(slog.NewTextHandler(io.Discard, nil)))
			}()
			if !waitTelemetry(func() bool { return ingest.Load() > 0 }, 6*time.Second) {
				t.Fatal("no first batch")
			}
			time.Sleep(3 * time.Second)
			if n := ingest.Load(); n != 1 {
				t.Fatalf("ingest hit %d times after a %d, want 1 (stopped)", n, status)
			}
			if err := writeTelemetryConsentReceipt(cfg, contract.TierBaseline, telemetryViaConsent, time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			if !waitTelemetry(func() bool { return ingest.Load() > 1 }, 5*time.Second) {
				t.Fatal("no batch after the consent changed")
			}
			cancel()
			<-done
		})
	}
}
