package dashboard

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// testDecisionToken is the double-submit pair the decision tests send.
const testDecisionToken = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// withDecisionConfirm adds what the page sends on a decision route: a JSON
// content type and the confirm header equal to the confirm cookie.
func withDecisionConfirm(req *http.Request) *http.Request {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(remoteConfirmHeader, testDecisionToken)
	req.AddCookie(&http.Cookie{Name: remoteConfirmCookie, Value: testDecisionToken})
	return req
}

// decisionRoutes are every guard decision route the approvals plan's D1
// covers, each with a body its handler would accept past the gate.
var decisionRoutes = []struct {
	method, path, body string
}{
	{http.MethodPost, "/api/guard/approvals", `{"rule_id":"R-110","scope":"global"}`},
	{http.MethodDelete, "/api/guard/approvals/1", ""},
	{http.MethodPost, "/api/guard/mcp/approve", `{"server":"s"}`},
	{http.MethodPost, "/api/guard/prompt/clear", `{"all":true}`},
	{http.MethodDelete, "/api/guard/prompt/allow/1", ""},
	{http.MethodPut, "/api/guard/policy", `{"content":""}`},
	{http.MethodPut, "/api/guard/policy/project", `{"project_root":"/x","content":""}`},
}

// TestDecisionRoutesNeedConfirmToken: a decision without the page's
// confirm pair is refused before anything is read or written (D1).
func TestDecisionRoutesNeedConfirmToken(t *testing.T) {
	s, _ := newTestServer(t)
	for _, rt := range decisionRoutes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "confirm token") {
				t.Fatalf("no confirm pair: %d %s, want 403 confirm token", rec.Code, rec.Body.String())
			}
		})
	}
}

// TestDecisionRoutesRefuseAnAgent: a decision the daemon attributes to an
// AI agent's process is refused 403 agent_initiated, confirm pair or not
// (D1, D6; MayConfirm row K2).
func TestDecisionRoutesRefuseAnAgent(t *testing.T) {
	s, _ := newTestServer(t)
	s.opts.LaunchCaller = func(context.Context, netip.AddrPort, netip.AddrPort) (string, string) {
		return dashapi.InitiatorAgent, "parent-session"
	}
	for _, rt := range decisionRoutes {
		t.Run(rt.method+" "+rt.path, func(t *testing.T) {
			req := withDecisionConfirm(httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body)))
			rec := httptest.NewRecorder()
			s.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), agentDecisionCode) {
				t.Fatalf("agent caller: %d %s, want 403 %s", rec.Code, rec.Body.String(), agentDecisionCode)
			}
		})
	}
}
