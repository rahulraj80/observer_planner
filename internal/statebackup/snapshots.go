package statebackup

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// SnapshotKind names the tool that took a filesystem snapshot.
type SnapshotKind string

// The snapshot layouts Observer knows how to read.
const (
	// Snapper keeps snapshots under <subvolume>/.snapshots/<n>/snapshot
	// (openSUSE, and Fedora with snapper's timeline).
	Snapper SnapshotKind = "snapper"
	// Timeshift keeps rsync snapshots under timeshift/snapshots/<name>/localhost
	// and btrfs ones under timeshift-btrfs/snapshots/<name>/@ and @home.
	Timeshift SnapshotKind = "timeshift"
	// ZFS exposes snapshots under <dataset>/.zfs/snapshot/<name>.
	ZFS SnapshotKind = "zfs"
)

// SnapshotCopy is one copy of a file found inside a filesystem snapshot.
type SnapshotCopy struct {
	Kind SnapshotKind
	// Path is where the copy is.
	Path string
	// Snapshot is the snapshot's own name or number.
	Snapshot string
	ModTime  time.Time
	Size     int64
}

// timeshiftRoots are where Timeshift mounts or keeps its snapshots.
var timeshiftRoots = []string{"/timeshift", "/run/timeshift/backup/timeshift", "/run/timeshift/backup/timeshift-btrfs"}

// FindInSnapshots looks for copies of the file at path inside the
// filesystem snapshots present on this machine, newest first. It only
// reads directory listings; a snapshot tool that is not installed costs a
// few failed lookups. fsRoot is "" on a real system; tests pass a
// directory that stands for "/".
func FindInSnapshots(path, fsRoot string) []SnapshotCopy {
	abs := filepath.Clean(path)
	if !filepath.IsAbs(abs) {
		return nil
	}
	on := func(p string) string { return filepath.Join(fsRoot, p) }
	var out []SnapshotCopy
	add := func(kind SnapshotKind, pattern, snapshotOf string) {
		matches, _ := filepath.Glob(pattern)
		for _, m := range matches {
			fi, err := os.Stat(m)
			if err != nil || !fi.Mode().IsRegular() {
				continue
			}
			name := ""
			if rest, ok := strings.CutPrefix(m, snapshotOf); ok {
				name = strings.SplitN(strings.TrimPrefix(rest, string(filepath.Separator)), string(filepath.Separator), 2)[0]
			}
			out = append(out, SnapshotCopy{Kind: kind, Path: m, Snapshot: name, ModTime: fi.ModTime(), Size: fi.Size()})
		}
	}
	// Snapper and ZFS keep snapshots inside the snapshotted tree, at the
	// top of the subvolume or dataset: try every directory above the file.
	for dir := filepath.Dir(abs); ; dir = filepath.Dir(dir) {
		rel, err := filepath.Rel(dir, abs)
		if err == nil {
			snapper := on(filepath.Join(dir, ".snapshots"))
			add(Snapper, filepath.Join(snapper, "*", "snapshot", rel), snapper)
			zfs := on(filepath.Join(dir, ".zfs", "snapshot"))
			add(ZFS, filepath.Join(zfs, "*", rel), zfs)
		}
		if dir == filepath.Dir(dir) {
			break
		}
	}
	for _, root := range timeshiftRoots {
		snaps := on(filepath.Join(root, "snapshots"))
		add(Timeshift, filepath.Join(snaps, "*", "localhost", abs), snaps)
		add(Timeshift, filepath.Join(snaps, "*", "@", abs), snaps)
		if rel, ok := strings.CutPrefix(abs, "/home/"); ok {
			add(Timeshift, filepath.Join(snaps, "*", "@home", rel), snaps)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].ModTime.After(out[j].ModTime) })
	return out
}
