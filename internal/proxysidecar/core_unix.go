//go:build unix

package proxysidecar

import "syscall"

// noCoreDumps sets this process's limit on the size of a core file to zero. The
// limit is inherited by iron-proxy, which is started after it, so neither can
// write its memory, real secrets included, to a file. It does not stop a
// process of the same user from reading the memory of iron-proxy in other ways:
// see docs/development/network-controls.md. It returns the error, and the proxy
// stops when it fails, because a limit that was asked for and is not set is a
// limit that is faked.
func noCoreDumps() error {
	return syscall.Setrlimit(syscall.RLIMIT_CORE, &syscall.Rlimit{Cur: 0, Max: 0})
}
