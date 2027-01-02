//go:build !linux

package gitgateway

import "testing"

// ccodolo-agent is built for Linux only, so the tests that run it through git
// are in connect_git_linux_test.go.
func TestAgentConnectNeedsLinux(t *testing.T) {
	t.Skip("NOT RUN: ccodolo-agent builds for Linux only, so git is not run through its connect command on this system")
}
