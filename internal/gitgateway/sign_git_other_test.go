//go:build !linux

package gitgateway

import "testing"

// The signing program is built for Linux only: ccodolo-agent prints "runs on
// Linux only" elsewhere. So the tests that run git with it, in
// sign_git_linux_test.go, are not built here.
func TestSigningWithGitNeedsLinux(t *testing.T) {
	t.Skip("NOT RUN: ccodolo-ssh-sign is built for Linux only, so signing with real git through the helper is tested on Linux")
}
