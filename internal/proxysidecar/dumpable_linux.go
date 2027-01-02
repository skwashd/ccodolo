//go:build linux

package proxysidecar

import "syscall"

// prSetDumpable is PR_SET_DUMPABLE of prctl(2).
const prSetDumpable = 4

// HardenProcess makes the proxy's own memory harder to read. It turns off core
// dumps, and marks the process as not dumpable, which stops a process of the
// same user from attaching to it with ptrace or reading /proc/PID/mem, and
// makes /proc/PID/environ and the rest of its /proc entry belong to root. The
// proxy holds the real secrets in its memory. iron-proxy, its child, is
// dumpable again after exec: the kernel resets the flag, so this does not
// reach it.
func HardenProcess() error {
	if err := noCoreDumps(); err != nil {
		return err
	}
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, prSetDumpable, 0, 0); e != 0 {
		return e
	}
	return nil
}
