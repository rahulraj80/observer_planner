//go:build !sbo_omit_processobs && !sbo_omit_codeintel && !sbo_omit_archive && !sbo_omit_terminals && !sbo_omit_security && !sbo_omit_security_trust

package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
)

// plannerTwinMux mounts every T18.3/T23d route over the tag fixture.
func plannerTwinMux(t *testing.T) cliTwinFixture {
	t.Helper()
	cfgPath := newTagCLIFixture(t)
	env := cliTwinEnv{ConfigPath: cfgPath, DB: fixtureDB(t, cfgPath)}
	mux := http.NewServeMux()
	for _, rt := range cliTwinDashboardRoutes(env) {
		mux.HandleFunc(rt.Pattern, rt.Handler)
	}
	return cliTwinFixture{cfgPath: cfgPath, mux: mux}
}

// TestCLITwinLLMRoutes: `observer llm list | remove` through their routes
// (T23d). The list never carries a key or a header value, and remove writes
// config.toml as the verb does.
func TestCLITwinLLMRoutes(t *testing.T) {
	f := plannerTwinMux(t)
	if out, err := runLLMCmd(t, "add", "--config", f.cfgPath, "--id", "remote-x", "--kind", "openai_compat",
		"--base-url", "https://llm.example.invalid/v1", "--api-key-env", "T23D_KEY_ENV",
		"--allow-remote", "--header", "X-Auth: sekrit-header-value"); err != nil {
		t.Fatalf("add: %v\n%s", err, out)
	}
	code, _, raw := f.do(t, "GET", "/api/config/llm/connections", "", false)
	if code != 200 || !strings.Contains(raw, `"id":"remote-x"`) || !strings.Contains(raw, `"has_key_ref":true`) {
		t.Fatalf("list: %d %s", code, raw)
	}
	if strings.Contains(raw, "sekrit-header-value") || strings.Contains(raw, "T23D_KEY_ENV") {
		t.Fatalf("list leaks a header value or key reference: %s", raw)
	}
	verbOut, err := runLLMCmd(t, "list", "--config", f.cfgPath)
	if err != nil || !strings.Contains(verbOut, "remote-x") {
		t.Fatalf("verb list: %v %s", err, verbOut)
	}

	for _, tc := range []struct {
		name, body string
		noToken    bool
		status     int
	}{
		{"remove without token", `{"id":"remote-x"}`, true, 403},
		{"remove no id", `{}`, false, 400},
		{"remove unknown field", `{"name":"remote-x"}`, false, 400},
		{"remove unknown", `{"id":"nope"}`, false, 404},
		{"remove", `{"id":"remote-x"}`, false, 200},
		{"remove again", `{"id":"remote-x"}`, false, 404},
	} {
		if code, _, raw := f.do(t, "POST", "/api/config/llm/remove", tc.body, tc.noToken); code != tc.status {
			t.Errorf("%s: %d, want %d: %s", tc.name, code, tc.status, raw)
		}
	}
	cfg, err := config.Load(config.LoadOptions{GlobalPath: f.cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.LLM.Connections["remote-x"]; ok {
		t.Fatal("remote-x still in config.toml after the route removed it")
	}
	if code, _, raw := f.do(t, "POST", "/api/config/llm/setup", `{}`, true); code != 403 {
		t.Fatalf("setup without token: %d %s", code, raw)
	}
	if code, _, raw := f.do(t, "POST", "/api/config/llm/setup", `{"api_key":"x"}`, false); code != 400 {
		t.Fatalf("setup takes no key: %d %s", code, raw)
	}
}

// TestCLITwinKindsRoutes: `observer kinds stats | backfill` through their
// routes (T23d): stats is the verb's --json object, backfill checks its
// input and needs the confirm token.
func TestCLITwinKindsRoutes(t *testing.T) {
	f := plannerTwinMux(t)
	code, obj, raw := f.do(t, "GET", "/api/kinds/stats", "", false)
	if code != 200 {
		t.Fatalf("stats: %d %s", code, raw)
	}
	out, err := runCLITwinVerb(t, f.cfgPath, "kinds", "stats", "--json")
	if err != nil {
		t.Fatalf("verb: %v %s", err, out)
	}
	var verb map[string]any
	if err := json.Unmarshal([]byte(out), &verb); err != nil {
		t.Fatalf("verb json: %v %s", err, out)
	}
	if verb["total"] != obj["total"] {
		t.Fatalf("route total %v, verb total %v", obj["total"], verb["total"])
	}
	for _, tc := range []struct {
		name, body string
		noToken    bool
		status     int
		want       string
	}{
		{"backfill without token", `{"dry_run":true}`, true, 403, ""},
		{"backfill bad since", `{"since":"yesterday"}`, false, 400, ""},
		{"backfill bad batch", `{"batch":-1}`, false, 400, ""},
		{"backfill dry run", `{"dry_run":true}`, false, 200, `"dry_run":true`},
		{"backfill", `{"since":"2020-01-01T00:00:00Z"}`, false, 200, `"scanned":`},
	} {
		code, _, raw := f.do(t, "POST", "/api/kinds/backfill", tc.body, tc.noToken)
		if code != tc.status || !strings.Contains(raw, tc.want) {
			t.Errorf("%s: %d %s, want %d with %q", tc.name, code, raw, tc.status, tc.want)
		}
	}
}
