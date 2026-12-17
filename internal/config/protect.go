package config

// This file holds the config types of [protect].

// ProtectConfig is how Observer looks after its own state and after the
// machine it runs on. Both halves are on by default and either can be
// switched off (owner's ruling 2026-12-14, after the state directory of a
// developer machine was deleted under a running daemon:
// notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md). Everything
// here is local: nothing in this section sends anything anywhere.
type ProtectConfig struct {
	// Monitor has the daemon watch itself: whether its database and state
	// directory are still there, and (footprint, below) how much CPU,
	// memory and disk it is using. When something is wrong it says so once,
	// parks the work that cannot succeed and keeps the proxy forwarding.
	// False turns the probes off; the daemon then behaves as it did before
	// this section existed. Default true.
	Monitor bool `toml:"monitor"`
	// Backup has the daemon keep copies of its critical files outside its
	// state directory, so a deleted directory can be restored. Default
	// true.
	Backup bool `toml:"backup"`
	// LogRepeatsPerMinute caps how many times the daemon writes one log
	// line (same level and message) per minute; further repeats are
	// counted and reported, not written. Debug lines are never capped.
	// Zero turns the cap off. Default 30.
	LogRepeatsPerMinute int `toml:"log_repeats_per_minute"`
	// BackupDir is where the copies go. Empty means a per-user data
	// directory outside the state directory (on Linux
	// ~/.local/state/superbased-observer/backup). It may be on another
	// disk. A directory inside the state directory is refused, because it
	// would be deleted with it.
	BackupDir string `toml:"backup_dir"`
	// BackupEveryHours is how often the daemon looks for changed files to
	// copy. A pass over an unchanged state directory writes nothing.
	// Default 6.
	BackupEveryHours int `toml:"backup_every_hours"`
	// BackupDatabaseEveryDays is how often a full copy of the database is
	// written to the backup directory. One copy is kept. The copy is skipped
	// when the database did not change since the last one, or when the
	// backup disk has no room for it. The database is large, so this is the
	// one backup that costs real disk writes: at the default, a 4 GB
	// database writes about 200 GB a year. 0 turns it off; the daemon can
	// then still recover a database whose file is deleted while it runs,
	// but not one lost while it is stopped. Default 7.
	BackupDatabaseEveryDays int `toml:"backup_database_every_days"`
	// Arrest has the daemon act when its own CPU, memory or disk use stays
	// over a limit below: first it limits itself to one CPU core, then it
	// stops capture and backups (the proxy and the dashboard keep
	// running), and for memory that still does not come down it restarts
	// itself in place. False leaves it reporting only. Needs monitor.
	// Default true.
	Arrest bool `toml:"arrest"`
	// CPUPercentLimit is the daemon's own average CPU use, in percent of
	// one core over ten minutes, above which it reports and acts. A healthy
	// daemon uses 5 to 30. 0 turns the check off. Default 100.
	CPUPercentLimit int `toml:"cpu_percent_limit"`
	// MemoryMBLimit is the daemon's own memory use above which it reports
	// and acts. A healthy daemon uses about 250. 0 turns the check off.
	// Default 2048.
	MemoryMBLimit int `toml:"memory_mb_limit"`
	// DiskWriteMBPerHourLimit is what the daemon may write to disk in any
	// hour before it reports and acts. 0 turns the check off. Default 3072.
	DiskWriteMBPerHourLimit int `toml:"disk_write_mb_per_hour_limit"`
	// Recover has the daemon act when its database or state directory
	// vanishes while it runs: it recreates the directory, writes the
	// database back from the handle it still holds, restores its copied
	// files, records what happened and restarts itself in place. False
	// leaves it parked and reporting, for a person to repair. Needs
	// monitor. Default true.
	Recover bool `toml:"recover"`
}
