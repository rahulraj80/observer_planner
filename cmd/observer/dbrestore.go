package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmutapp/superbased-observer/internal/config"
	"github.com/marmutapp/superbased-observer/internal/statebackup"
)

// dbrestore.go: `observer db restore`, the hand-run end of the restore
// ladder (notes/incidents/2026-12-08-state-dir-deleted-under-daemon.md).
// It lists the earlier copies of the database it can find (Observer's own
// copies, copies a recovery saved, `observer db backup` files, and
// filesystem snapshots taken by snapper, Timeshift or ZFS) and restores
// from one of them, or from a file or directory the person names. It never
// deletes: a database at the path is moved aside, and only with --replace.

// dbRestoreSource is one place the database can be restored from.
type dbRestoreSource struct {
	// What says what kind of copy it is, in words.
	What    string
	Path    string
	ModTime time.Time
	Size    int64
	// Stage: open a copy of it, not the file itself (a snapshot filesystem
	// is usually read-only).
	Stage bool
}

// findDBRestoreSources lists every earlier copy of the database of cfg,
// newest first. fsRoot is "" on a real system.
func findDBRestoreSources(cfg config.Config, fsRoot string) []dbRestoreSource {
	dbPath := cfg.Observer.DBPath
	stateDir := filepath.Dir(dbPath)
	var out []dbRestoreSource
	addFile := func(what, p string, stage bool) {
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() {
			out = append(out, dbRestoreSource{What: what, Path: p, ModTime: fi.ModTime(), Size: fi.Size(), Stage: stage})
		}
	}
	for _, d := range findBackupDirs(cfg) {
		if !backupIsOf(d, stateDir) {
			continue
		}
		addFile("Observer's weekly copy", databaseBackupPath(d), false)
		rescued, _ := filepath.Glob(filepath.Join(d, "rescued", "*.db"))
		for _, p := range rescued {
			addFile("saved by a recovery", p, false)
		}
	}
	manual, _ := filepath.Glob(filepath.Join(stateDir, "backups", "*.db"))
	for _, p := range manual {
		addFile("`observer db backup`", p, false)
	}
	aside, _ := filepath.Glob(dbPath + ".displaced-*")
	for _, p := range aside {
		if !strings.HasSuffix(p, "-wal") && !strings.HasSuffix(p, "-shm") {
			addFile("moved aside earlier", p, true)
		}
	}
	for _, sc := range statebackup.FindInSnapshots(dbPath, fsRoot) {
		out = append(out, dbRestoreSource{What: fmt.Sprintf("%s snapshot %s", sc.Kind, sc.Snapshot), Path: sc.Path, ModTime: sc.ModTime, Size: sc.Size, Stage: true})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out
}

// runDBRestore restores the database of cfg from src. With replace, a
// database already at the path is moved aside first.
func runDBRestore(ctx context.Context, cfg config.Config, src dbRestoreSource, replace bool, out io.Writer) error {
	dbPath := cfg.Observer.DBPath
	if fi, err := os.Stat(src.Path); err == nil && fi.IsDir() {
		src.Path = filepath.Join(src.Path, filepath.Base(dbPath))
		src.Stage = true
	}
	if _, err := os.Stat(src.Path); err != nil {
		return fmt.Errorf("observer db restore: %w", err)
	}
	if err := ensureDBDir(dbPath); err != nil {
		return err
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	if _, err := os.Lstat(dbPath); err == nil {
		if !replace {
			return fmt.Errorf("observer db restore: a database is already at %s. Pass --replace to move it aside (it is renamed, not deleted) and restore over it", dbPath)
		}
		for _, suffix := range []string{"", "-wal", "-shm"} {
			p := dbPath + suffix
			if _, lerr := os.Lstat(p); lerr != nil {
				continue
			}
			asidePath := dbPath + ".displaced-" + stamp + suffix
			if rerr := os.Rename(p, asidePath); rerr != nil {
				return fmt.Errorf("observer db restore: move %s aside: %w", p, rerr)
			}
			fmt.Fprintf(out, "moved %s aside to %s\n", p, asidePath)
		}
	}
	if err := restoreDatabaseFromFile(ctx, src.Path, dbPath, src.Stage); err != nil {
		return fmt.Errorf("observer db restore: %s: %w", src.Path, err)
	}
	fmt.Fprintf(out, "restored the database to %s from %s\n", dbPath, src.Path)
	stateDir := filepath.Dir(dbPath)
	var files []string
	for _, d := range findBackupDirs(cfg) {
		if backupIsOf(d, stateDir) {
			if restored, err := statebackup.Restore(d, stateDir); err == nil {
				for _, r := range restored {
					files = append(files, r.Path)
				}
			}
		}
	}
	if src.Stage && filepath.Dir(src.Path) != stateDir {
		if more, err := statebackup.RestoreFromDir(filepath.Dir(src.Path), stateDir, statebackup.Options{}); err == nil {
			files = append(files, more...)
		}
	}
	if len(files) > 0 {
		fmt.Fprintf(out, "put back %d missing settings and key files\n", len(files))
	}
	fmt.Fprintln(out, "If the daemon is running, restart it so it uses the restored database: observer service restart")
	return nil
}

func newDBRestoreCmd() *cobra.Command {
	var (
		configPath string
		from       string
		latest     bool
		replace    bool
	)
	cmd := &cobra.Command{
		Use:   "restore",
		Short: "Restore the database from an earlier copy: Observer's own, a filesystem snapshot, or a file you name",
		Long: `Without flags, lists the earlier copies of the database Observer can find:
its own weekly copy, copies saved by a recovery, 'observer db backup' files,
and filesystem snapshots taken by snapper, Timeshift or ZFS.

--latest restores the newest of them. --from restores from a database file,
or from a directory that holds one (a copy of the state directory you
retrieved yourself). Settings and key files that are missing are put back
from the same place.

Nothing is deleted. A database already at the path stops the restore unless
--replace is given, and is then renamed, not removed.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg, err := config.Load(config.LoadOptions{GlobalPath: configPath})
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if from != "" && latest {
				return errors.New("observer db restore: give --from or --latest, not both")
			}
			if from != "" {
				return runDBRestore(cmd.Context(), cfg, dbRestoreSource{What: "named by --from", Path: from, Stage: true}, replace, out)
			}
			sources := findDBRestoreSources(cfg, "")
			if len(sources) == 0 {
				fmt.Fprintf(out, "no earlier copy of %s was found (no Observer copy, no `observer db backup` file, no snapper, Timeshift or ZFS snapshot holding it)\n", cfg.Observer.DBPath)
				if latest {
					return errors.New("observer db restore: nothing to restore from")
				}
				return nil
			}
			if latest {
				return runDBRestore(cmd.Context(), cfg, sources[0], replace, out)
			}
			fmt.Fprintf(out, "earlier copies of %s, newest first:\n\n", cfg.Observer.DBPath)
			for _, s := range sources {
				fmt.Fprintf(out, "  %s  %6d MB  %-28s %s\n", s.ModTime.UTC().Format("2006-01-02 15:04 UTC"), s.Size>>20, s.What, s.Path)
			}
			fmt.Fprintf(out, "\nrestore the newest:  observer db restore --latest\nrestore one of them: observer db restore --from <path>\n")
			return nil
		},
	}
	cmd.Flags().StringVar(&configPath, "config", "", "Path to config.toml")
	cmd.Flags().StringVar(&from, "from", "", "A database file, or a directory holding one, to restore from")
	cmd.Flags().BoolVar(&latest, "latest", false, "Restore from the newest copy found")
	cmd.Flags().BoolVar(&replace, "replace", false, "Move a database already at the path aside (renamed, not deleted) and restore over it")
	return cmd
}
