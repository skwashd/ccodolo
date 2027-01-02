package gitenv

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Real git: EMAIL is read only when user.email is not configured, and the
// launch always configures it through GIT_CONFIG_*. GIT_COMMITTER_EMAIL wins
// over the configured address. This is why IdentityVars has no EMAIL.
func TestRealGitEmailVariables(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("NOT RUN: git is not installed")
	}
	dir := t.TempDir()
	base := append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=a", "GIT_COMMITTER_NAME=a")
	git := func(env []string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	git(base, "init", "-q", "-b", "main")
	launch, err := Env(nil, nil, &Settings{Name: "Dave", Email: "dave@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	var cfg []string
	for k, v := range launch {
		cfg = append(cfg, k+"="+v)
	}
	committer := func(extra ...string) string {
		env := append(append(append([]string(nil), base...), cfg...), extra...)
		git(env, "commit", "-q", "--allow-empty", "-m", "x")
		for _, l := range strings.Split(git(env, "cat-file", "commit", "HEAD"), "\n") {
			if strings.HasPrefix(l, "committer ") {
				return l
			}
		}
		t.Fatal("no committer line")
		return ""
	}
	if got := committer(); !strings.Contains(got, "<dave@example.com>") {
		t.Fatalf("setup: %s", got)
	}
	if got := committer("EMAIL=other@example.net"); !strings.Contains(got, "<dave@example.com>") {
		t.Errorf("EMAIL changed the committer with user.email set: %s", got)
	}
	if got := committer("GIT_COMMITTER_EMAIL=other@example.net"); !strings.Contains(got, "<other@example.net>") {
		t.Errorf("GIT_COMMITTER_EMAIL did not win: %s", got)
	}
}
