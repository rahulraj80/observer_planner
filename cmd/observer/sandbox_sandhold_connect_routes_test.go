//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
	"github.com/marmutapp/superbased-observer/internal/keystore"
	"github.com/marmutapp/superbased-observer/internal/sandboxremote/sandhold"
)

// sandholdConnectEnv gives the connect routes a temporary home, a file
// keystore, no SANDHOLD_* variables, a fresh daemon sign-in, and a sleep the
// test releases one poll at a time.
func sandholdConnectEnv(t *testing.T) (release chan struct{}, obs string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	obs, err := hostedObserverDir()
	if err != nil {
		t.Fatal(err)
	}
	savedKS, savedEnv, savedActive, savedDeps, savedFlow := sandholdKeystoreOpen, sandholdLookupEnv, sandholdComponentActive, sandholdDashDeps, sandholdFlow
	savedOrg, savedReady := sandholdDashOrgConnect, sandholdDashOrgReady
	sandholdKeystoreOpen = func(observerDir string) keystore.Store {
		return keystore.NewFileStore(sandhold.KeystoreService, hostedCredDir(observerDir))
	}
	sandholdLookupEnv = func(string) (string, bool) { return "", false }
	sandholdComponentActive = func(string) bool { return true }
	sandholdFlow = &sandholdFlows{}
	release = make(chan struct{}, 16)
	sandholdDashDeps = func(string) (sandholdDeps, error) {
		return sandholdDeps{
			observerDir: obs,
			sleep: func(ctx context.Context, _ time.Duration) error {
				select {
				case <-release:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			},
			now:       func() time.Time { return time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC) },
			hostname:  func() (string, error) { return "devbox", nil },
			lookupEnv: func(string) (string, bool) { return "", false },
		}, nil
	}
	t.Cleanup(func() {
		sandholdFlow.stop()
		sandholdKeystoreOpen, sandholdLookupEnv, sandholdComponentActive, sandholdDashDeps, sandholdFlow = savedKS, savedEnv, savedActive, savedDeps, savedFlow
		sandholdDashOrgConnect, sandholdDashOrgReady = savedOrg, savedReady
	})
	return release, obs
}

const sandholdConnectToken = "abababababababababababababababababababababababababababababababab"

// sandholdConnectCall calls a connect route with the confirm token (or
// none), from a caller the resolver names.
func sandholdConnectCall(t *testing.T, caller sandholdCaller, method, path, body string, confirm bool) (int, map[string]any, string) {
	t.Helper()
	var h http.HandlerFunc
	for _, rt := range sandholdDashboardRoutes("", caller) {
		if rt.Pattern == method+" "+path {
			h = rt.Handler
		}
	}
	if h == nil {
		t.Fatalf("no route %s %s", method, path)
	}
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	if confirm {
		req.Header.Set(hostedConfirmHeader, sandholdConnectToken)
		req.AddCookie(&http.Cookie{Name: hostedConfirmCookie, Value: sandholdConnectToken})
	}
	w := httptest.NewRecorder()
	h(w, req)
	raw := w.Body.String()
	if strings.Contains(raw, sandholdTestKey) {
		t.Fatalf("%s %s answered with the key: %s", method, path, raw)
	}
	var m map[string]any
	_ = json.Unmarshal([]byte(raw), &m)
	return w.Code, m, raw
}

// sandholdWaitState polls the sign-in until it reaches state.
func sandholdWaitState(t *testing.T, state string) sandholdFlowView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if v := sandholdFlow.current(); v.State == state {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("the sign-in never reached %q (now %+v)", state, sandholdFlow.current())
	return sandholdFlowView{}
}

// TestSandholdConnectRouteIndividual is the card's Connect end to end: the
// code and the page come back, the card polls while the person has not
// approved, and the approval keeps the key (never shown) and connects.
func TestSandholdConnectRouteIndividual(t *testing.T) {
	release, _ := sandholdConnectEnv(t)
	f := newSandholdFakeNode(t, "key_1", "authorization_pending", "")
	f.signup = map[string]any{"selfServe": true, "offer": map[string]any{"freeDays": 30, "allowanceUsd": 80, "expect": "no card is needed to start"}}

	code, m, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{"node":"`+f.srv.URL+`"}`, true)
	if code != http.StatusAccepted || m["state"] != sandholdFlowWaiting || m["user_code"] != "BCDF-GHJK" ||
		m["page"] != f.srv.URL+"/app/#/device?code=BCDF-GHJK" || m["open_page"] != true || m["same_node"] != true {
		t.Fatalf("start: %d %s", code, raw)
	}
	if strings.Contains(raw, "dev-secret") {
		t.Fatalf("the device code reached the browser: %s", raw)
	}
	if !strings.Contains(raw, "no card is needed to start") {
		t.Fatalf("the node's offer is not on the card: %s", raw)
	}
	// A reloaded page shows the code again.
	_, place, raw := sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if cv, _ := place["connect"].(map[string]any); cv == nil || cv["user_code"] != "BCDF-GHJK" {
		t.Fatalf("place while waiting: %s", raw)
	}
	// One poll: still pending.
	release <- struct{}{}
	code, m, raw = sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold/connect", "", true)
	if code != 200 || (m["state"] != sandholdFlowWaiting) {
		t.Fatalf("state: %d %s", code, raw)
	}
	// A second Connect while this one waits is refused.
	code, _, raw = sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{}`, true)
	if code != http.StatusConflict || !strings.Contains(raw, "already running") {
		t.Fatalf("second start: %d %s", code, raw)
	}
	// The approval.
	release <- struct{}{}
	v := sandholdWaitState(t, sandholdFlowConnected)
	if v.UserCode != "" || !strings.Contains(v.Message, "Connected to "+f.srv.URL+" as alice") {
		t.Fatalf("connected view %+v", v)
	}
	code, place, raw = sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if code != 200 || place["connected"] != true || place["via"] != "key" || place["user"] != "alice" || place["connect"] != nil {
		t.Fatalf("place after connect: %d %s", code, raw)
	}

	// Disconnect revokes the key and forgets the connection.
	code, m, raw = sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/disconnect", `{}`, true)
	if code != 200 || m["connected"] != false || !strings.Contains(raw, "revoked at the node") {
		t.Fatalf("disconnect: %d %s", code, raw)
	}
	if len(f.revoked) != 1 || f.revoked[0] != sandholdTestKey+"|key_1" {
		t.Fatalf("revoked %v", f.revoked)
	}
	_, place, raw = sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if place["connected"] != false {
		t.Fatalf("place after disconnect: %s", raw)
	}
}

// TestSandholdConnectRouteEnds walks how a sign-in ends, one row each.
func TestSandholdConnectRouteEnds(t *testing.T) {
	cases := []struct {
		name   string
		tokens []string
		cancel bool
		state  string
		msg    string
	}{
		{name: "refused on the page", tokens: []string{"access_denied"}, state: sandholdFlowDenied, msg: "refused"},
		{name: "the code ran out", tokens: []string{"expired_token"}, state: sandholdFlowExpired, msg: "not approved in time"},
		{name: "stopped", tokens: []string{"authorization_pending"}, cancel: true, state: sandholdFlowCancelled, msg: "stopped"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			release, obs := sandholdConnectEnv(t)
			f := newSandholdFakeNode(t, "key_1", tc.tokens...)
			code, m, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{"node":"`+f.srv.URL+`"}`, true)
			if code != http.StatusAccepted || m["state"] != sandholdFlowWaiting {
				t.Fatalf("start: %d %s", code, raw)
			}
			if tc.cancel {
				code, m, raw = sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect/cancel", `{}`, true)
				if code != 200 || m["state"] != tc.state {
					t.Fatalf("cancel: %d %s", code, raw)
				}
			} else {
				release <- struct{}{}
			}
			v := sandholdWaitState(t, tc.state)
			if !strings.Contains(v.Message, tc.msg) || v.Fix == "" || v.UserCode != "" {
				t.Fatalf("end view %+v", v)
			}
			if conn, err := sandholdLoadConnection(obs); err != nil || conn != nil {
				t.Fatalf("a connection was kept: %+v %v", conn, err)
			}
		})
	}
}

// TestSandholdFlowEndTable pins the table, one case per row, including the
// bounded lifetime (a deadline reads as the code running out).
func TestSandholdFlowEndTable(t *testing.T) {
	cases := []struct {
		err   error
		state string
	}{
		{nil, sandholdFlowConnected},
		{fmt.Errorf("x: %w", sandhold.ErrNoBrowserSignIn), sandholdFlowNoSignIn},
		{fmt.Errorf("%w: no", sandhold.ErrDenied), sandholdFlowDenied},
		{sandhold.ErrExpired, sandholdFlowExpired},
		{context.DeadlineExceeded, sandholdFlowExpired},
		{context.Canceled, sandholdFlowCancelled},
		{errors.New("the node is down"), sandholdFlowFailed},
	}
	if len(cases) != len(sandholdFlowEnds) {
		t.Fatalf("%d cases for %d rows", len(cases), len(sandholdFlowEnds))
	}
	for _, tc := range cases {
		state, msg, _ := sandholdFlowEndOf(tc.err)
		if state != tc.state {
			t.Errorf("%v: state %q, want %q", tc.err, state, tc.state)
		}
		if tc.err != nil && msg == "" {
			t.Errorf("%v: no message", tc.err)
		}
	}
	if sandholdFlowMax <= 0 || sandholdFlowMax > 30*time.Minute {
		t.Errorf("sandholdFlowMax %v is not a bounded lifetime", sandholdFlowMax)
	}
}

// TestSandholdConnectRouteRefusals: no confirm token, an agent's process,
// a bad body or node, and the routes' class.
func TestSandholdConnectRouteRefusals(t *testing.T) {
	_, _ = sandholdConnectEnv(t)
	f := newSandholdFakeNode(t, "key_1", "")
	sandholdDashOrgConnect = func(context.Context, io.Writer, sandholdDeps, string, string) error {
		t.Fatal("the org connect ran for an agent")
		return nil
	}
	agent := func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return dashapi.InitiatorAgent, "sess-1"
	}
	human := func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return "human", ""
	}
	body := `{"node":"` + f.srv.URL + `"}`
	for _, path := range []string{"/api/terminal/sandbox/sandhold/connect", "/api/terminal/sandbox/sandhold/connect/org"} {
		code, m, raw := sandholdConnectCall(t, agent, http.MethodPost, path, body, true)
		if code != http.StatusForbidden || m["code"] != "agent_initiated" {
			t.Fatalf("%s for an agent: %d %s", path, code, raw)
		}
		if code, _, raw := sandholdConnectCall(t, human, http.MethodPost, path, body, false); code != http.StatusForbidden {
			t.Fatalf("%s without the confirm token: %d %s", path, code, raw)
		}
	}
	if s := sandholdFlow.current().State; s != sandholdFlowIdle {
		t.Fatalf("a refused connect started a sign-in: %s", s)
	}
	for _, path := range []string{"/api/terminal/sandbox/sandhold/connect/cancel", "/api/terminal/sandbox/sandhold/disconnect"} {
		if code, _, raw := sandholdConnectCall(t, nil, http.MethodPost, path, `{}`, false); code != http.StatusForbidden {
			t.Fatalf("%s without the confirm token: %d %s", path, code, raw)
		}
	}
	if code, _, raw := sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold/connect", "", false); code != http.StatusForbidden {
		t.Fatalf("state without the confirm token: %d %s", code, raw)
	}
	if code, _, raw := sandholdConnectCall(t, human, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{"node":"ftp://x","extra":1}`, true); code != http.StatusBadRequest {
		t.Fatalf("unknown field: %d %s", code, raw)
	}
	if code, _, raw := sandholdConnectCall(t, human, http.MethodPost, "/api/terminal/sandbox/sandhold/connect", `{"node":"http://node.example"}`, true); code != http.StatusBadRequest {
		t.Fatalf("plain http to a remote node: %d %s", code, raw)
	}
	for _, rt := range sandholdDashboardRoutes("", nil) {
		if rt.Capability != dashapi.CapabilityLocal {
			t.Errorf("route %s is not owner-local", rt.Pattern)
		}
	}
}

// TestSandholdConnectRouteOrg is the "Connect through your org" button: one
// step, the place view then says no key is kept, and a refusal comes back
// in the connect's own words.
func TestSandholdConnectRouteOrg(t *testing.T) {
	_, obs := sandholdConnectEnv(t)
	sandholdDashOrgReady = func(string) (bool, string) { return true, "https://sandhold.example:48000" }
	fail := false
	sandholdDashOrgConnect = func(_ context.Context, w io.Writer, deps sandholdDeps, _, raw string) error {
		if fail {
			return errors.New("sandbox connect --org: https://sandhold.example:48000 did not accept this member's token")
		}
		if err := sandholdSaveConnection(deps.observerDir, sandhold.Connection{
			URL: "https://sandhold.example:48000", Org: "org_1", User: "8711c6fb",
			OrgToken: &sandhold.OrgToken{Issuer: "https://org.example"},
		}); err != nil {
			return err
		}
		fmt.Fprintln(w, "Connected to https://sandhold.example:48000 as 8711c6fb in org_1, as a member of your Observer org.")
		return nil
	}
	_, place, raw := sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if place["org_connect"] != true || place["org_node"] != "https://sandhold.example:48000" {
		t.Fatalf("place before: %s", raw)
	}
	code, m, raw := sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect/org", `{}`, true)
	if code != 200 || m["connected"] != true || !strings.Contains(raw, "as a member of your Observer org") {
		t.Fatalf("org connect: %d %s", code, raw)
	}
	_, place, raw = sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if place["via"] != "org" || place["issuer"] != "https://org.example" || place["key_store"] != nil {
		t.Fatalf("place after org connect: %s", raw)
	}
	fail = true
	code, m, raw = sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/connect/org", `{}`, true)
	if code != http.StatusUnprocessableEntity || strings.HasPrefix(fmt.Sprint(m["error"]), "sandbox connect") || m["fix"] == nil {
		t.Fatalf("org refusal: %d %s", code, raw)
	}
	// Disconnect forgets an org connection (no key to revoke).
	code, _, raw = sandholdConnectCall(t, nil, http.MethodPost, "/api/terminal/sandbox/sandhold/disconnect", `{}`, true)
	if code != 200 {
		t.Fatalf("disconnect: %d %s", code, raw)
	}
	if conn, _ := sandholdLoadConnection(obs); conn != nil {
		t.Fatalf("the org connection was kept: %+v", conn)
	}
}

// TestSandholdConnectRouteNoOrgInBuild: without the org enrolment there is
// no org route and the card offers none.
func TestSandholdConnectRouteNoOrgInBuild(t *testing.T) {
	_, _ = sandholdConnectEnv(t)
	sandholdDashOrgConnect, sandholdDashOrgReady = nil, nil
	for _, rt := range sandholdDashboardRoutes("", nil) {
		if strings.HasSuffix(rt.Pattern, "/connect/org") {
			t.Fatalf("org route %s in a build without the org path", rt.Pattern)
		}
	}
	_, place, raw := sandholdConnectCall(t, nil, http.MethodGet, "/api/terminal/sandbox/sandhold", "", true)
	if place["org_connect"] != nil {
		t.Fatalf("place offers the org path: %s", raw)
	}
}
