// Package approvals is the node's approvals core (approvals plan
// docs/plans/approvals-inbox-plan-2026-12-15.md, phases 1, 3 and 4 as built
// for the 2026-12-15 demo): request ids, the vocabulary of states and
// actions, the spans an Allow takes (once, for a while, always), and the
// small file-backed register of the person's exceptions and decisions.
//
// What is here:
//
//   - Ids. A held action is "h-" plus 32 hex digits (128 bits), an exception
//     "e-" plus 32 hex digits. Surfaces show the prefix and the first 8 hex
//     digits; Resolve accepts any unique prefix of at least 6 hex digits.
//   - Spans. "once" (this request only), "1h", "8h", "7d" (for a while) and
//     "always" (until the person removes it). A span other than once creates
//     an Exception that lets a later request of the same kind and subject run
//     without a hold; a request that carries a field marked to look at twice
//     is never covered (Covers).
//   - Store. Exceptions and a bounded history of decisions in one JSON file
//     beside the store (~/.observer/approvals.json), written atomically and
//     owner-only. It is the person's record: guard rule R-165 holds an
//     agent's write to it, as R-160 holds the rest of ~/.observer.
//
// Imports: no SQL, no HTTP (imports_test.go). Who may decide is the
// dashboard's (decision_gate.go, agentlaunch.MayConfirm); this package
// never sees a caller.
package approvals
