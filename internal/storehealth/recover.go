package storehealth

// DBAction is what recovery does about the database.
type DBAction string

// The database actions.
const (
	// DBNone: nothing can or need be done about the database.
	DBNone DBAction = "none"
	// DBRestore: write the database the daemon still holds back to its
	// path, moving aside whatever is there.
	DBRestore DBAction = "restore"
	// DBRescue: keep the file now at the path, and write the database the
	// daemon still holds to the backup directory so nothing is lost.
	DBRescue DBAction = "rescue"
)

// RecoveryFacts is what the daemon knows when its store became
// unavailable.
type RecoveryFacts struct {
	Cause Cause
	// HasLifeline: the daemon holds a handle on the database it opened.
	HasLifeline bool
	// PathBytes is the size of the file now at the database path; zero
	// when there is none.
	PathBytes int64
	// HeldBytes is the size of the database behind the lifeline.
	HeldBytes int64
}

// RecoveryPlan is what to do.
type RecoveryPlan struct {
	// Act is false when the situation is not a lost store and recovery
	// must leave everything alone.
	Act bool
	DB  DBAction
	// Restart: restart the daemon in place afterwards, so every part of it
	// opens the database now at the path.
	Restart bool
	// Why says, in one sentence, why this plan.
	Why string
}

type recoveryRule struct {
	name string
	when func(RecoveryFacts) bool
	plan RecoveryPlan
}

// A file at the path under half the size of the database the daemon holds
// was created after the loss (a hook process starting on an empty
// directory creates one); a file of comparable size was put there on
// purpose and is not the daemon's to displace.
func freshFileAtPath(f RecoveryFacts) bool { return f.PathBytes*2 < f.HeldBytes }

// recoveryRules is ordered; the first row that matches decides.
var recoveryRules = []recoveryRule{
	{
		"store errors are not a lost store", func(f RecoveryFacts) bool {
			return f.Cause != CauseStateDir && f.Cause != CauseDatabaseMissing && f.Cause != CauseDatabaseReplaced
		},
		RecoveryPlan{Why: "the database file is in place; failing calls are not repaired by restoring a copy"},
	},
	{
		"no handle on the old database", func(f RecoveryFacts) bool { return !f.HasLifeline },
		RecoveryPlan{Act: true, DB: DBNone, Restart: true, Why: "the daemon holds no handle on the old database, so it repairs the directory and starts on a new one"},
	},
	{
		"directory or database gone", func(f RecoveryFacts) bool { return f.Cause == CauseStateDir || f.Cause == CauseDatabaseMissing },
		RecoveryPlan{Act: true, DB: DBRestore, Restart: true, Why: "the database file is gone and the daemon still holds it"},
	},
	{
		"replaced by a fresh, much smaller file", func(f RecoveryFacts) bool { return f.Cause == CauseDatabaseReplaced && freshFileAtPath(f) },
		RecoveryPlan{Act: true, DB: DBRestore, Restart: true, Why: "the file at the path is a new, nearly empty database created after the loss"},
	},
	{
		"replaced by a database of comparable size", func(f RecoveryFacts) bool { return f.Cause == CauseDatabaseReplaced },
		RecoveryPlan{Act: true, DB: DBRescue, Restart: true, Why: "somebody put a full database at the path; the daemon keeps it and saves the one it was using"},
	},
}

// PlanRecovery walks the rule table.
func PlanRecovery(f RecoveryFacts) RecoveryPlan {
	for _, r := range recoveryRules {
		if r.when(f) {
			return r.plan
		}
	}
	return RecoveryPlan{Why: "no rule matched"}
}
