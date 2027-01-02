//go:build !linux

package proxysidecar

import "testing"

func listenersOf(t *testing.T, pid int) []string {
	t.Skip("NOT RUN: listing the sockets of a process needs /proc, which only Linux has")
	return nil
}
