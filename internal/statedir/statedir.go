package statedir

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// Verdict is the closed set of answers about a state directory.
type Verdict string

// The verdicts. OK and Missing are the only two a caller may proceed on:
// Missing means nothing is in the way and the directory can be created.
const (
	// OK: the path is a directory (a symlink to one counts).
	OK Verdict = "ok"
	// Missing: the path does not exist and nothing blocks creating it.
	Missing Verdict = "missing"
	// DanglingSymlink: the path, or one of its ancestors, is a symlink
	// whose target does not exist.
	DanglingSymlink Verdict = "dangling_symlink"
	// NotDirectory: the path, or one of its ancestors, exists and is not a
	// directory.
	NotDirectory Verdict = "not_directory"
	// NotPermitted: this user may not read or create the path.
	NotPermitted Verdict = "not_permitted"
	// ReadOnly: the filesystem is mounted read-only.
	ReadOnly Verdict = "read_only_filesystem"
	// NoSpace: the filesystem is full or over quota.
	NoSpace Verdict = "no_space"
	// Unknown: the filesystem answered with an error this table does not
	// name. The error is kept in Report.Cause.
	Unknown Verdict = "unknown"
)

// Usable reports whether a caller may go on to open files under the path.
func (v Verdict) Usable() bool { return v == OK }

// Facts is what Classify decides on. Gathered for the first path component,
// walking up from the wanted directory, that exists in any form.
type Facts struct {
	// Exists: the component exists (a symlink counts, whatever it points at).
	Exists bool
	// IsWanted: the component is the wanted directory itself, not an ancestor.
	IsWanted bool
	// IsSymlink: the component is a symbolic link.
	IsSymlink bool
	// TargetExists: following the component reaches something.
	TargetExists bool
	// TargetIsDir: following the component reaches a directory.
	TargetIsDir bool
	// Err is a filesystem error other than "does not exist", if one stopped
	// the walk.
	Err error
}

// rule is one row of the table: the first row whose match returns true wins.
type rule struct {
	name    string
	match   func(Facts) bool
	verdict Verdict
}

// rules is walked top-down. Order matters: an error outranks everything, a
// dangling link outranks "not a directory" (its target is nothing at all).
var rules = []rule{
	{"filesystem error", func(f Facts) bool { return f.Err != nil }, ""},
	{"nothing exists up to the root", func(f Facts) bool { return !f.Exists }, Missing},
	{"symlink to nothing", func(f Facts) bool { return f.IsSymlink && !f.TargetExists }, DanglingSymlink},
	{"exists and is not a directory", func(f Facts) bool { return !f.TargetIsDir }, NotDirectory},
	{"the wanted directory exists", func(f Facts) bool { return f.IsWanted }, OK},
	{"an ancestor directory exists", func(Facts) bool { return true }, Missing},
}

// Classify returns the verdict for one set of facts. It reads nothing.
func Classify(f Facts) Verdict {
	for _, r := range rules {
		if !r.match(f) {
			continue
		}
		if f.Err != nil {
			return ClassifyError(f.Err)
		}
		return r.verdict
	}
	return Unknown
}

// ClassifyError maps a filesystem error to a verdict. It is for an error
// returned by creating or writing under a state directory. An error it does
// not recognise is Unknown, never OK.
func ClassifyError(err error) Verdict {
	switch {
	case err == nil:
		return OK
	case errors.Is(err, syscall.EROFS):
		return ReadOnly
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return NoSpace
	case errors.Is(err, fs.ErrPermission):
		return NotPermitted
	case errors.Is(err, syscall.ENOTDIR):
		return NotDirectory
	case errors.Is(err, fs.ErrNotExist):
		return Missing
	}
	return Unknown
}

// Report is the answer about one wanted directory.
type Report struct {
	// Wanted is the directory that was asked about.
	Wanted string
	// At is the path the verdict applies to: Wanted itself or the ancestor
	// that is in the way.
	At string
	// Verdict is the answer.
	Verdict Verdict
	// LinkTarget is what At points at when it is a symlink.
	LinkTarget string
	// Cause is the filesystem error behind a NotPermitted, ReadOnly, NoSpace
	// or Unknown verdict, when there was one.
	Cause error
}

// Summary says what is wrong in one sentence, with no advice.
func (r Report) Summary() string {
	switch r.Verdict {
	case OK:
		return fmt.Sprintf("%s is a directory", r.Wanted)
	case Missing:
		return fmt.Sprintf("%s does not exist yet", r.Wanted)
	case DanglingSymlink:
		return fmt.Sprintf("%s is a symbolic link to %s, which does not exist", r.At, r.LinkTarget)
	case NotDirectory:
		return fmt.Sprintf("%s exists and is not a directory", r.At)
	case NotPermitted:
		return fmt.Sprintf("this user may not use %s", r.At)
	case ReadOnly:
		return fmt.Sprintf("%s is on a read-only filesystem", r.At)
	case NoSpace:
		return fmt.Sprintf("the filesystem holding %s is full", r.At)
	}
	if r.Cause != nil {
		return fmt.Sprintf("%s cannot be used: %v", r.At, r.Cause)
	}
	return fmt.Sprintf("%s cannot be used", r.At)
}

// Remedy says what the person should do, in one sentence. Empty when there
// is nothing to do.
func (r Report) Remedy() string {
	switch r.Verdict {
	case OK, Missing:
		return ""
	case DanglingSymlink:
		return fmt.Sprintf("If the data is gone, remove the link (rm %q) and run the command again to start with an empty directory; if you can restore %s, do that instead.", r.At, r.LinkTarget)
	case NotDirectory:
		return fmt.Sprintf("Move %s out of the way, then run the command again.", r.At)
	case NotPermitted:
		return fmt.Sprintf("Give this user ownership of %s, or point Observer at another directory.", r.At)
	case ReadOnly:
		return "Remount the filesystem read-write, or point Observer at a directory on a writable one."
	case NoSpace:
		return "Free some space on that filesystem, then run the command again."
	}
	return "Check the path by hand; Observer could not tell what is wrong with it."
}

// Error is what Ensure returns when the directory cannot be used. Its text
// is the summary followed by the remedy.
type Error struct {
	Report Report
}

// Error implements error.
func (e *Error) Error() string {
	s := "Observer's state directory cannot be used: " + e.Report.Summary() + "."
	if rem := e.Report.Remedy(); rem != "" {
		s += " " + rem
	}
	return s
}

// Unwrap returns the filesystem error behind the verdict, if any.
func (e *Error) Unwrap() error { return e.Report.Cause }

// AsError returns the *Error in err's chain, if there is one.
func AsError(err error) (*Error, bool) {
	var e *Error
	if errors.As(err, &e) {
		return e, true
	}
	return nil, false
}

// Inspect says whether dir can hold Observer's state. It writes nothing.
func Inspect(dir string) Report {
	wanted := filepath.Clean(dir)
	r := Report{Wanted: wanted, At: wanted}
	for p := wanted; ; p = filepath.Dir(p) {
		f, target := gather(p, p == wanted)
		if f.Exists || f.Err != nil {
			r.At, r.LinkTarget, r.Cause = p, target, f.Err
			r.Verdict = Classify(f)
			return r
		}
		if filepath.Dir(p) == p {
			r.Verdict = Classify(f)
			return r
		}
	}
}

// gather reads the facts about one path component.
func gather(p string, isWanted bool) (Facts, string) {
	f := Facts{IsWanted: isWanted}
	li, err := os.Lstat(p)
	// "Not a directory" here means an ancestor is a file: this component
	// does not exist, and the walk up will reach the file and name it.
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return f, ""
	}
	if err != nil {
		f.Err = err
		return f, ""
	}
	f.Exists = true
	target := ""
	if li.Mode()&os.ModeSymlink != 0 {
		f.IsSymlink = true
		if t, lerr := os.Readlink(p); lerr == nil {
			target = t
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(p), target)
			}
		}
	}
	si, err := os.Stat(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return f, target
	case err != nil:
		f.Err = err
		return f, target
	}
	f.TargetExists = true
	f.TargetIsDir = si.IsDir()
	return f, target
}

// Ensure makes dir usable: it returns nil when dir is a directory, creates
// it (and missing parents) with perm when nothing is in the way, and
// otherwise returns an *Error that names what is in the way and the remedy.
// It never removes or replaces anything.
func Ensure(dir string, perm os.FileMode) error {
	r := Inspect(dir)
	switch r.Verdict {
	case OK:
		return nil
	case Missing:
		if err := os.MkdirAll(r.Wanted, perm); err != nil {
			// The walk said nothing was in the way, so this is a property of
			// the filesystem (read-only, full, not ours) or a race with
			// another program. Look again so the report names what is there
			// now.
			after := Inspect(dir)
			if after.Verdict == OK {
				return nil
			}
			if after.Verdict == Missing {
				after.Verdict = ClassifyError(err)
				if after.Verdict == Missing || after.Verdict == OK {
					after.Verdict = Unknown
				}
				after.Cause = err
			}
			return &Error{Report: after}
		}
		return nil
	}
	return &Error{Report: r}
}

// DisposableSegment returns the first component of path that reads as a
// temporary or scratch location to a person or a cleanup tool ("tmp",
// "temp", or a name ending in one of them after a separator such as
// "home_tmp"), and whether there is one. It is a naming rule and looks at
// nothing on disk: state kept under such a name is deleted by people and by
// automated cleanups that judge a path by what it is called.
func DisposableSegment(path string) (string, bool) {
	for _, seg := range strings.FieldsFunc(filepath.ToSlash(filepath.Clean(path)), func(r rune) bool { return r == '/' }) {
		low := strings.ToLower(seg)
		for _, word := range []string{"tmp", "temp"} {
			if low == word || low == "."+word {
				return seg, true
			}
			for _, sep := range []string{"_", "-", "."} {
				if strings.HasSuffix(low, sep+word) || strings.HasPrefix(low, word+sep) {
					return seg, true
				}
			}
		}
	}
	return "", false
}
