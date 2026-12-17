package dashapi

import "context"

// personapproval.go marks a request the person approved (approvals plan
// docs/plans/approvals-inbox-plan-2026-12-15.md 5.2). A route that only a
// person may take (Connect to SandHold, Use SandHold, the hosted sandbox
// consent) refuses an AI agent's caller. The dashboard holds such a request
// instead (dashboard/person_hold.go) and, once the person approves it on the
// Approvals page or with `observer approvals approve`, replays exactly that
// request with this mark; or runs it with the mark at once when an exception
// the person made covers it. The route's own agent refusal then lets the
// marked request through. Only the dashboard sets the mark: a context value
// is never read from the wire.

type personApprovalKey struct{}

// PersonApproval says how the person approved a held request.
type PersonApproval struct {
	// RequestID is the held request ("h-..."), ExceptionID the exception
	// that covered it ("e-..."), one of the two.
	RequestID   string
	ExceptionID string
}

// WithPersonApproval marks ctx as running a request the person approved.
func WithPersonApproval(ctx context.Context, a PersonApproval) context.Context {
	return context.WithValue(ctx, personApprovalKey{}, a)
}

// PersonApproved returns the approval a request runs under, false when the
// person did not approve it (an ordinary request).
func PersonApproved(ctx context.Context) (PersonApproval, bool) {
	a, ok := ctx.Value(personApprovalKey{}).(PersonApproval)
	return a, ok
}
