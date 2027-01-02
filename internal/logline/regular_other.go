//go:build !unix

package logline

import (
	"fmt"
	"os"
)

// OpenRegular opens a log file for reading and refuses anything that is not a
// regular file. Windows has no O_NOFOLLOW, and a link there needs a privilege that
// the sidecar's directory does not give a container, so the file is checked with
// Lstat before it is opened, and again after, by its descriptor. A race between the
// check and the open is possible there and is not closed. There are no FIFOs, and
// a device name such as NUL is not a regular file, so it is refused.
func OpenRegular(path string) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file, so it is not read", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file, so it is not read", path)
	}
	return f, nil
}
