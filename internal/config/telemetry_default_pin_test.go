package config

import (
	"testing"
)

// TestTelemetryDefaultIsBaselineToSuperBasedCloud pins the shipped telemetry
// default (Rahul, 2026-12-14: Observer for individuals publishes baseline
// telemetry to cloud.superbased.app by default): on, at the baseline tier,
// to https://cloud.superbased.app, and the OBSERVER_TELEMETRY kill switch is
// released when the variable is unset. An upstream sync that flips any of
// these must fail here, not ship silently; changing the default is an
// operator decision, made by editing this test with it.
func TestTelemetryDefaultIsBaselineToSuperBasedCloud(t *testing.T) {
	if DefaultTelemetryEndpoint != "https://cloud.superbased.app" {
		t.Fatalf("DefaultTelemetryEndpoint = %q, want https://cloud.superbased.app", DefaultTelemetryEndpoint)
	}
	tc := Default().Telemetry
	if !tc.Enabled || tc.Tier != "baseline" || tc.Endpoint != DefaultTelemetryEndpoint {
		t.Fatalf("Default().Telemetry = enabled %v tier %q endpoint %q, want enabled, baseline, %s", tc.Enabled, tc.Tier, tc.Endpoint, DefaultTelemetryEndpoint)
	}
	t.Setenv(TelemetryEndpointEnv, "")
	if got := tc.ResolveEndpoint(); got.URL != DefaultTelemetryEndpoint || got.Warning != "" {
		t.Fatalf("the default config resolves to %+v, want %s", got, DefaultTelemetryEndpoint)
	}
	t.Setenv(KillSwitchEnv, "")
	if TelemetryKillSwitchActive() {
		t.Fatalf("%s unset engages the kill switch; the default must send", KillSwitchEnv)
	}

	// An install with no [telemetry] section gets the same seed.
	t.Setenv("HOME", t.TempDir())
	cfg, err := Load(LoadOptions{})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if lt := cfg.Telemetry; !lt.Enabled || lt.Tier != "baseline" || lt.Endpoint != DefaultTelemetryEndpoint {
		t.Fatalf("a config with no [telemetry] section loads enabled %v tier %q endpoint %q, want the default", lt.Enabled, lt.Tier, lt.Endpoint)
	}
}
