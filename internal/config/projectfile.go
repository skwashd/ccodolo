package config

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/BurntSushi/toml"

	"github.com/skwashd/ccodolo/internal/fsutil"
)

// ErrChangedSinceRead is what ProjectFile.Save returns when the file is not what
// it was when it was read. Someone, or another ccodolo, wrote it in between, and
// writing over it would lose that.
var ErrChangedSinceRead = errors.New("the file changed since it was read")

// ProjectFile is a project's ccodolo.toml as it was read, for a command that
// changes one part of it, such as `ccodolo net allow`. Save writes it back the way
// --reconfigure does, and stops if the file is no longer what was read.
//
// What is kept: every key of every section, because Config has a field for all of
// them and a key it does not know is an error on load. What is lost, as with
// --reconfigure: comments, blank lines, the order of keys (they follow the order
// of Config), and the way an array was laid out.
type ProjectFile struct {
	Path   string
	Config *Config
	sum    [sha256.Size]byte
	exists bool
}

// ReadProjectFile reads the project's ccodolo.toml. A missing file is an empty
// config, and Save then writes a new file. Unlike Load it migrates nothing and
// merges nothing.
func ReadProjectFile(projectPath string) (*ProjectFile, error) {
	path := ProjectConfigPath(projectPath)
	f := &ProjectFile{Path: path}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		f.Config = &Config{}
		return f, nil
	case err != nil:
		return nil, err
	}
	cfg, err := loadFile(path)
	if err != nil {
		return nil, err
	}
	f.Config, f.exists, f.sum = cfg, true, sha256.Sum256(data)
	return f, nil
}

// Save writes the config to the file, through a temporary file in the same
// directory and a rename, so that a reader sees the old file or the new one. It
// returns ErrChangedSinceRead, and writes nothing, when the file is not what
// ReadProjectFile read. The check and the rename are two steps, so a write that
// lands between them is lost: the window is the time to encode a small file.
func (f *ProjectFile) Save() error {
	data, err := os.ReadFile(f.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if f.exists {
			return ErrChangedSinceRead
		}
	case err != nil:
		return err
	default:
		if !f.exists || sha256.Sum256(data) != f.sum {
			return ErrChangedSinceRead
		}
	}
	out, err := encode(f.Config)
	if err != nil {
		return err
	}
	target, err := writeTarget(f.Path)
	if err != nil {
		return err
	}
	if err := fsutil.WriteFile(target, out, filePerm(target)); err != nil {
		return fmt.Errorf("writing %s: %w", f.Path, err)
	}
	return nil
}

func encode(cfg *Config) ([]byte, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(cfg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeTarget is the path that a write to path has to replace. A config file
// that is a symbolic link, to a dotfiles repository for one, stays a link: the
// write goes beside the file it points to, by rename, so the link is kept and the
// target is updated whole. Links are followed to the end, a chain included, and a
// relative link is read from the directory of the link. A link that leads to
// nothing is followed too, and the file is made where it points, which is what
// os.Create did before the write went by rename. It stops at 40 links.
func writeTarget(path string) (string, error) {
	for range 40 {
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&fs.ModeSymlink == 0 {
			return path, nil
		}
		dest, err := os.Readlink(path)
		if err != nil {
			return "", err
		}
		if !filepath.IsAbs(dest) {
			dest = filepath.Join(filepath.Dir(path), dest)
		}
		path = dest
	}
	return "", fmt.Errorf("%s is a chain of more than 40 symbolic links", path)
}

// filePerm is the mode of the file at path, or 0644 when there is none.
func filePerm(path string) fs.FileMode {
	if fi, err := os.Stat(path); err == nil {
		return fi.Mode().Perm()
	}
	return 0o644
}
