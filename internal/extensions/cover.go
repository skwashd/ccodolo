package extensions

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/fsutil"
)

// Covering a repository file.
//
// Kiro and Antigravity have no option to skip the repository's MCP file, so
// a read-only mount puts an empty server list over it. Without a guard,
// `git add -A` in the container would commit the empty file. When the
// workdir is a git repository, the launch also sets a git clean filter for
// that one path through GIT_CONFIG_* variables. The filter prints the
// repository's real file, so git always records the true content, tracked or
// not. The attributes file applies to every repository in the container, so
// the filter prints the real file only when git runs in the covered working
// tree (git runs a filter from the top of the working tree), and passes its
// input through in a linked worktree, a submodule or another clone.
//
// The real file is reached through its directory, mounted read-only at
// coverOriginalDir: a mount of the file itself keeps the inode it had at
// launch, and a git pull that replaces the file on the host would leave the
// container with the old content.

const (
	coverDir         = "/etc/ccodolo/covers"
	coverOriginalDir = coverDir + "/original"
	coverAttributes  = coverDir + "/attributes"
	coverFilter      = "ccodolo-cover"
	gitConfigCount   = "GIT_CONFIG_COUNT"
)

// coverEmpty is the empty server list both agents read.
var coverEmpty = []byte("{\n  \"mcpServers\": {}\n}\n")

// cover names one repository file to cover.
type cover struct {
	// rel is the path in the repository, with slashes.
	rel string
	// agent names the directory under covers/ in the project directory.
	agent string
}

// coverPlan is what covering adds to a Launch.
type coverPlan struct {
	mounts   []config.Volume
	env      map[string]string
	files    []StaticFile
	notice   string
	reserved bool // GIT_CONFIG_* are ours
}

// StaticFile is a file ccodolo owns: the empty server list and git attributes
// of a covered file never change, the managed Claude Code settings do between
// launches. Apply writes it when it is missing or differs, atomically and with
// no backup.
type StaticFile struct {
	Path string
	Data []byte
}

// planCover returns the mounts, variables and files that cover c, or a zero
// plan when the repository has no such file. It stops the launch when the
// file, or a directory on the way, is a symbolic link, when the file is not
// a regular file, when git cannot say what attributes the path has, or when
// the repository sets a git filter for it. It changes nothing on disk.
func planCover(in *input, c cover) (coverPlan, error) {
	hostPath := filepath.Join(in.workdir, filepath.FromSlash(c.rel))
	present, err := checkCoverPath(in.workdir, c.rel)
	if err != nil {
		return coverPlan{}, err
	}
	if !present {
		return coverPlan{}, nil
	}

	project := filepath.Base(in.projectPath)
	containerWorkdir := path.Join("/workspace", project, filepath.Base(in.workdir))
	target := path.Join(containerWorkdir, c.rel)
	dir := filepath.Join(in.projectPath, "covers", c.agent)
	emptyPath := filepath.Join(dir, "empty.json")
	p := coverPlan{
		mounts: []config.Volume{{Host: emptyPath, Container: target, ReadOnly: true}},
		files:  []StaticFile{{Path: emptyPath, Data: coverEmpty}},
		notice: fmt.Sprintf("%s in the repository is covered by an empty server list, so its servers do not load", c.rel),
	}

	// Git in the container sees a repository only when .git is inside the
	// workdir: a parent repository is not mounted.
	if _, err := os.Lstat(filepath.Join(in.workdir, ".git")); errors.Is(err, fs.ErrNotExist) {
		return p, nil
	} else if err != nil {
		return coverPlan{}, err
	}
	if err := checkNoFilter(in.workdir, c.rel); err != nil {
		return coverPlan{}, err
	}

	attrPath := filepath.Join(dir, "attributes")
	p.mounts = append(p.mounts,
		config.Volume{Host: filepath.Dir(hostPath), Container: coverOriginalDir, ReadOnly: true},
		config.Volume{Host: attrPath, Container: coverAttributes, ReadOnly: true},
	)
	p.files = append(p.files, StaticFile{Path: attrPath, Data: []byte(c.rel + " filter=" + coverFilter + "\n")})
	env, err := gitConfigEnv(in.cfg.Environment, [][2]string{
		{"core.attributesFile", coverAttributes},
		{"filter." + coverFilter + ".clean", coverCleanCommand(containerWorkdir, path.Join(coverOriginalDir, path.Base(c.rel)))},
		// required needs a smudge command too: without one git fails when it checks the file out (stash, switch).
		{"filter." + coverFilter + ".smudge", "cat"},
		{"filter." + coverFilter + ".required", "true"},
	})
	if err != nil {
		return coverPlan{}, err
	}
	p.env = env
	p.reserved = true
	p.notice += "; git in the container keeps recording the real file. If the host replaces the file (git pull does), the cover is gone until the next launch"
	return p, nil
}

// coverCleanCommand is the clean filter: in the covered working tree it
// prints the real file, and anywhere else it prints its input unchanged. It
// reads all of its input first, so git never meets a closed pipe. Git expands
// %f in a filter command, so each % is doubled.
func coverCleanCommand(workdir, original string) string {
	cmd := fmt.Sprintf(`if [ "$(pwd -P)" = %s ]; then cat >/dev/null; cat %s; else cat; fi`, shellQuote(workdir), shellQuote(original))
	return strings.ReplaceAll(cmd, "%", "%%")
}

// shellQuote quotes s for sh as one word.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// apply adds the plan to l.
func (p coverPlan) apply(l *Launch) {
	if p.notice == "" {
		return
	}
	l.Mounts = append(l.Mounts, p.mounts...)
	l.Files = append(l.Files, p.files...)
	l.Notices = append(l.Notices, p.notice)
	if p.reserved {
		if l.Env == nil {
			l.Env = make(map[string]string)
		}
		for k, v := range p.env {
			l.Env[k] = v
		}
		l.Appended = append(l.Appended, gitConfigCount)
		l.ReservedPrefixes = append(l.ReservedPrefixes, "GIT_CONFIG_")
	}
}

// checkCoverPath reports whether the regular file rel exists under workdir.
// A symbolic link at the file or on the way to it is an error, because git
// does not filter a symbolic link and the mount would land on its target.
// Anything that exists and is not a regular file is an error too.
func checkCoverPath(workdir, rel string) (bool, error) {
	cur := workdir
	parts := strings.Split(rel, "/")
	for i, part := range parts {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return false, fmt.Errorf("%s is a symbolic link. ccodolo cannot cover it safely: git does not filter a symbolic link, and a mount would land on the file it points to. Replace it with a regular file, or remove mcp from ccodolo.toml", cur)
		}
		last := i == len(parts)-1
		switch {
		case last && !info.Mode().IsRegular():
			return false, fmt.Errorf("%s is not a regular file, so ccodolo cannot cover it. Remove it, or remove mcp from ccodolo.toml", cur)
		case !last && !info.IsDir():
			return false, fmt.Errorf("%s is not a directory, so ccodolo cannot cover %s", cur, rel)
		}
	}
	return true, nil
}

// checkNoFilter stops the launch when the repository sets a git filter for
// rel, including "unset" (-filter) and a bare "set": each defeats the clean
// filter ccodolo sets, and the empty file would be committed. It asks git
// the way the container will see it: the host user's global and system
// attributes and config are left out, and so is the repository's own
// core.attributesFile, which ccodolo's replaces.
func checkNoFilter(workdir, rel string) error {
	cmd := exec.Command("git", gitHostArgs(workdir, "check-attr", "-z", "filter", "--", rel)...)
	cmd.Dir = workdir
	cmd.Env = gitHostEnv()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("%s is covered, and git must say whether the repository sets a filter for it, but `git check-attr` failed in %s (%v: %s). Fix git, or remove mcp from ccodolo.toml", rel, workdir, err, strings.TrimSpace(stderr.String()))
	}
	// -z output: path NUL attribute NUL value NUL.
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) != 3 {
		return fmt.Errorf("%s is covered, but `git check-attr` printed something ccodolo cannot read. Remove mcp from ccodolo.toml, or report this", rel)
	}
	if fields[2] != "unspecified" {
		return fmt.Errorf("the repository sets the git filter attribute for %s (%s). ccodolo covers that file and needs its own filter there, or git would commit the empty file. Remove the attribute from .gitattributes or .git/info/attributes, or remove mcp from ccodolo.toml", rel, fields[2])
	}
	return nil
}

// gitHostArgs returns the arguments for a host-side git call that must not
// run anything the repository configures. core.fsmonitor in the repository's
// .git/config names a program that git runs when it reads the index, and
// git check-attr reads the index (tested on git 2.47.3: the program ran, twice),
// so it is turned off on the command line. safe.directory is read from the
// command line only, and the host user's global config is left out, so the
// working directory is named here, as it is spelled and with its symbolic
// links resolved: without it git refuses a repository the host user does not
// own, such as a shared checkout (git 2.35.2 and later).
func gitHostArgs(workdir string, args ...string) []string {
	out := []string{"-c", "core.attributesFile=" + os.DevNull, "-c", "core.fsmonitor=false", "-c", "safe.directory=" + workdir}
	if real, err := filepath.EvalSymlinks(workdir); err == nil && real != workdir {
		out = append(out, "-c", "safe.directory="+real)
	}
	return append(out, args...)
}

// gitHostEnv is the environment for the host-side git call: no host config
// and no system attributes. Nothing in it comes from the user's variables
// except what git needs to start on Windows.
func gitHostEnv() []string {
	env := []string{
		"GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_CONFIG_SYSTEM=" + os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TERMINAL_PROMPT=0",
	}
	if root := os.Getenv("SYSTEMROOT"); root != "" {
		env = append(env, "SYSTEMROOT="+root)
	}
	return env
}

// gitConfigEnv returns the GIT_CONFIG_COUNT, _KEY_n and _VALUE_n variables
// that add entries after any the [environment] already has. A count that is
// not a non-negative integer is an error.
func gitConfigEnv(environment map[string]string, entries [][2]string) (map[string]string, error) {
	n := 0
	if v, ok := environment[gitConfigCount]; ok {
		var err error
		n, err = strconv.Atoi(strings.TrimSpace(v))
		if err != nil || n < 0 {
			return nil, fmt.Errorf("[environment] %s must be a non-negative integer: ccodolo adds git config entries after it", gitConfigCount)
		}
	}
	env := make(map[string]string)
	for _, e := range entries {
		env["GIT_CONFIG_KEY_"+strconv.Itoa(n)] = e[0]
		env["GIT_CONFIG_VALUE_"+strconv.Itoa(n)] = e[1]
		n++
	}
	env[gitConfigCount] = strconv.Itoa(n)
	return env, nil
}

// writeStatic writes each static file that is missing or differs.
func writeStatic(files []StaticFile) error {
	for _, f := range files {
		if old, err := os.ReadFile(f.Path); err == nil && bytes.Equal(old, f.Data) {
			continue
		}
		if err := fsutil.WriteFile(f.Path, f.Data, 0o644); err != nil {
			return fmt.Errorf("writing %s: %w", f.Path, err)
		}
	}
	return nil
}
