// Package footprint is Observer watching its own use of the machine.
//
// Observer runs on a person's own computer, all day, with their trust. On
// 2026-12-08 a daemon that had lost its database spent six days at two
// full CPU cores (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md).
// The cause was fixed; this package is for the next cause nobody has
// thought of. The owner's ruling (2026-12-14): Observer must notice when its
// CPU, memory or disk use is out of character, find the reason, say so
// loudly, and stop damaging the machine.
//
// The package is the judgement only: it is handed samples of the process's
// own use and answers with a level on a short ladder (Governor), and it
// turns stack dumps into "which part of Observer is busy" (Diagnose). It
// reads nothing and changes nothing; the daemon samples, and carries out
// each level (cmd/observer/footprint_wire.go):
//
//	Normal    nothing.
//	Polite    Observer limits itself to one CPU core.
//	SafeMode  capture and backups stop; the proxy and the
//	          dashboard keep running.
//	Restart   memory is still over its limit with everything parked, which
//	          only a restart in place gives back.
//
// Each step up is taken only when the level below did not bring use back
// under the limit, and each step down only after a calm period, so the
// daemon does not flap.
package footprint
