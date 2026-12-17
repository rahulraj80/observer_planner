// Package statebackup keeps copies of Observer's small critical files
// outside its state directory, and puts them back.
//
// On 2026-12-08 a developer machine lost its whole state directory to
// another program's cleanup
// (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md). The
// database survived by luck; the configuration file, the guard's signing
// key and every token in the directory did not. The owner's ruling: Observer
// keeps regular copies of its critical files, restores from them, and does
// not wear out the disk doing it.
//
// What is copied is decided by a rule table (Classify), not by a list of
// file names, so a file a later feature adds to the state directory is
// covered the day it appears: every regular file up to MaxFileBytes is
// copied, except the database and its companions (they have their own
// path: the daemon keeps the database recoverable through its own open
// handle and the database backup), and except files that only describe the
// running process (locks, sockets, logs, stamps, temporary files).
//
// Writes are kept small on purpose: a file is copied only when its content
// changed, and the previous copies are kept as a few numbered versions. An
// unchanged state directory costs one read per file and no write.
//
// Restore never overwrites: it puts back only what is missing.
//
// The package reads and writes files and nothing else: no database, no
// network. The copies stay on the machine, in a directory only this user
// can read.
package statebackup
