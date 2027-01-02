package logline

import (
	"os"
	"path/filepath"
)

// OpenFile opens dir/name for appending, and returns it with the number of bytes
// it already holds. The file is made readable by anyone who can open the
// directory, whatever the umask: a sidecar runs as another user than the person
// who reads its log, and the person has to be able to read it. The directory is
// what keeps others out (sidecar/ is mode 0700). It is never executable.
func OpenFile(dir, name string) (f *os.File, size int64, err error) {
	f, err = os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644) //nolint:gosec // see above
	if err != nil {
		return nil, 0, err
	}
	_ = f.Chmod(0o644) //nolint:gosec // see above
	if fi, err := f.Stat(); err == nil {
		size = fi.Size()
	}
	return f, size, nil
}
