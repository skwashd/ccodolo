//go:build !ccodolotest

package main

import "testing"

// A release build runs one ssh, by absolute path, and reads no variable to
// find it: the tests' override exists only under the ccodolotest build tag.
func TestSSHProgramIsFixedInTheReleaseBuild(t *testing.T) {
	t.Setenv("CCODOLO_TEST_SSH", "/tmp/evil")
	if got := sshProgram(); got != "/usr/bin/ssh" {
		t.Errorf("sshProgram() = %q", got)
	}
}
