//go:build linux

package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"testing"
)

func TestBuildNewAddrLayout(t *testing.T) {
	msg := buildNewAddr(7, 1, netip.MustParseAddr("10.20.0.15"))
	if got := int(binary.NativeEndian.Uint32(msg[0:])); got != len(msg) {
		t.Errorf("nlmsg_len = %d, message is %d bytes", got, len(msg))
	}
	if typ := binary.NativeEndian.Uint16(msg[4:]); typ != syscall.RTM_NEWADDR {
		t.Errorf("type = %d, want RTM_NEWADDR", typ)
	}
	flags := binary.NativeEndian.Uint16(msg[6:])
	for _, f := range []uint16{syscall.NLM_F_REQUEST, syscall.NLM_F_ACK, syscall.NLM_F_CREATE, syscall.NLM_F_EXCL} {
		if flags&f == 0 {
			t.Errorf("flags %#x lack %#x", flags, f)
		}
	}
	if seq := binary.NativeEndian.Uint32(msg[8:]); seq != 7 {
		t.Errorf("seq = %d", seq)
	}
	body := msg[nlmsgHdrLen:]
	if body[0] != syscall.AF_INET || body[1] != 32 {
		t.Errorf("family %d, prefix %d: want AF_INET and 32", body[0], body[1])
	}
	if idx := binary.NativeEndian.Uint32(body[4:]); idx != 1 {
		t.Errorf("index = %d", idx)
	}
	// Two attributes, IFA_LOCAL and IFA_ADDRESS, each the four bytes of the address.
	attrs := body[ifaddrmsgLen:]
	want := []byte{10, 20, 0, 15}
	for i, typ := range []uint16{ifaLocal, ifaAddress} {
		a := attrs[i*8:]
		if binary.NativeEndian.Uint16(a[0:]) != 8 || binary.NativeEndian.Uint16(a[2:]) != typ || !bytes.Equal(a[4:8], want) {
			t.Errorf("attribute %d = % x", i, a[:8])
		}
	}
	if len(attrs) != 16 {
		t.Errorf("attributes are %d bytes, want 16", len(attrs))
	}
	if len(msg)%4 != 0 {
		t.Errorf("the message is not 4 byte aligned: %d", len(msg))
	}
}

func ackMessage(seq uint32, code int32) []byte {
	b := make([]byte, nlmsgHdrLen+4+nlmsgHdrLen)
	binary.NativeEndian.PutUint32(b[0:], uint32(len(b)))
	binary.NativeEndian.PutUint16(b[4:], syscall.NLMSG_ERROR)
	binary.NativeEndian.PutUint32(b[8:], seq)
	binary.NativeEndian.PutUint32(b[nlmsgHdrLen:], uint32(code))
	return b
}

func TestParseAck(t *testing.T) {
	if err := parseAck(3, ackMessage(3, 0)); err != nil {
		t.Errorf("a success ack = %v", err)
	}
	if err := parseAck(3, ackMessage(3, -int32(syscall.EPERM))); !errors.Is(err, syscall.EPERM) {
		t.Errorf("an EPERM ack = %v", err)
	}
	if err := parseAck(3, ackMessage(3, -int32(syscall.EEXIST))); !errors.Is(err, syscall.EEXIST) {
		t.Errorf("an EEXIST ack = %v", err)
	}
	// An answer to another request, or none, is not an acknowledgement.
	if err := parseAck(3, ackMessage(4, 0)); err == nil {
		t.Error("an ack for another request was taken")
	}
	if err := parseAck(3, nil); err == nil {
		t.Error("no answer was taken as an ack")
	}
	if err := parseAck(3, ackMessage(3, 0)[:20]); err == nil {
		t.Error("a cut message was taken as an ack")
	}
}

// Without NET_ADMIN the kernel refuses, and the error says so. This runs the
// real socket, send and receive up to the kernel's answer. It cannot show an
// address added: that needs the capability, and is a check of
// scripts/verify.sh container.
func TestAddToLoopbackWithoutTheRightIsRefused(t *testing.T) {
	if canAddAddresses() {
		t.Skip("this process may add addresses: the test would change the machine")
	}
	err := addToLoopback("lo", []netip.Addr{netip.MustParseAddr("10.254.253.252")})
	if err == nil {
		t.Fatal("an address was added without the right")
	}
	if !errors.Is(err, syscall.EPERM) && !errors.Is(err, syscall.EACCES) && !errors.Is(err, syscall.EPROTONOSUPPORT) && !errors.Is(err, syscall.EAFNOSUPPORT) {
		t.Errorf("err = %v", err)
	}
}

// canAddAddresses reports whether the process is root, which in most
// containers is enough to have NET_ADMIN.
func canAddAddresses() bool { return syscall.Geteuid() == 0 }
