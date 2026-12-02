//go:build !sbo_omit_terminals && !sbo_omit_terminals_sandbox && !windows

package main

import "testing"

// TestSessionWaitUnlinked pins which backends a session wait is refused
// for: the hosted rows (their box sends no session id back), never a local
// row or an unknown id.
func TestSessionWaitUnlinked(t *testing.T) {
	for _, tc := range []struct {
		backend string
		want    bool
	}{
		{"sandhold", true},
		{"e2b", true},
		{" sandhold ", true},
		{"bwrap", false},
		{"auto", false},
		{"", false},
		{"no-such-row", false},
	} {
		if got := sessionWaitUnlinked(tc.backend); got != tc.want {
			t.Errorf("sessionWaitUnlinked(%q) = %v, want %v", tc.backend, got, tc.want)
		}
	}
}
