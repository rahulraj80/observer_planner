//go:build !sbo_omit_terminals_sandbox_sandhold && !sbo_omit_terminals_sandbox && !sbo_omit_isolation && !sbo_omit_terminals

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// sandbox_sandhold_open_test.go pins Open in SandHold against a fake node:
// the daemon asks the node for the portal sign-in link with the key it
// keeps (the key goes to the node, only the link to the browser); a page
// outside the portal, a missing confirm token and an AI agent's request are
// refused; an older node falls back to the portal's plain address with a
// note; and `observer sandbox open` runs the same code.

// sandholdDashHandoff answers the dashboard tests' node's
// POST /v1/portal/handoff (nil: the node is older and has no route).
var sandholdDashHandoff http.HandlerFunc

const sandholdTestHandoff = "sbh_0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"

// sandholdHandoffNode answers with a link on node, as SandHold's contract
// (portal-handoff) answers, and records the request body.
func sandholdHandoffNode(t *testing.T, node string) *[]byte {
	t.Helper()
	var got []byte
	resp := strings.NewReplacer("https://node.example:48000", node, "<handoff-code>", sandholdTestHandoff, "<time>", "2026-12-01T12:01:00Z")
	answer := []byte(resp.Replace(string(loadContractAnswer(t, "portal-handoff"))))
	sandholdDashHandoff = func(w http.ResponseWriter, r *http.Request) {
		got, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(answer)
	}
	t.Cleanup(func() { sandholdDashHandoff = nil })
	return &got
}

func TestSandholdOpenSignsIn(t *testing.T) {
	calls, node := sandholdDashEnv(t, false)
	sent := sandholdHandoffNode(t, node)
	tok := strings.Repeat("ab", 32)
	if code, _ := sandholdDashCall(t, http.MethodPost, "/api/terminal/sandbox/sandhold/open", `{}`, ""); code != http.StatusForbidden || len(*calls) != 0 {
		t.Fatalf("open without the confirm token: %d, node calls %v", code, *calls)
	}
	if code, _ := sandholdDashCall(t, http.MethodPost, "/api/terminal/sandbox/sandhold/open", `{"page":"//evil.example"}`, tok); code != http.StatusBadRequest {
		t.Fatalf("a page outside the portal: %d", code)
	}
	code, body := sandholdDashCall(t, http.MethodPost, "/api/terminal/sandbox/sandhold/open", `{"page":"/sandboxes"}`, tok)
	if code != 200 {
		t.Fatalf("open %d %s", code, body)
	}
	var v sandholdOpenView
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	if !v.SignedIn || v.URL != node+"/app/#/handoff?code="+sandholdTestHandoff || v.Via != "key" || v.Node != node || v.Note != "" || v.ExpiresAt == "" {
		t.Errorf("open %+v", v)
	}
	if strings.Contains(body, sandholdTestKey) {
		t.Fatalf("the key reached the browser: %s", body)
	}
	if strings.Join(*calls, "\n") != "POST /v1/portal/handoff key=yes" {
		t.Errorf("node calls %v", *calls)
	}
	var req map[string]string
	_ = json.Unmarshal(*sent, &req)
	if req["next"] != "/sandboxes" || !strings.HasPrefix(req["client"], "Observer") {
		t.Errorf("request %s", *sent)
	}
}

func TestSandholdOpenOlderNode(t *testing.T) {
	_, node := sandholdDashEnv(t, false)
	code, body := sandholdDashCall(t, http.MethodPost, "/api/terminal/sandbox/sandhold/open", `{}`, strings.Repeat("ab", 32))
	var v sandholdOpenView
	_ = json.Unmarshal([]byte(body), &v)
	if code != 200 || v.SignedIn || v.URL != node+"/app/" || !strings.Contains(v.Note, "older") || !strings.Contains(v.Note, "sign in there") {
		t.Fatalf("older node %d %s", code, body)
	}
	if strings.Contains(sandholdOldNodeNote("org"), "passkey") || !strings.Contains(sandholdOldNodeNote("org"), "org member") {
		t.Errorf("org note %q", sandholdOldNodeNote("org"))
	}
}

func TestSandholdOpenRefusesAnAgent(t *testing.T) {
	sandholdDashEnv(t, false)
	agent := func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return dashapi.InitiatorAgent, "s1"
	}
	req := httptest.NewRequest(http.MethodPost, "/api/terminal/sandbox/sandhold/open", strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	tok := strings.Repeat("ab", 32)
	req.Header.Set(hostedConfirmHeader, tok)
	req.AddCookie(&http.Cookie{Name: hostedConfirmCookie, Value: tok})
	w := httptest.NewRecorder()
	sandholdOpenHandler(agent)(w, req)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "agent_initiated") {
		t.Fatalf("agent open %d %s", w.Code, w.Body.String())
	}
}

func TestSandboxOpenCommand(t *testing.T) {
	_, node := sandholdDashEnv(t, false)
	sandholdHandoffNode(t, node)
	deps, _ := sandholdTestDeps(t)
	obs, err := hostedObserverDir()
	if err != nil {
		t.Fatal(err)
	}
	deps.observerDir = obs
	var opened []string
	deps.openBrowser = func(u string) { opened = append(opened, u) }
	var out bytes.Buffer
	if err := runSandholdOpen(context.Background(), &out, deps, "sandboxes"); err != nil {
		t.Fatalf("open: %v\n%s", err, out.String())
	}
	if len(opened) != 1 || opened[0] != node+"/app/#/handoff?code="+sandholdTestHandoff || !strings.Contains(out.String(), "signed in") {
		t.Fatalf("opened %v, said %q", opened, out.String())
	}
	if strings.Contains(out.String(), sandholdTestKey) || strings.Contains(out.String(), sandholdTestHandoff) {
		t.Errorf("printed the key or the link with a browser to open it: %q", out.String())
	}
	deps.openBrowser = nil
	out.Reset()
	if err := runSandholdOpen(context.Background(), &out, deps, ""); err != nil || !strings.Contains(out.String(), "Open this in your browser: "+node+"/app/#/handoff?code=") {
		t.Fatalf("--no-browser: %v %q", err, out.String())
	}
}
