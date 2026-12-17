// Package storehealth is the one owner of the answer to "can this daemon
// use its database right now?".
//
// Before it existed every loop in the daemon met a missing database alone.
// On 2026-12-08 the state directory was deleted under a running daemon
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md): for six
// days each loop failed, logged and retried at full speed, and no part of
// the process knew the store was gone.
//
// The package is a small state machine with no I/O:
//
//   - Judge is the rule table. It takes the Facts one probe gathered (is the
//     state directory usable, is the database file still the file this
//     process opened) and the current run of store errors, and returns a
//     Verdict: healthy, degraded or unavailable, with a cause.
//   - Monitor holds the current verdict, tells subscribers when it changes
//     (and only then, so a fault is one log line, not one per tick), and
//     answers Available on the hot path with one atomic load.
//   - ClassifyError sorts a store error into "the store is failing",
//     "someone else holds the lock" and "not about the store".
//
// The daemon wires it in cmd/observer/storehealth_wire.go: a probe every
// few seconds, the watcher and other store-dependent work parked while the
// verdict is unavailable, and the proxy left alone, because the daemon is
// the proxy and a session routed through it must keep working.
package storehealth
