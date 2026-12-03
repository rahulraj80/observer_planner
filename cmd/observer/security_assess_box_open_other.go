//go:build !linux

package main

import (
	"fmt"
	"io"
	"os"
)

// hostedOpenNoFollow opens a regular file without following a link. The Linux build
// (terminal_sandbox_hosted_host.go) opens with O_NOFOLLOW; this build has no such flag, so the
// file is checked before and after it is opened: a link, a directory or any other kind of file is
// refused, and the opened file must be the very one the first check saw.
func hostedOpenNoFollow(p string) func() (io.ReadCloser, error) {
	return func() (io.ReadCloser, error) {
		before, err := os.Lstat(p)
		if err != nil {
			return nil, err
		}
		if !before.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", p)
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		if after, err := f.Stat(); err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
			_ = f.Close()
			return nil, fmt.Errorf("%s is not a regular file", p)
		}
		return f, nil
	}
}
