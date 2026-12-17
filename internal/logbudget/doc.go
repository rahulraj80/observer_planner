// Package logbudget caps how often one log line may repeat.
//
// A daemon that meets the same fault on every tick writes the same line on
// every tick. On 2026-12-08 one machine wrote 67 MB of four lines in six
// days (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md). The
// cause of such a flood is never known in advance, so the cap is applied
// where every line passes: a slog.Handler that wraps the real one.
//
// The rule: within one window, a line (same level, same message) is written
// at most Limit times. The line after that is replaced by one notice that
// repeats are being held back, and when the line next appears in a later
// window it is preceded by a count of what was held back. Nothing is
// dropped silently, and a line that is not repeating is never touched.
//
// Attributes are not part of a line's identity. A flood usually varies
// them (a different file path each time), and a line identified with its
// attributes would never be seen to repeat.
//
// The package imports only the standard library.
package logbudget
