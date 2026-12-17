package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// guard_decide_daemon.go is how the CLI's guard decision verbs decide
// (approvals plan phase 0, defect D7; docs/plans/approvals-inbox-plan-
// 2026-12-15.md 3.1; ledger APPROVALS-1). A verb that widens what the guard
// lets an agent do (`guard approve`, `guard prompt allow`) no longer writes
// the database from its own process, where no daemon check could judge its
// caller: it sends the decision to the daemon's route (POST
// /api/guard/approvals, the one the Security page uses), which checks the
// confirm pair and refuses a caller it attributes to an AI agent (403
// agent_initiated), exactly as it does for the page. With no daemon
// running the verb refuses and says to start one.

// guardDecisionCall sends a decision to the daemon (dashCall); a test
// routes it to an in-process dashboard.
var guardDecisionCall = func(ctx context.Context, configPath, method, path string, body []byte) (dashResponse, error) {
	return dashCall(ctx, configPath, method, path, body)
}

// guardApprovalRequest is the route's body for one grant.
type guardApprovalRequest struct {
	RuleID          string  `json:"rule_id"`
	Scope           string  `json:"scope"`
	SessionID       string  `json:"session_id,omitempty"`
	ProjectRootHash string  `json:"project_root_hash,omitempty"`
	TTLHours        float64 `json:"ttl_hours"`
	Channel         string  `json:"channel"`
	GrantedBy       string  `json:"granted_by,omitempty"`
}

// guardApprovalAnswer is what the route answers for a grant.
type guardApprovalAnswer struct {
	ID        int64  `json:"id"`
	Existing  bool   `json:"existing"`
	ExpiresAt string `json:"expires_at"`
}

// guardApprovalAnchor is the scope a verb's flags name.
type guardApprovalAnchor struct {
	Scope, SessionID, ProjectRootHash string
}

// ttlHours is a verb's --ttl as the route's ttl_hours (0 = no expiry).
func ttlHours(ttl time.Duration) float64 {
	if ttl <= 0 {
		return 0
	}
	return ttl.Hours()
}

// grantGuardApprovalViaDaemon sends one grant to the daemon and returns its
// answer; a refusal comes back as an error carrying the daemon's reason.
func grantGuardApprovalViaDaemon(ctx context.Context, configPath, ruleID string, a guardApprovalAnchor, ttl time.Duration) (guardApprovalAnswer, error) {
	body, err := json.Marshal(guardApprovalRequest{
		RuleID: ruleID, Scope: a.Scope, SessionID: a.SessionID, ProjectRootHash: a.ProjectRootHash,
		TTLHours: ttlHours(ttl), Channel: "cli", GrantedBy: localOperatorIdentity(),
	})
	if err != nil {
		return guardApprovalAnswer{}, err
	}
	resp, err := guardDecisionCall(ctx, configPath, http.MethodPost, "/api/guard/approvals", body)
	if err != nil {
		return guardApprovalAnswer{}, err
	}
	if resp.Status != http.StatusOK {
		return guardApprovalAnswer{}, guardDecisionRefusal(ruleID, resp)
	}
	var out guardApprovalAnswer
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return guardApprovalAnswer{}, fmt.Errorf("read the daemon's answer: %w", err)
	}
	return out, nil
}

// guardDecisionRefusal turns a non-200 answer into the verb's error: the
// daemon's own reason, plus the next step for the refusals that have one.
func guardDecisionRefusal(ruleID string, resp dashResponse) error {
	reason := strings.TrimSpace(string(resp.Body))
	var coded struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	if json.Unmarshal(resp.Body, &coded) == nil && coded.Error != "" {
		reason = coded.Error
	}
	if strings.Contains(reason, "locked by org policy") {
		reason += fmt.Sprintf(" (your organization did not mark this rule overridable; request access with `observer request access %s`)", ruleID)
	}
	return &dashCallError{dashExitRefused, errors.New(reason)}
}
