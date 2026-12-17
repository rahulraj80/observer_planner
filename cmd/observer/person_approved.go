package main

import (
	"net/http"

	"github.com/marmutapp/superbased-observer/internal/dashapi"
)

// personApprovedRequest reports whether a person-only route's request runs
// under the person's approval (dashapi.WithPersonApproval): the dashboard
// held an AI agent's request and the person approved it on the Approvals
// page or with `observer approvals approve`, or an exception the person
// made covers it (approvals plan 5.2). The routes' own agent refusals let
// such a request through; only the dashboard sets the mark.
func personApprovedRequest(r *http.Request) bool {
	_, ok := dashapi.PersonApproved(r.Context())
	return ok
}
