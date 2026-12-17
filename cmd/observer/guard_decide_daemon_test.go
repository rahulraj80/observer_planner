package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/db"
	"github.com/marmutapp/superbased-observer/internal/db/dbtemplate"
	"github.com/marmutapp/superbased-observer/internal/intelligence/dashboard"
)

// testDaemons routes a guard decision verb's daemon call to an in-process
// dashboard over the test's own database, keyed by the --config the verb
// was given. Installed once, before any test runs, so parallel tests never
// race on the seam.
var testDaemons = struct {
	sync.Mutex
	byConfig map[string]*testDaemon
}{byConfig: map[string]*testDaemon{}}

type testDaemon struct {
	srv    *dashboard.Server
	caller string
}

func init() {
	guardDecisionCall = func(ctx context.Context, configPath, method, path string, body []byte) (dashResponse, error) {
		testDaemons.Lock()
		d := testDaemons.byConfig[configPath]
		testDaemons.Unlock()
		if d == nil {
			return dashCall(ctx, configPath, method, path, body)
		}
		const tok = "feedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedfacefeedface"
		req := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
		req.RemoteAddr = "127.0.0.1:40000"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Observer-Confirm", tok)
		req.AddCookie(&http.Cookie{Name: "sb_remote_confirm", Value: tok})
		rec := httptest.NewRecorder()
		d.srv.Handler().ServeHTTP(rec, req)
		b, _ := io.ReadAll(rec.Result().Body)
		return dashResponse{Status: rec.Code, Body: b, Type: rec.Header().Get("Content-Type")}, nil
	}
}

// startTestGuardDaemon stands up the daemon a decision verb run with
// cfgPath talks to; caller is who the daemon attributes the call to
// ("" = a person, dashapi.InitiatorAgent = an agent's process).
func startTestGuardDaemon(t *testing.T, cfgPath, caller string) {
	t.Helper()
	cfg, err := config.Load(config.LoadOptions{GlobalPath: cfgPath})
	if err != nil {
		t.Fatal(err)
	}
	database, err := dbtemplate.Open(context.Background(), db.Options{Path: cfg.Observer.DBPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	opts := dashboard.Options{DB: database, ConfigPath: cfgPath}
	if caller != "" {
		opts.LaunchCaller = func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) { return caller, "" }
	}
	srv, err := dashboard.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	testDaemons.Lock()
	testDaemons.byConfig[cfgPath] = &testDaemon{srv: srv, caller: caller}
	testDaemons.Unlock()
	t.Cleanup(func() {
		testDaemons.Lock()
		delete(testDaemons.byConfig, cfgPath)
		testDaemons.Unlock()
	})
}

// TestGuardApproveRefusesAnAgentCaller: the CLI's decision verbs decide
// through the daemon, so a run the daemon attributes to an AI agent is
// refused and writes nothing (approvals plan D7).
func TestGuardApproveRefusesAnAgentCaller(t *testing.T) {
	pinToolHomes(t)
	cfgPath, _ := writeGuardTestConfig(t)
	startTestGuardDaemon(t, cfgPath, dashapi.InitiatorAgent)
	for _, args := range [][]string{
		{"approve", "R-110", "--global", "--config", cfgPath},
		{"prompt", "allow", "github_pat", "--global", "--config", cfgPath},
	} {
		out, err := runGuardCmd(t, args...)
		if err == nil {
			t.Fatalf("%v by an agent: %q, want refused", args, out)
		}
	}
	out, err := runGuardCmd(t, "approvals", "--config", cfgPath)
	if err != nil || !bytes.Contains([]byte(out), []byte("no active approvals")) {
		t.Fatalf("an agent's refused grant was written: %q %v", out, err)
	}
}
