//go:build unix

package logline

import (
	"fmt"
	"os"
	"syscall"
)

// OpenRegular opens a log file for reading in a way that cannot block and
// cannot follow a link, and refuses anything that is not a regular file. The
// directory of a session is written by the sidecar's user, so a sidecar that has
// been taken over could put a link to /dev/zero or a FIFO there, and the person
// who reads the log would hang. O_NOFOLLOW refuses a link, O_NONBLOCK keeps an
// open of a FIFO from waiting for a writer, and the descriptor is checked after
// it is open, so there is no gap between a check and the open.
func OpenRegular(path string) (*os.File, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	f := os.NewFile(uintptr(fd), path)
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
