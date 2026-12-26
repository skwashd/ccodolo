package fsutil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// backupTimeFormat is the UTC timestamp in a backup name.
const backupTimeFormat = "20060102150405"

// maxBackupsPerSecond bounds the numbered suffixes tried when backups made in
// the same second already exist.
const maxBackupsPerSecond = 1000

// BackupAndReplace replaces the file at path with data, after copying the
// current file to <path>.bak.YYYYMMDDhhmmss (now, in UTC) in the same
// directory. It returns the backup's path, or "" when path did not exist, in
// which case the file is created with perm and there is nothing to back up.
//
//   - The backup has the original's permissions and is never overwritten. If
//     a backup for the same second exists, it is made as
//     <path>.bak.YYYYMMDDhhmmss.1, .2 and so on, up to .999, then fails.
//   - A failed backup leaves the original untouched and removes any partial
//     backup. The replacement is written to a temporary file in the same
//     directory and renamed over path, so a reader sees the old file or the
//     new one, never a mix. A failure there leaves the original in place; the
//     finished backup stays.
//   - The replacement keeps the original's permissions.
//   - If path is a symbolic link, the file it points to is backed up and
//     replaced, and the link stays a link. A link whose target does not exist
//     is an error.
//   - Missing parent directories are created (0o755).
//
// On Windows the permission bits are mostly ignored, as everywhere in Go, and
// the rename fails if another process holds the target open or the target is
// read-only; the error is returned and the original is left as it was.
func BackupAndReplace(path string, data []byte, perm fs.FileMode, now time.Time) (string, error) {
	target := path
	if info, err := os.Lstat(path); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return "", fmt.Errorf("resolving symbolic link %s: %w", path, err)
		}
		target = resolved
	}

	info, err := os.Stat(target)
	exists := err == nil
	switch {
	case err != nil && !errors.Is(err, fs.ErrNotExist):
		return "", err
	case exists && !info.Mode().IsRegular():
		return "", fmt.Errorf("%s is not a regular file", target)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	var backup string
	if exists {
		perm = info.Mode().Perm()
		backup, err = backupFile(target, perm, now)
		if err != nil {
			return "", fmt.Errorf("backing up %s: %w", target, err)
		}
	}

	if err := writeAtomic(target, data, perm); err != nil {
		return backup, err
	}
	return backup, nil
}

// backupFile copies src to a new file named for now and returns its path.
func backupFile(src string, perm fs.FileMode, now time.Time) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()

	base := src + ".bak." + now.UTC().Format(backupTimeFormat)
	for i := range maxBackupsPerSecond {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s.%d", base, i)
		}
		// O_EXCL is what makes "never overwrite" hold under a race.
		out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if err := copyAndClose(out, in, perm); err != nil {
			_ = os.Remove(name)
			return "", err
		}
		return name, nil
	}
	return "", fmt.Errorf("%d backups already exist for this second", maxBackupsPerSecond)
}

// copyAndClose copies in to out, sets the mode (the creation mode is subject
// to the umask), syncs and closes out.
func copyAndClose(out *os.File, in io.Reader, perm fs.FileMode) error {
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(perm); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// writeAtomic writes data to path through a temporary file in the same
// directory, then renames it over path.
func writeAtomic(path string, data []byte, perm fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// WriteFile writes data to path through a temporary file in the same
// directory and renames it over path, so a reader sees the old content or the
// new one. It makes no backup: use it for files ccodolo owns. Missing parent
// directories are created (0o755).
func WriteFile(path string, data []byte, perm fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeAtomic(path, data, perm)
}
