package scripts

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// With no Docker server the mode prints its steps and NOT RUN, and exits. The
// trap that it sets must remove its own temporary files and the log of the
// script, and must not print anything on standard error (an unbound variable at
// exit, from a trap that expands a local late, did).
func TestNetworkAgentsLeavesNothingBehind(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("NOT RUN: bash is not on the path")
	}
	tmp := t.TempDir()
	fake := t.TempDir()
	// A docker that answers nothing, ahead of any real one.
	if err := os.WriteFile(filepath.Join(fake, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil { //nolint:gosec // a test script
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"network-agents", "codex"},
		{"network-agents", "kiro", "--deny", "--hosts=a.example,b.example"},
	} {
		cmd := exec.Command("bash", append([]string{"verify.sh"}, args...)...)
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp, "PATH="+fake+string(os.PathListSeparator)+os.Getenv("PATH"))
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v\n%s%s", args, err, stdout.String(), stderr.String())
		}
		if !strings.Contains(stdout.String(), "NOT RUN network-agents/") {
			t.Errorf("%v: no NOT RUN line:\n%s", args, stdout.String())
		}
		if stderr.Len() != 0 {
			t.Errorf("%v: standard error is not empty: %q", args, stderr.String())
		}
		left, err := os.ReadDir(tmp)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range left {
			t.Errorf("%v: left %s in TMPDIR", args, e.Name())
		}
	}
}

// Every trap in verify.sh that replaces the one at the top expands its names
// when it is set, in double quotes, and removes $LOG as well. A trap in single
// quotes expands a local at exit, when it is gone.
func TestTrapsExpandEarlyAndRemoveTheLog(t *testing.T) {
	for i, line := range strings.Split(readFile(t, "verify.sh"), "\n") {
		trim := strings.TrimSpace(line)
		if !strings.HasPrefix(trim, "trap ") || strings.Contains(trim, "trap 'rm -f \"$LOG\"' EXIT") || strings.Contains(trim, "apple_exit_cleanup") {
			continue
		}
		if strings.Contains(trim, " EXIT") && strings.Contains(trim, "docker rm \\$c") {
			continue // inside a bash -c body
		}
		if strings.HasPrefix(trim, "trap '") && strings.Contains(trim, "$tmp") {
			t.Errorf("verify.sh:%d: a trap in single quotes expands $tmp at exit: %s", i+1, trim)
		}
		if !strings.Contains(trim, "$LOG") {
			t.Errorf("verify.sh:%d: a trap that replaces the top one must remove $LOG too: %s", i+1, trim)
		}
	}
}
