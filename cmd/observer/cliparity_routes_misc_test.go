//go:build !sbo_omit_processobs && !sbo_omit_codeintel && !sbo_omit_archive && !sbo_omit_terminals && !sbo_omit_security && !sbo_omit_security_trust && !sbo_omit_egress_aggregate_share && !sbo_omit_proxy_routing

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/aggregate"
	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/service"
)

// miscTwinMux mounts every T18.3 route over the tag fixture, with caller as
// the dashboard's connection-owner check (nil: none).
func miscTwinMux(t *testing.T, cfgPath string, caller func(context.Context, netip.AddrPort, netip.AddrPort) (string, string)) cliTwinFixture {
	t.Helper()
	env := cliTwinEnv{ConfigPath: cfgPath, DB: fixtureDB(t, cfgPath), Caller: caller}
	mux := http.NewServeMux()
	for _, rt := range cliTwinDashboardRoutes(env) {
		mux.HandleFunc(rt.Pattern, rt.Handler)
	}
	return cliTwinFixture{cfgPath: cfgPath, mux: mux}
}

func agentCaller(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
	return dashapi.InitiatorAgent, "test-agent"
}

// TestCLITwinAggregateRoutes walks `aggregate preview|enable|disable|submit`
// through their routes: the disclosure digest gate, the agent refusal and
// the switch in config.toml.
func TestCLITwinAggregateRoutes(t *testing.T) {
	cfgPath := newTagCLIFixture(t)
	f := miscTwinMux(t, cfgPath, nil)

	if code, _, raw := f.do(t, "GET", "/api/me/aggregate-share/preview?month=2026-13x", "", false); code != 400 {
		t.Fatalf("bad month: %d %s", code, raw)
	}
	code, obj, raw := f.do(t, "GET", "/api/me/aggregate-share/preview", "", false)
	if code != 200 || obj["disclosure_hash"] == "" || !strings.Contains(raw, "WHAT NEVER LEAVES") {
		t.Fatalf("preview: %d %s", code, raw)
	}
	hash, _ := obj["disclosure_hash"].(string)
	cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	if want := aggregate.HashDisclosure(disclosureText(cfg.AggregateShare.Endpoint)); hash != want {
		t.Fatalf("preview hash %q, the verb's disclosure hashes to %q", hash, want)
	}

	for _, tc := range []struct {
		name, body string
		noToken    bool
		status     int
	}{
		{"enable without token", `{"disclosure_hash":"` + hash + `"}`, true, 403},
		{"enable unknown field", `{"hash":"x"}`, false, 400},
		{"enable stale disclosure", `{"disclosure_hash":"nope"}`, false, 409},
	} {
		if code, _, raw := f.do(t, "POST", "/api/me/aggregate-share/enable", tc.body, tc.noToken); code != tc.status {
			t.Errorf("%s: %d %s", tc.name, code, raw)
		}
	}
	// A non-JSON write is refused before anything else.
	req := httptest.NewRequest("POST", "/api/me/aggregate-share/enable", strings.NewReader("x"))
	req.Header.Set("Content-Type", "text/plain")
	rr := httptest.NewRecorder()
	f.mux.ServeHTTP(rr, req)
	if rr.Code != 415 {
		t.Errorf("non-JSON enable: %d", rr.Code)
	}

	// An agent can neither agree nor send; it may dry-run and stop.
	a := miscTwinMux(t, cfgPath, agentCaller)
	if code, obj, raw := a.do(t, "POST", "/api/me/aggregate-share/enable", `{"disclosure_hash":"`+hash+`"}`, false); code != 403 || obj["code"] != "agent_initiated" {
		t.Fatalf("agent enable: %d %s", code, raw)
	}
	if code, obj, raw := a.do(t, "POST", "/api/me/aggregate-share/submit", `{}`, false); code != 403 || obj["code"] != "agent_initiated" {
		t.Fatalf("agent submit: %d %s", code, raw)
	}

	// Before consent a dry run is refused by the consent gate.
	if code, _, raw := f.do(t, "POST", "/api/me/aggregate-share/submit", `{"dry_run":true}`, false); code != 409 {
		t.Fatalf("dry run before consent: %d %s", code, raw)
	}

	if code, _, raw := f.do(t, "POST", "/api/me/aggregate-share/enable", `{"disclosure_hash":"`+hash+`"}`, false); code != 200 || !strings.Contains(raw, `"enabled":true`) {
		t.Fatalf("enable: %d %s", code, raw)
	}
	if cfg, _ := config.Load(config.LoadOptions{GlobalPath: cfgPath}); !cfg.AggregateShare.Enabled {
		t.Fatal("enable did not switch [aggregate_share].enabled on")
	}
	if code, _, raw := a.do(t, "POST", "/api/me/aggregate-share/submit", `{"dry_run":true}`, false); code != 200 || !strings.Contains(raw, `"dry_run":true`) || strings.Contains(raw, `"sent":true`) {
		t.Fatalf("dry run: %d %s", code, raw)
	}
	if code, _, raw := a.do(t, "POST", "/api/me/aggregate-share/disable", `{}`, false); code != 200 || !strings.Contains(raw, `"enabled":false`) {
		t.Fatalf("disable: %d %s", code, raw)
	}
	if cfg, _ := config.Load(config.LoadOptions{GlobalPath: cfgPath}); cfg.AggregateShare.Enabled {
		t.Fatal("disable did not switch [aggregate_share].enabled off")
	}
}

// TestCLITwinMiscRoutes covers routing import-benchmark, org
// policy repair, org emit-managed-settings and service status/logs.
func TestCLITwinMiscRoutes(t *testing.T) {
	cfgPath := newTagCLIFixture(t)
	f := miscTwinMux(t, cfgPath, nil)
	cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	recPath := policyFamilyRecordPath(cfg)
	if err := os.WriteFile(recPath, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	bench := `{"version":"routerbench-2026-05","source":"RouterBench","scores":[{"model":"frontier-x","coding_score":0.9},{"model":"small-z","coding_score":0.3}]}`
	benchBody, _ := json.Marshal(map[string]string{"name": "b.json", "content": bench})

	for _, tc := range []struct {
		name, method, path, body string
		noToken                  bool
		status                   int
		want                     []string
	}{
		// routing import-benchmark
		{name: "benchmark without token", method: "POST", path: "/api/routing/benchmark/check", body: string(benchBody), noToken: true, status: 403},
		{name: "benchmark empty", method: "POST", path: "/api/routing/benchmark/check", body: `{"name":"x"}`, status: 400},
		{name: "benchmark unknown field", method: "POST", path: "/api/routing/benchmark/check", body: `{"file":"x"}`, status: 400},
		{name: "benchmark invalid", method: "POST", path: "/api/routing/benchmark/check", body: `{"content":"{\"source\":\"X\",\"scores\":[]}"}`, status: 422},
		{name: "benchmark ok", method: "POST", path: "/api/routing/benchmark/check", body: string(benchBody), status: 200, want: []string{"RouterBench@routerbench-2026-05", `"model":"frontier-x"`}},
		// org policy repair
		{name: "repair without token", method: "POST", path: "/api/enrolment/policy-families/repair", body: `{}`, noToken: true, status: 403},
		{name: "repair", method: "POST", path: "/api/enrolment/policy-families/repair", body: `{}`, status: 200, want: []string{`"repaired":true`, ".corrupt-"}},
		{name: "repair again", method: "POST", path: "/api/enrolment/policy-families/repair", body: `{}`, status: 200, want: []string{`"repaired":false`}},
		// org emit-managed-settings
		{name: "emit bad provider", method: "GET", path: "/api/org/managed-settings?provider=vim", status: 400},
		{name: "emit bad url", method: "GET", path: "/api/org/managed-settings?gateway_base_url=ftp://x", status: 400},
		{name: "emit bad switch", method: "GET", path: "/api/org/managed-settings?no_mcp=maybe", status: 400},
		{name: "emit codex", method: "GET", path: "/api/org/managed-settings?provider=codex&target_os=linux", status: 200, want: []string{`"name":"managed_config.toml"`, `"name":"requirements.toml"`}},
		// service logs
		{name: "logs bad lines", method: "GET", path: "/api/service/logs?lines=0", status: 400},
		{name: "status bad system", method: "GET", path: "/api/service/status?system=x", status: 400},
	} {
		code, _, raw := f.do(t, tc.method, tc.path, tc.body, tc.noToken)
		if code != tc.status {
			t.Errorf("%s: status %d, want %d: %s", tc.name, code, tc.status, raw)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(raw, w) {
				t.Errorf("%s: body lacks %q: %s", tc.name, w, raw)
			}
		}
	}

	// The route prints exactly what the verb prints.
	cliOut, err := runCLITwinVerb(t, cfgPath, "org", "emit-managed-settings", "--target-os", "linux")
	if err != nil {
		t.Fatal(err)
	}
	if _, obj, raw := f.do(t, "GET", "/api/org/managed-settings?target_os=linux", "", false); obj["text"] != cliOut {
		t.Fatalf("route text differs from the verb's output:\nverb:\n%s\nroute: %s", cliOut, raw)
	}
}

// TestCLITwinServiceRoutes pins the service routes to the verbs' command
// resolution and the refusal where there is no service manager.
func TestCLITwinServiceRoutes(t *testing.T) {
	origL, origS := launchdAvailable, systemdAvailable
	t.Cleanup(func() { launchdAvailable, systemdAvailable = origL, origS })
	launchdAvailable = func() bool { return false }

	systemdAvailable = func() bool { return false }
	rr := httptest.NewRecorder()
	serviceStatusHandler(rr, httptest.NewRequest("GET", "/api/service/status", nil))
	if rr.Code != 409 || !strings.Contains(rr.Body.String(), "no_service_manager") {
		t.Fatalf("no systemd: %d %s", rr.Code, rr.Body.String())
	}

	systemdAvailable = func() bool { return true }
	var got []service.Command
	record := func(c service.Command) error { got = append(got, c); return nil }
	if err := runServiceLifecycle("status", false, record); err != nil {
		t.Fatal(err)
	}
	if err := runServiceLogs(false, false, 50, record); err != nil {
		t.Fatal(err)
	}
	want := []string{"systemctl --user status " + service.UnitName, "journalctl --user -u " + service.UnitName + " -n 50"}
	for i, c := range got {
		if line := c.Name + " " + strings.Join(c.Args, " "); line != want[i] {
			t.Errorf("command %d: %q, want %q", i, line, want[i])
		}
	}
}

// TestCLITwinConfigMigrateRoute: the dry run lists the rename, the POST
// performs it with a backup, and the file is current afterwards.
func TestCLITwinConfigMigrateRoute(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[compression.code_graph]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := cliTwinEnv{ConfigPath: cfgPath}
	mux := http.NewServeMux()
	for _, rt := range miscCLITwinRoutes(env) {
		mux.HandleFunc(rt.Pattern, rt.Handler)
	}
	f := cliTwinFixture{cfgPath: cfgPath, mux: mux}

	if code, _, raw := f.do(t, "GET", "/api/config/migrate", "", false); code != 200 || !strings.Contains(raw, `"to":"codeintel.enabled"`) || !strings.Contains(raw, `"dry_run":true`) {
		t.Fatalf("dry run: %d %s", code, raw)
	}
	if code, _, _ := f.do(t, "POST", "/api/config/migrate", `{}`, true); code != 403 {
		t.Fatalf("migrate without token: %d", code)
	}
	if code, _, raw := f.do(t, "POST", "/api/config/migrate", `{}`, false); code != 200 || !strings.Contains(raw, `"migrated":true`) {
		t.Fatalf("migrate: %d %s", code, raw)
	}
	if _, err := os.Stat(cfgPath + ".bak"); err != nil {
		t.Fatalf("no backup: %v", err)
	}
	if code, _, raw := f.do(t, "GET", "/api/config/migrate", "", false); code != 200 || !strings.Contains(raw, `"changes":[]`) {
		t.Fatalf("after migrate: %d %s", code, raw)
	}
}
