package docker

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

// fakeRepo makes the parts of a .git directory the guard looks at.
func fakeRepo(t *testing.T) (workdir, git string) {
	t.Helper()
	workdir = t.TempDir()
	git = filepath.Join(workdir, ".git")
	if err := os.MkdirAll(filepath.Join(git, "hooks"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(git, "config"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	return workdir, git
}

// isolateGitConfig keeps a core.hooksPath in the config of whoever runs the
// tests out of them.
func isolateGitConfig(t *testing.T) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
}

func guard(t *testing.T, workdir string) []bindMount {
	t.Helper()
	m, err := gitGuardMounts(&config.Config{}, workdir, "/w")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestGitGuardMounts(t *testing.T) {
	workdir, git := fakeRepo(t)
	want := []bindMount{
		// First, and writable: it stops the agent renaming .git away.
		{src: git, dst: "/w/.git"},
		{src: filepath.Join(git, "config"), dst: "/w/.git/config", readOnly: true},
		{src: filepath.Join(git, "hooks"), dst: "/w/.git/hooks", readOnly: true},
	}
	if got := guard(t, workdir); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}

	// Sparse checkouts use config.worktree.
	if err := os.WriteFile(filepath.Join(git, "config.worktree"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := guard(t, workdir); len(got) != 4 || got[2].dst != "/w/.git/config.worktree" || !got[2].readOnly {
		t.Errorf("config.worktree is not covered: %+v", got)
	}

	off := false
	if got, err := gitGuardMounts(&config.Config{ProtectGit: &off}, workdir, "/w"); err != nil || got != nil {
		t.Errorf("protect_git = false: got %+v, %v", got, err)
	}
	if got := guard(t, t.TempDir()); got != nil {
		t.Errorf("no .git: got %+v", got)
	}
}

func TestGitGuardGitFile(t *testing.T) {
	workdir := t.TempDir()
	file := filepath.Join(workdir, ".git")
	if err := os.WriteFile(file, []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	want := []bindMount{{src: file, dst: "/w/.git", readOnly: true}}
	if got := guard(t, workdir); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestGitGuardMissingHooksIsCreated(t *testing.T) {
	workdir, git := fakeRepo(t)
	hooks := filepath.Join(git, "hooks")
	if err := os.Remove(hooks); err != nil {
		t.Fatal(err)
	}
	mounts := guard(t, workdir)
	if _, err := os.Stat(hooks); err == nil {
		t.Fatal("gitGuardMounts must change nothing")
	}
	if got := mounts[len(mounts)-1]; got.src != hooks || !got.readOnly {
		t.Fatalf("a missing hooks is not covered: %+v", mounts)
	}
	if err := ensureGitHooksDir(mounts); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(hooks); err != nil || !info.IsDir() {
		t.Errorf("hooks was not created: %v", err)
	}
}

func TestGitGuardRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		plant func(t *testing.T, git string)
		want  string
	}{
		"commondir": {func(t *testing.T, git string) {
			if err := os.WriteFile(filepath.Join(git, "commondir"), []byte("../evil\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, "should not exist"},
		"config is a link": {func(t *testing.T, git string) {
			config := filepath.Join(git, "config")
			if err := os.Rename(config, config+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(config+".real", config); err != nil {
				t.Skip("no symbolic links here:", err)
			}
		}, "symbolic link"},
		"no config": {func(t *testing.T, git string) {
			if err := os.Remove(filepath.Join(git, "config")); err != nil {
				t.Fatal(err)
			}
		}, "protecting git"},
	} {
		t.Run(name, func(t *testing.T) {
			workdir, git := fakeRepo(t)
			tc.plant(t, git)
			// The launch stops at CheckMounts, before the image build.
			err := CheckMounts(RuntimeDocker, &config.Config{}, workdir, t.TempDir())
			if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "protect_git = false") {
				t.Errorf("got %v, want an error with %q and the way out", err, tc.want)
			}
		})
	}
}

func TestGitGuardNotice(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	workdir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", workdir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	set := func(v string) {
		t.Helper()
		if out, err := exec.Command("git", "-C", workdir, "config", "core.hooksPath", v).CombinedOutput(); err != nil {
			t.Fatalf("git config: %v\n%s", err, out)
		}
	}
	for _, tc := range []struct {
		path string
		want bool
	}{
		{".husky/_", true},
		{filepath.Join(workdir, "hooks"), true},
		{".git/hooks", false},
		{"../shared-hooks", false},
		{t.TempDir(), false},
	} {
		set(tc.path)
		if got := GitGuardNotice(&config.Config{}, workdir); (got != "") != tc.want {
			t.Errorf("core.hooksPath = %q: notice %q, want one: %v", tc.path, got, tc.want)
		}
	}
}

// A hook that is a symbolic link is still read only, but the file it names
// may not be.
func TestGitGuardNoticeLinkedHooks(t *testing.T) {
	isolateGitConfig(t)
	workdir, git := fakeRepo(t)
	hooks := filepath.Join(git, "hooks")
	link := func(name, target string) {
		t.Helper()
		if err := os.Symlink(target, filepath.Join(hooks, name)); err != nil {
			t.Skipf("cannot make a symbolic link: %v", err)
		}
	}
	notice := func() string { return GitGuardNotice(&config.Config{}, workdir) }

	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link("commit-msg", "pre-commit")                             // inside .git/hooks
	link("post-merge", filepath.Join(t.TempDir(), "post-merge")) // outside the working directory
	link("pre-rebase.sample", "../../scripts/pre-rebase")        // git does not run it
	if got := notice(); got != "" {
		t.Fatalf("got %q, want no notice", got)
	}

	link("pre-push", "../../scripts/pre-push")                     // relative, and the file is not there yet
	link("post-checkout", filepath.Join(workdir, "post-checkout")) // absolute
	link("update", "../info/update")                               // .git is writable too
	got := notice()
	for _, name := range []string{"pre-push", "post-checkout", "update"} {
		if !strings.Contains(got, name) {
			t.Errorf("%s is missing from %q", name, got)
		}
	}
	for _, name := range []string{"pre-commit", "commit-msg", "post-merge", "pre-rebase"} {
		if strings.Contains(got, name) {
			t.Errorf("%s should not be in %q", name, got)
		}
	}

	off := false
	if got := GitGuardNotice(&config.Config{ProtectGit: &off}, workdir); got != "" {
		t.Errorf("protect_git = false: got %q", got)
	}
}

// With core.hooksPath set, git runs nothing from .git/hooks.
func TestGitGuardNoticeHooksPathWinsOverLinks(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	isolateGitConfig(t)
	workdir := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", workdir).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}
	hooks := filepath.Join(workdir, ".git", "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(hooks, "pre-commit")); err != nil {
		t.Skipf("cannot make a symbolic link: %v", err)
	}
	if got := GitGuardNotice(&config.Config{}, workdir); !strings.Contains(got, "pre-commit") {
		t.Fatalf("got %q, want a notice that names pre-commit", got)
	}
	if out, err := exec.Command("git", "-C", workdir, "config", "core.hooksPath", t.TempDir()).CombinedOutput(); err != nil {
		t.Fatalf("git config: %v\n%s", err, out)
	}
	if got := GitGuardNotice(&config.Config{}, workdir); got != "" {
		t.Errorf("got %q, want no notice", got)
	}
}
