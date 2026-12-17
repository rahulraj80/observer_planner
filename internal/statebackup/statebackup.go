package statebackup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Decision is what the rule table says about one file.
type Decision string

// The decisions.
const (
	// Copy: the file is backed up.
	Copy Decision = "copy"
	// SkipDatabase: the database or one of its companion files.
	SkipDatabase Decision = "skip_database"
	// SkipRuntime: describes the running process only (a lock, a socket, a
	// log, a stamp, a temporary file); a copy would be wrong the moment it
	// is restored.
	SkipRuntime Decision = "skip_runtime"
	// SkipLarge: bigger than the size limit.
	SkipLarge Decision = "skip_large"
	// SkipNotRegular: a directory entry that is not a regular file.
	SkipNotRegular Decision = "skip_not_regular"
	// SkipOverBudget: the set of copies reached its file or size limit.
	SkipOverBudget Decision = "skip_over_budget"
)

// DefaultMaxFiles and DefaultMaxTotalBytes bound the whole set of copies,
// so a directory nobody foresaw cannot turn the backup into a large one.
// Files nearest the top of the state directory are taken first.
const (
	DefaultMaxFiles      = 2000
	DefaultMaxTotalBytes = 64 << 20
)

// DefaultMaxFileBytes is the size limit for one copied file. Configuration,
// keys, tokens, locks and policy caches are all far below it.
const DefaultMaxFileBytes = 1 << 20

// DefaultKeepVersions is how many older copies of one file are kept beside
// the newest.
const DefaultKeepVersions = 4

// maxDepth bounds the walk below the state directory.
const maxDepth = 4

// runtimeDirs are directories whose content is never copied.
var runtimeDirs = map[string]bool{
	"attach": true, // sockets and their locks
	"tmp":    true,
	"cache":  true,
	"logs":   true,
	"shims":  true, // rebuilt by `observer shell-wrap`
	// Prepared workspaces are checkouts of the developer's repositories:
	// large, and not Observer's state.
	"workspaces": true,
	// The evidence a footprint diagnosis saved (profiles and dumps).
	"footprint-diagnosis": true,
}

// fileRule is one row of the table; the first row that matches wins.
type fileRule struct {
	name     string
	match    func(base string) bool
	decision Decision
}

func hasSuffix(sufs ...string) func(string) bool {
	return func(base string) bool {
		for _, s := range sufs {
			if strings.HasSuffix(base, s) {
				return true
			}
		}
		return false
	}
}

func contains(subs ...string) func(string) bool {
	return func(base string) bool {
		for _, s := range subs {
			if strings.Contains(base, s) {
				return true
			}
		}
		return false
	}
}

var fileRules = []fileRule{
	{"SQLite databases and their companions", hasSuffix(".db", ".db-wal", ".db-shm", ".db-journal", ".sqlite", ".sqlite-wal", ".sqlite-shm"), SkipDatabase},
	{"locks and sockets", hasSuffix(".lock", ".sock", ".pid"), SkipRuntime},
	{"logs", hasSuffix(".log"), SkipRuntime},
	{"stamps", hasSuffix(".stamp"), SkipRuntime},
	{"temporary and set-aside files", contains(".tmp", ".aside-", ".bak-", ".partial"), SkipRuntime},
	{"spools the daemon drains", hasSuffix(".jsonl"), SkipRuntime},
	{"what this process is doing now", func(b string) bool { return b == "dashboard-listen.json" || b == "footprint.json" }, SkipRuntime},
}

// Classify applies the rule table to one directory entry. rel is the path
// below the state directory, with forward slashes.
func Classify(rel string, size int64, mode fs.FileMode, maxBytes int64) Decision {
	if !mode.IsRegular() {
		return SkipNotRegular
	}
	parts := strings.Split(rel, "/")
	for _, dir := range parts[:len(parts)-1] {
		if runtimeDirs[dir] {
			return SkipRuntime
		}
	}
	base := parts[len(parts)-1]
	for _, r := range fileRules {
		if r.match(base) {
			return r.decision
		}
	}
	if maxBytes > 0 && size > maxBytes {
		return SkipLarge
	}
	return Copy
}

// Options configures Run.
type Options struct {
	// MaxFileBytes is the size limit for one file. Zero means
	// DefaultMaxFileBytes.
	MaxFileBytes int64
	// MaxFiles and MaxTotalBytes bound the whole set. Zero means the
	// defaults.
	MaxFiles      int
	MaxTotalBytes int64
	// KeepVersions is how many older copies of a file are kept. Zero means
	// DefaultKeepVersions; negative keeps none.
	KeepVersions int
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

func (o Options) withDefaults() Options {
	if o.MaxFileBytes == 0 {
		o.MaxFileBytes = DefaultMaxFileBytes
	}
	if o.MaxFiles == 0 {
		o.MaxFiles = DefaultMaxFiles
	}
	if o.MaxTotalBytes == 0 {
		o.MaxTotalBytes = DefaultMaxTotalBytes
	}
	if o.KeepVersions == 0 {
		o.KeepVersions = DefaultKeepVersions
	}
	if o.KeepVersions < 0 {
		o.KeepVersions = 0
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// Entry is one file in the manifest.
type Entry struct {
	// Path is the file's path below the state directory, forward slashes.
	Path string `json:"path"`
	// SHA256 is the hex digest of the newest copy.
	SHA256 string `json:"sha256"`
	// Size is the newest copy's size in bytes.
	Size int64 `json:"size"`
	// Mode is the file's permission bits.
	Mode uint32 `json:"mode"`
	// CopiedAt is when the newest copy was written.
	CopiedAt time.Time `json:"copied_at"`
}

// Manifest describes what a backup directory holds.
type Manifest struct {
	// StateDir is the directory the copies came from.
	StateDir string `json:"state_dir"`
	// UpdatedAt is when a pass last changed anything.
	UpdatedAt time.Time `json:"updated_at"`
	// CheckedAt is when a pass last ran, changed or not.
	CheckedAt time.Time `json:"checked_at"`
	// Files is every file currently backed up, sorted by path.
	Files []Entry `json:"files"`
}

// Result is what one pass did.
type Result struct {
	// Copied is how many files were written because they were new or had
	// changed.
	Copied int
	// Unchanged is how many files already had an identical copy.
	Unchanged int
	// BytesWritten is the total size of the copies written.
	BytesWritten int64
	// Skipped counts the files not copied, by decision.
	Skipped map[Decision]int
}

const (
	filesDir     = "files"
	manifestName = "manifest.json"
	readmeName   = "README.txt"
	readmeText   = "This folder holds SuperBased Observer's own backup copies of its settings,\n" +
		"keys and policy files. Observer restores from it when its state directory is\n" +
		"deleted. Do not delete it while Observer is installed. To stop these copies,\n" +
		"set `backup = false` under [protect] in Observer's config.toml.\n"
)

// ReadManifest returns the manifest of backupDir. A directory with no
// manifest yields an empty one and no error.
func ReadManifest(backupDir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(filepath.Join(backupDir, manifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return m, nil
	}
	if err != nil {
		return m, fmt.Errorf("statebackup.ReadManifest: %w", err)
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return m, fmt.Errorf("statebackup.ReadManifest: %w", err)
	}
	return m, nil
}

// Run makes backupDir hold a current copy of every file of stateDir the
// rule table selects. It writes only what changed. A file that has gone
// from stateDir keeps its last copy: a deleted file is exactly what a
// backup is for.
func Run(stateDir, backupDir string, opts Options) (Result, error) {
	opts = opts.withDefaults()
	res := Result{Skipped: map[Decision]int{}}
	prev, err := ReadManifest(backupDir)
	if err != nil {
		// A manifest that cannot be read is rebuilt from what is copied now.
		prev = Manifest{}
	}
	known := map[string]Entry{}
	for _, e := range prev.Files {
		known[e.Path] = e
	}
	if err := os.MkdirAll(filepath.Join(backupDir, filesDir), 0o700); err != nil {
		return res, fmt.Errorf("statebackup.Run: %w", err)
	}
	now := opts.Now()
	root := filepath.Clean(stateDir)
	type candidate struct {
		rel, path string
		depth     int
		info      fs.FileInfo
	}
	var cands []candidate
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if path == root {
				return werr
			}
			return nil // one unreadable entry does not stop the pass
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		depth := strings.Count(rel, "/") + 1
		if d.IsDir() {
			if runtimeDirs[d.Name()] || depth >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		if dec := Classify(rel, info.Size(), info.Mode(), opts.MaxFileBytes); dec != Copy {
			res.Skipped[dec]++
			return nil
		}
		cands = append(cands, candidate{rel: rel, path: path, depth: depth, info: info})
		return nil
	})
	if walkErr != nil {
		return res, fmt.Errorf("statebackup.Run: %w", walkErr)
	}
	// Nearest the top first: the settings and the keys live there, and
	// they must be inside the budget whatever a subdirectory holds.
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].depth != cands[j].depth {
			return cands[i].depth < cands[j].depth
		}
		return cands[i].rel < cands[j].rel
	})
	var total int64
	for n, c := range cands {
		if n >= opts.MaxFiles || total+c.info.Size() > opts.MaxTotalBytes {
			res.Skipped[SkipOverBudget]++
			continue
		}
		data, rerr := os.ReadFile(c.path)
		if rerr != nil {
			continue
		}
		total += int64(len(data))
		sum := sha256.Sum256(data)
		digest := hex.EncodeToString(sum[:])
		dst := filepath.Join(backupDir, filesDir, filepath.FromSlash(c.rel))
		if e, ok := known[c.rel]; ok && e.SHA256 == digest && sameOnDisk(dst, data) {
			res.Unchanged++
			continue
		}
		if werr := writeVersioned(dst, data, opts.KeepVersions); werr != nil {
			return res, fmt.Errorf("statebackup.Run: %s: %w", c.rel, werr)
		}
		known[c.rel] = Entry{Path: c.rel, SHA256: digest, Size: int64(len(data)), Mode: uint32(c.info.Mode().Perm()), CopiedAt: now}
		res.Copied++
		res.BytesWritten += int64(len(data))
	}
	if res.Copied == 0 && len(prev.Files) > 0 {
		// Nothing changed: the manifest is not rewritten, so an idle
		// machine writes nothing at all.
		return res, nil
	}
	m := Manifest{StateDir: root, UpdatedAt: now, CheckedAt: now}
	for _, e := range known {
		m.Files = append(m.Files, e)
	}
	sort.Slice(m.Files, func(i, j int) bool { return m.Files[i].Path < m.Files[j].Path })
	if err := writeManifest(backupDir, m); err != nil {
		return res, err
	}
	return res, nil
}

func sameOnDisk(dst string, data []byte) bool {
	have, err := os.ReadFile(dst)
	return err == nil && bytes.Equal(have, data)
}

// writeVersioned writes data to dst after shifting the existing copy to
// dst.~1, that one to dst.~2, and so on up to keep.
func writeVersioned(dst string, data []byte, keep int) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	if _, err := os.Stat(dst); err == nil {
		if keep > 0 {
			_ = os.Remove(versionPath(dst, keep))
			for i := keep - 1; i >= 1; i-- {
				_ = os.Rename(versionPath(dst, i), versionPath(dst, i+1))
			}
			if err := os.Rename(dst, versionPath(dst, 1)); err != nil {
				return err
			}
		}
	}
	return writeAtomic(dst, data)
}

func versionPath(dst string, n int) string { return fmt.Sprintf("%s.~%d", dst, n) }

// writeAtomic writes data to path through a temporary file in the same
// directory, readable by this user only.
func writeAtomic(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".statebackup-*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func writeManifest(backupDir string, m Manifest) error {
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("statebackup: encode manifest: %w", err)
	}
	if err := writeAtomic(filepath.Join(backupDir, manifestName), append(b, '\n')); err != nil {
		return fmt.Errorf("statebackup: write manifest: %w", err)
	}
	readme := filepath.Join(backupDir, readmeName)
	if _, err := os.Stat(readme); errors.Is(err, fs.ErrNotExist) {
		_ = writeAtomic(readme, []byte(readmeText))
	}
	return nil
}

// Restored is one file Restore put back.
type Restored struct {
	Path     string
	CopiedAt time.Time
}

// Restore puts back into stateDir every backed-up file that is missing
// there. It never overwrites a file that exists, and it creates stateDir's
// subdirectories as needed but not stateDir itself: whether that directory
// may be created is the caller's decision.
func Restore(backupDir, stateDir string) ([]Restored, error) {
	m, err := ReadManifest(backupDir)
	if err != nil {
		return nil, err
	}
	var out []Restored
	for _, e := range m.Files {
		dst := filepath.Join(stateDir, filepath.FromSlash(e.Path))
		if _, serr := os.Lstat(dst); serr == nil {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(backupDir, filesDir, filepath.FromSlash(e.Path)))
		if rerr != nil {
			continue
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != e.SHA256 {
			continue // a copy that does not match its digest is not restored
		}
		if merr := os.MkdirAll(filepath.Dir(dst), 0o700); merr != nil {
			return out, fmt.Errorf("statebackup.Restore: %w", merr)
		}
		if werr := writeAtomic(dst, data); werr != nil {
			return out, fmt.Errorf("statebackup.Restore: %s: %w", e.Path, werr)
		}
		if e.Mode != 0 {
			_ = os.Chmod(dst, fs.FileMode(e.Mode))
		}
		out = append(out, Restored{Path: e.Path, CopiedAt: e.CopiedAt})
	}
	return out, nil
}

// DefaultDir returns the directory under which the copies go when the user
// names none (each state directory gets its own folder there, SetName):
// a per-user data directory that is not under the state directory and is
// not a cache, so neither a deleted state directory nor a cache cleanup
// takes it. goos is runtime.GOOS; getenv reads the environment.
func DefaultDir(goos, home string, getenv func(string) string) string {
	switch goos {
	case "windows":
		if d := getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "SuperBased", "observer-backup")
		}
		return filepath.Join(home, "AppData", "Local", "SuperBased", "observer-backup")
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "SuperBased", "observer-backup")
	}
	if d := getenv("XDG_STATE_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "superbased-observer", "backup")
	}
	return filepath.Join(home, ".local", "state", "superbased-observer", "backup")
}

// SetName names the set of copies of one state directory, so two Observer
// profiles on one machine never share a backup directory: the directory's
// own name without a leading dot, and eight hex digits of the hash of its
// full path. The path is taken as written, not resolved, so the name stays
// the same when the directory is a link whose target is gone.
func SetName(stateDir string) string {
	clean := filepath.Clean(stateDir)
	base := strings.TrimLeft(filepath.Base(clean), ".")
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		b.WriteString("state")
	}
	sum := sha256.Sum256([]byte(clean))
	return b.String() + "-" + hex.EncodeToString(sum[:4])
}

// Inside reports whether dir is stateDir or lies under it. A backup
// directory inside the state directory is deleted with it and is refused.
func Inside(dir, stateDir string) bool {
	rel, err := filepath.Rel(filepath.Clean(stateDir), filepath.Clean(dir))
	return err == nil && (rel == "." || (!strings.HasPrefix(rel, "..") && !filepath.IsAbs(rel)))
}

// RestoreFromDir puts back into stateDir every file of srcDir that the
// rule table would have copied and that is missing in stateDir. srcDir is a
// copy of the state directory made by something else, such as a
// filesystem snapshot. It never overwrites, and returns the paths it put
// back.
func RestoreFromDir(srcDir, stateDir string, opts Options) ([]string, error) {
	opts = opts.withDefaults()
	root := filepath.Clean(srcDir)
	type found struct {
		rel  string
		perm fs.FileMode
	}
	var files []found
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, werr error) error {
		if werr != nil {
			if path == root {
				return werr
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil || rel == "." {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if runtimeDirs[d.Name()] || strings.Count(rel, "/")+1 >= maxDepth {
				return filepath.SkipDir
			}
			return nil
		}
		info, ierr := d.Info()
		if ierr != nil || len(files) >= opts.MaxFiles || Classify(rel, info.Size(), info.Mode(), opts.MaxFileBytes) != Copy {
			return nil
		}
		files = append(files, found{rel: rel, perm: info.Mode().Perm()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("statebackup.RestoreFromDir: %w", err)
	}
	var out []string
	for _, f := range files {
		dst := filepath.Join(stateDir, filepath.FromSlash(f.rel))
		if _, serr := os.Lstat(dst); serr == nil {
			continue
		}
		data, rderr := os.ReadFile(filepath.Join(root, filepath.FromSlash(f.rel)))
		if rderr != nil {
			continue
		}
		if merr := os.MkdirAll(filepath.Dir(dst), 0o700); merr != nil {
			return out, fmt.Errorf("statebackup.RestoreFromDir: %w", merr)
		}
		if werr := writeAtomic(dst, data); werr != nil {
			return out, fmt.Errorf("statebackup.RestoreFromDir: %w", werr)
		}
		_ = os.Chmod(dst, f.perm)
		out = append(out, f.rel)
	}
	return out, nil
}
