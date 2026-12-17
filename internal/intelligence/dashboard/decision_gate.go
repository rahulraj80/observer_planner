package dashboard

import (
	"net/http"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// decision_gate.go is the dashboard's one person check for a DECISION route:
// a route that widens or narrows what the guard lets an agent do (grant or
// revoke an exception, trust an MCP server, clear a prompt reconsider grant,
// save a guard policy layer, reject a held launch). Approvals plan phase 0,
// defects D1 and D6 (docs/plans/approvals-inbox-plan-2026-12-15.md 1.5, 3.1;
// ledger APPROVALS-1).
//
// Two checks, in order:
//
//  1. The double-submit confirm token (requireJSONConfirm): a JSON body and
//     the X-Observer-Confirm header equal to the sb_remote_confirm cookie, so
//     a cross-site form or a bare curl without the page's token is refused.
//     The CLI's dashverbs send their own pair (dashCall), as for every other
//     owner-local write.
//  2. The caller: a request the daemon attributes to an AI agent's process
//     (launchOrigin, the same attribution a held launch's confirm uses:
//     agentlaunch.MayConfirm row K2) is refused 403 agent_initiated. A caller
//     inside an Observer box never reaches a handler (internal/callerid). An
//     unidentified caller keeps today's rights (row K3; ledger LAUNCH-2 and
//     APPROVALS-3 name the residual).

// decisionRefusal is the 403 body an agent's decision request gets.
type decisionRefusal struct {
	Error string `json:"error"`
	Code  string `json:"code"`
}

// agentDecisionCode is the refusal code, shared with the CLI twin routes'
// personOnly and the SandHold cards.
const agentDecisionCode = "agent_initiated"

// requirePersonDecision runs both checks for a decision route; what names
// the decision in the refusal ("grant a guard exception"). It writes the
// refusal itself and returns false when the request must not proceed. The
// caller has already checked the HTTP method.
func (s *Server) requirePersonDecision(w http.ResponseWriter, r *http.Request, what string) bool {
	if !requireJSONConfirm(w, r) {
		return false
	}
	return s.requirePersonCaller(w, r, what)
}

// requirePersonCaller is check 2 alone, for a route whose confirm token is
// already checked (the held-launch routes check it first for both verbs).
func (s *Server) requirePersonCaller(w http.ResponseWriter, r *http.Request, what string) bool {
	if initiator, _ := s.launchOrigin(r); initiator == dashapi.InitiatorAgent {
		writeJSONStatus(w, http.StatusForbidden, decisionRefusal{
			Error: "An AI agent asked to " + what + ". Only a person does that: decide it from your own browser or terminal.",
			Code:  agentDecisionCode,
		})
		return false
	}
	return true
}
