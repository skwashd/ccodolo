//go:build linux

package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"syscall"
)

// loopbackName is the interface that the addresses are added to.
const loopbackName = "lo"

// runAddr is "ccodolo-agent addr <address>...". It adds each address to the
// loopback interface of the container it runs in, as `ip addr add <address>/32
// dev lo` does, and exits. A launch runs it once, in a container that shares the
// holder's network with only NET_ADMIN, because the image has no shell and no
// ip. It uses netlink, as ip does:
// https://man7.org/linux/man-pages/man7/netlink.7.html
// https://man7.org/linux/man-pages/man7/rtnetlink.7.html
func runAddr(args []string, stdout, stderr io.Writer) int {
	addrs, err := parseAddr(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
		return 2
	}
	if err := addToLoopback(loopbackName, addrs); err != nil {
		_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
		return 1
	}
	for _, a := range addrs {
		_, _ = fmt.Fprintf(stdout, "added %s\n", a)
	}
	return 0
}

// Message layout, from linux/netlink.h and linux/if_addr.h.
const (
	nlmsgHdrLen     = 16 // nlmsghdr: length, type, flags, sequence, port id
	ifaddrmsgLen    = 8  // ifaddrmsg: family, prefix length, flags, scope, index
	rtattrHdrLen    = 4  // rtattr: length, type
	ifaLocal        = 2  // IFA_LOCAL
	ifaAddress      = 1  // IFA_ADDRESS
	rtScopeUniverse = 0
)

// buildNewAddr returns the RTM_NEWADDR message that adds address, as a /32, to
// the interface with the index given. It asks for an acknowledgement, and
// fails if the address is there already (NLM_F_EXCL), which the caller treats
// as done.
func buildNewAddr(seq uint32, ifindex int, address netip.Addr) []byte {
	a4 := address.As4()
	attr := func(typ uint16) []byte {
		b := make([]byte, rtattrHdrLen+4)
		binary.NativeEndian.PutUint16(b[0:], uint16(rtattrHdrLen+4))
		binary.NativeEndian.PutUint16(b[2:], typ)
		copy(b[4:], a4[:])
		return b
	}
	body := make([]byte, ifaddrmsgLen)
	body[0] = syscall.AF_INET
	body[1] = 32
	body[3] = rtScopeUniverse
	binary.NativeEndian.PutUint32(body[4:], uint32(ifindex))
	body = append(body, attr(ifaLocal)...)
	body = append(body, attr(ifaAddress)...)

	msg := make([]byte, nlmsgHdrLen, nlmsgHdrLen+len(body))
	binary.NativeEndian.PutUint32(msg[0:], uint32(nlmsgHdrLen+len(body)))
	binary.NativeEndian.PutUint16(msg[4:], syscall.RTM_NEWADDR)
	binary.NativeEndian.PutUint16(msg[6:], syscall.NLM_F_REQUEST|syscall.NLM_F_ACK|syscall.NLM_F_CREATE|syscall.NLM_F_EXCL)
	binary.NativeEndian.PutUint32(msg[8:], seq)
	return append(msg, body...)
}

// parseAck reads the kernel's answer to a request that asked for an
// acknowledgement: an NLMSG_ERROR message whose error is 0 on success and a
// negative errno otherwise. It returns the errno, or nil.
func parseAck(seq uint32, b []byte) error {
	for len(b) >= nlmsgHdrLen {
		length := int(binary.NativeEndian.Uint32(b[0:]))
		typ := binary.NativeEndian.Uint16(b[4:])
		if length < nlmsgHdrLen || length > len(b) {
			return errors.New("the kernel's answer was cut short")
		}
		if binary.NativeEndian.Uint32(b[8:]) == seq && typ == syscall.NLMSG_ERROR {
			if length < nlmsgHdrLen+4 {
				return errors.New("the kernel's answer has no error code")
			}
			code := int32(binary.NativeEndian.Uint32(b[nlmsgHdrLen:]))
			if code == 0 {
				return nil
			}
			return syscall.Errno(-code)
		}
		b = b[(length+3)&^3:]
	}
	return errors.New("the kernel did not acknowledge the request")
}

// addToLoopback adds each address to the interface. An address that is there
// already is not an error. Not run in the unit tests: it needs NET_ADMIN, and
// scripts/verify.sh container runs it.
func addToLoopback(name string, addrs []netip.Addr) error {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return fmt.Errorf("finding the interface %s: %w", name, err)
	}
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_CLOEXEC, syscall.NETLINK_ROUTE)
	if err != nil {
		return fmt.Errorf("opening a netlink socket: %w", err)
	}
	defer func() { _ = syscall.Close(fd) }()
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return fmt.Errorf("binding the netlink socket: %w", err)
	}
	buf := make([]byte, os.Getpagesize())
	for i, a := range addrs {
		seq := uint32(i + 1)
		if err := syscall.Sendto(fd, buildNewAddr(seq, ifc.Index, a), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
			return fmt.Errorf("adding %s: %w", a, err)
		}
		n, _, err := syscall.Recvfrom(fd, buf, 0)
		if err != nil {
			return fmt.Errorf("adding %s: %w", a, err)
		}
		if err := parseAck(seq, buf[:n]); err != nil && !errors.Is(err, syscall.EEXIST) {
			return fmt.Errorf("adding %s to %s: %w", a, name, err)
		}
	}
	return nil
}
