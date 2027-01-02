//go:build linux

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// setCapabilityAttr needs CAP_SETFCAP, which root in a build step has.
func setCapabilityAttr(file string, value []byte) error {
	return syscall.Setxattr(file, capabilityAttr, value, 0)
}

// getCapabilityAttr needs no privilege. A file with no capabilities gives ENODATA.
func getCapabilityAttr(file string) ([]byte, error) {
	buf := make([]byte, 64)
	n, err := syscall.Getxattr(file, capabilityAttr, buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}

// processLimits is the lines of this process's status that limitLines picks.
func processLimits() string {
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return ""
	}
	return limitLines(string(status))
}

// capget(2) and capset(2), version 3: a header, and two words of each set.
// https://github.com/torvalds/linux/blob/master/include/uapi/linux/capability.h
const linuxCapabilityVersion3 = 0x20080522

type capHeader struct {
	version uint32
	pid     int32
}

type capData struct {
	effective, permitted, inheritable uint32
}

// PR_CAP_AMBIENT and PR_CAP_AMBIENT_RAISE of prctl(2).
const (
	prCapAmbient      = 47
	prCapAmbientRaise = 2
)

// raiseBindCapability makes NET_BIND_SERVICE effective, inheritable and ambient,
// when the file capability put it in the permitted set, and reports whether it
// did. Where the permitted set does not have it, which is every launch on
// Docker, it changes nothing: ports below 1024 are open to every user there.
//
// Effective is for this program's own listeners on ports 80 and 443. Ambient is
// for iron-proxy, which is not root and has no file capability: a child keeps
// what is ambient. The calls are made on every thread of the process, because a
// capability set belongs to a thread, and a child starts from any of them.
func raiseBindCapability() (bool, error) {
	const bit = uint32(1) << capNetBindService
	hdr := capHeader{version: linuxCapabilityVersion3}
	var data [2]capData
	if _, _, e := syscall.RawSyscall(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return false, e
	}
	if data[0].permitted&bit == 0 {
		return false, nil
	}
	data[0].effective |= bit
	data[0].inheritable |= bit
	if _, _, e := syscall.AllThreadsSyscall(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&hdr)), uintptr(unsafe.Pointer(&data[0])), 0); e != 0 {
		return false, e
	}
	if _, _, e := syscall.AllThreadsSyscall6(syscall.SYS_PRCTL, prCapAmbient, prCapAmbientRaise, capNetBindService, 0, 0, 0); e != 0 {
		return false, e
	}
	return true, nil
}
