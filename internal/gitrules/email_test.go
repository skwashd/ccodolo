package gitrules

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// GitEmail is what real git writes, for the values that matter and for every
// two byte combination of the bytes git treats specially.
func TestGitEmailMatchesRealGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("NOT RUN: git is not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return string(out)
	}
	run("init", "-q", "-b", "main")
	committerOf := func(email string) string {
		cmd := exec.Command("git", "-c", "user.email="+email, "commit", "-q", "--allow-empty", "-m", "x")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "GIT_AUTHOR_NAME=a", "GIT_COMMITTER_NAME=a")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("commit with %q: %v\n%s", email, err, out)
		}
		for _, l := range strings.Split(run("cat-file", "commit", "HEAD"), "\n") {
			if rest, ok := strings.CutPrefix(l, "committer a <"); ok {
				return rest[:strings.Index(rest, "> ")]
			}
		}
		t.Fatal("no committer line")
		return ""
	}
	cases := []string{
		"a@b.c", " a@b.c", "a@b.c ", "\ta@b.c\t", ".a@b.c", "a@b.c.", ",a@b.c,", `"a@b.c"`, "'a@b.c'", "<a@b.c>",
		";a@b.c;", ":a@b.c:", "\\a@b.c\\", "-a@b.c-", "_a@b.c_", "+a@b.c+", "!a@b.c!", "(a@b.c)", "=a@b.c=", "/a@b.c/",
		"a b@c.d", "a<b@c.d", "a>b@c.d", "A@B.C", "é@b.c", "a@b.cé", "a@b.c\x7f", "\x7fa@b.c", "`a@b.c`", "a@b.c~",
	}
	// Every pair of the special bytes around an address.
	special := " ,:;<>\"\\'.-"
	for i := 0; i < len(special); i++ {
		for j := 0; j < len(special); j++ {
			cases = append(cases, string(special[i])+"a@b.c"+string(special[j]))
		}
	}
	for _, c := range cases {
		if got, want := GitEmail(c), committerOf(c); got != want {
			t.Errorf("GitEmail(%q) = %q, real git wrote %q", c, got, want)
		}
	}
}

func TestEmailProblem(t *testing.T) {
	for _, ok := range []string{"dave@example.com", "Dave.O'Neil@example.com", "a+b@c.d", "-a@b.c", ".a@b.c", "a@b.c."} {
		if p := EmailProblem(ok); p != "" {
			t.Errorf("%q: %s", ok, p)
		}
	}
	for _, bad := range []string{" a@b.c", "a@b.c ", ",a@b.c", "a@b.c;", `"a@b.c"`, "'a@b.c'", "a<b@c.d", "<a@b.c>", "\ta@b.c"} {
		p := EmailProblem(bad)
		if p == "" {
			t.Errorf("%q was accepted", bad)
		}
		if strings.Contains(p, "a@b") {
			t.Errorf("the message quotes the address: %s", p)
		}
	}
}
