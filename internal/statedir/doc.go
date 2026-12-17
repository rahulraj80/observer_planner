// Package statedir decides whether a directory Observer keeps its state in
// can be used, and says in one sentence what to do when it cannot.
//
// It exists because of the 2026-12-08 incident on a developer machine
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md): the state
// directory was a symlink whose target another program deleted. Every
// command then died with "ensure db dir: mkdir ~/.observer: file exists",
// which is what os.MkdirAll says about a dangling symlink and tells the
// reader nothing. Seven call sites built the directory by hand; this
// package is the one owner of that step.
//
// Two layers, kept apart on purpose:
//
//   - Classify is the rule table. It takes plain Facts and returns a
//     Verdict. It reads nothing, so every row has a test.
//   - Inspect gathers the Facts from the filesystem without writing, and
//     Ensure creates a directory that is merely missing. Both return the
//     Verdict with the path it applies to, which may be an ancestor.
//
// ClassifyError maps an error from a later write into the same Verdict
// vocabulary, so a caller whose own write failed can tell "my directory is
// gone" from a real fault elsewhere.
//
// The package imports no database, HTTP or file-watching package.
package statedir
