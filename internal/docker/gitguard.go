package docker

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// gitOptOut ends every error about the git protection.
const gitOptOut = "fix it, or set protect_git = false in ccodolo.toml to launch without the protection (see docs/git-safety.md)"

// gitGuardMounts returns the mounts that keep the agent from changing the
// hooks and the config of the repository in workdir, which git on the host
// runs commands from. It changes nothing: see ensureGitHooksDir.
//
// The .git directory is mounted on itself, writable. That looks redundant and
// is not. Linux refuses to rename or remove a mount point, but it allows it
// for a directory that only contains some: without this mount, `mv .git x`
// and a new .git get around the read only mounts below it.
//
// A symbolic link is an error. The runtime would follow it inside the
// container, and the mount would land somewhere else or nowhere.
func gitGuardMounts(cfg *config.Config, workdir, containerWorkspace string) ([]bindMount, error) {
	if !cfg.GitProtected() {
		return nil, nil
	}
	host := filepath.Join(workdir, ".git")
	container := path.Join(containerWorkspace, ".git")

	info, err := os.Lstat(host)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("protecting git: %w", err)
	}
	if info.Mode().IsRegular() {
		// A linked worktree or a submodule: the file names the git directory,
		// so an agent that changes it picks the config the host reads.
		return []bindMount{{src: host, dst: container, readOnly: true}}, nil
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("protecting git: %s is not a directory or a regular file; %s", host, gitOptOut)
	}

	// Git writes commondir only in the directory of a linked worktree. In a
	// main .git it points git, and so the host, at another config.
	if _, err := os.Lstat(filepath.Join(host, "commondir")); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return nil, fmt.Errorf("protecting git: %w", err)
		}
		return nil, fmt.Errorf("protecting git: %s should not exist. It makes git read its config and hooks from another directory, and an earlier session may have left it there. Do not run git in this repository on the host until you have looked at it; %s",
			filepath.Join(host, "commondir"), gitOptOut)
	}

	mounts := []bindMount{{src: host, dst: container}}
	for _, entry := range []struct {
		name     string
		dir      bool
		optional bool
	}{
		{name: "config"},
		{name: "config.worktree", optional: true},
		{name: "hooks", dir: true, optional: true},
	} {
		src := filepath.Join(host, entry.name)
		info, err := os.Lstat(src)
		if errors.Is(err, fs.ErrNotExist) && entry.optional {
			// ensureGitHooksDir creates a missing hooks before the launch.
			if !entry.dir {
				continue
			}
		} else if err != nil {
			return nil, fmt.Errorf("protecting git: %w; %s", err, gitOptOut)
		} else if entry.dir != info.IsDir() || (!entry.dir && !info.Mode().IsRegular()) {
			return nil, fmt.Errorf("protecting git: %s is a symbolic link or not the kind of file git makes; %s", src, gitOptOut)
		}
		mounts = append(mounts, bindMount{src: src, dst: path.Join(container, entry.name), readOnly: true})
	}
	return mounts, nil
}

// ensureGitHooksDir creates the directories that mounts needs and the
// repository lacks: only ever .git/hooks, which git makes itself unless its
// templates are turned off. Without it the agent could create the directory,
// and the runtime would create it as root to have somewhere to mount.
func ensureGitHooksDir(mounts []bindMount) error {
	for _, m := range mounts {
		if filepath.Base(m.src) != "hooks" {
			continue
		}
		if err := os.Mkdir(m.src, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("protecting git: %w; %s", err, gitOptOut)
		}
	}
	return nil
}

// GitGuardNotice returns a note for a repository with hooks that the agent
// can change, or "". It knows two ways: core.hooksPath names a directory in
// the working tree, as Husky sets it, or a hook in .git/hooks is a symbolic
// link to a file there. Reading one key makes git run nothing.
//
// It looks no further. A hook manager such as pre-commit or Lefthook installs
// an ordinary file that reads its config from the working tree, and nothing
// here can tell what such a file reads.
func GitGuardNotice(cfg *config.Config, workdir string) string {
	if !cfg.GitProtected() {
		return ""
	}
	if _, err := os.Lstat(filepath.Join(workdir, ".git")); err != nil {
		return ""
	}
	// An error means the key is unset, or there is no git on the host.
	out, _ := exec.Command("git", "-C", workdir, "config", "--type=path", "--get", "core.hooksPath").Output()
	hooks := strings.TrimSpace(string(out))
	if hooks == "" {
		return linkedHooksNotice(workdir)
	}
	// Git now runs nothing from .git/hooks, so its links do not matter.
	abs := filepath.FromSlash(hooks)
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(workdir, abs)
	}
	if !agentCanChange(workdir, abs) {
		return ""
	}
	return fmt.Sprintf("core.hooksPath is %q, inside the working directory. The agent can change those hooks, and git on your host runs them. Review changes there before you commit on the host", hooks)
}

// linkedHooksNotice returns a note that names the hooks in .git/hooks that
// are symbolic links to files the agent can change, or "". The read only
// mount keeps the link as it is, and does nothing for the file it names.
//
// Only the link itself is read, not a chain of them, and the file need not
// exist: the agent can create it.
func linkedHooksNotice(workdir string) string {
	dir := filepath.Join(workdir, ".git", "hooks")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "" // no hooks, or .git is a file
	}
	var linked []string
	for _, e := range entries {
		// Git runs no file whose name ends in .sample.
		if e.Type()&fs.ModeSymlink == 0 || strings.HasSuffix(e.Name(), ".sample") {
			continue
		}
		target, err := os.Readlink(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(dir, target)
		}
		if agentCanChange(workdir, target) {
			linked = append(linked, e.Name())
		}
	}
	if len(linked) == 0 {
		return ""
	}
	return fmt.Sprintf(".git/hooks has symbolic links to files inside the working directory: %s. The agent can change those files, and git on your host runs them. Review changes there before you commit on the host", strings.Join(linked, ", "))
}

// agentCanChange reports whether the host path abs is one the agent can write
// to: inside the working directory, and not under .git/hooks, which is
// mounted read only.
func agentCanChange(workdir, abs string) bool {
	rel, err := filepath.Rel(workdir, abs)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	slash := filepath.ToSlash(rel)
	return slash != ".git/hooks" && !strings.HasPrefix(slash, ".git/hooks/")
}
