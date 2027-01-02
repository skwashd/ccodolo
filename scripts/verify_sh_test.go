package scripts

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

// These tests catch mistakes in scripts/verify.sh that bash -n cannot, because
// nobody can run the container checks on every machine: a call that was pasted
// inside a quoted string is valid shell, and never runs.

func readVerify(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("verify.sh")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var singleQuoted = regexp.MustCompile(`(?s)'[^']*'`)

// Every function whose name ends in _checks is called, on a line of its own,
// outside a quoted string.
func TestEveryChecksFunctionIsCalled(t *testing.T) {
	src := readVerify(t)
	names := regexp.MustCompile(`(?m)^([a-z_]+_checks)\(\) \{`).FindAllStringSubmatch(src, -1)
	if len(names) == 0 {
		t.Fatal("found no *_checks functions")
	}
	// Drop comment lines first, because an apostrophe in one would pair with
	// the wrong quote, then single quoted strings, then look for calls.
	var kept []string
	for _, l := range strings.Split(src, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(l), "#") {
			kept = append(kept, l)
		}
	}
	bare := singleQuoted.ReplaceAllString(strings.Join(kept, "\n"), "''")
	for _, m := range names {
		call := regexp.MustCompile(`(?m)^\s+` + m[1] + `(\s|$)`)
		if !call.MatchString(bare) {
			t.Errorf("%s is defined in verify.sh and never called outside a quoted string", m[1])
		}
	}
}

// Every body given to sh -c in single quotes parses with sh -n.
func TestShellBodiesParse(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("NOT RUN: no sh on this machine")
	}
	bodies := regexp.MustCompile(`(?s)-c\s*\\?\s*'([^']*)'`).FindAllStringSubmatch(readVerify(t), -1)
	if len(bodies) == 0 {
		t.Fatal("found no sh -c bodies")
	}
	for _, m := range bodies {
		cmd := exec.Command(sh, "-n")
		cmd.Stdin = strings.NewReader(m[1])
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("a body does not parse with sh -n: %v\n%s\n%s", err, out, m[1])
		}
	}
}
