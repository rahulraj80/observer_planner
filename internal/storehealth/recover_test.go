package storehealth

import "testing"

func TestPlanRecoveryTable(t *testing.T) {
	cases := []struct {
		name    string
		f       RecoveryFacts
		act     bool
		db      DBAction
		restart bool
	}{
		{"failing calls only", RecoveryFacts{Cause: CauseStoreErrors, HasLifeline: true, HeldBytes: 100}, false, "", false},
		{"healthy", RecoveryFacts{HasLifeline: true}, false, "", false},
		{"directory deleted", RecoveryFacts{Cause: CauseStateDir, HasLifeline: true, HeldBytes: 100}, true, DBRestore, true},
		{"database deleted", RecoveryFacts{Cause: CauseDatabaseMissing, HasLifeline: true, HeldBytes: 100}, true, DBRestore, true},
		{"directory deleted, no handle", RecoveryFacts{Cause: CauseStateDir}, true, DBNone, true},
		{"a hook created an empty database", RecoveryFacts{Cause: CauseDatabaseReplaced, HasLifeline: true, PathBytes: 4 << 20, HeldBytes: 3 << 30}, true, DBRestore, true},
		{"a person restored a full database", RecoveryFacts{Cause: CauseDatabaseReplaced, HasLifeline: true, PathBytes: 3 << 30, HeldBytes: 3 << 30}, true, DBRescue, true},
		{"replaced, no handle", RecoveryFacts{Cause: CauseDatabaseReplaced, PathBytes: 10}, true, DBNone, true},
	}
	for _, c := range cases {
		got := PlanRecovery(c.f)
		if got.Act != c.act || got.DB != c.db || got.Restart != c.restart {
			t.Errorf("%s: got %+v", c.name, got)
		}
		if got.Why == "" {
			t.Errorf("%s: a plan must say why", c.name)
		}
	}
}
