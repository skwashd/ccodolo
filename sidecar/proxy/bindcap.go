package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
)

// The file capability that lets the proxy open ports 53, 80 and 443 as a user
// that is not root, where the runtime gives no other way (Apple's runtime: see
// docs/development/network-controls.md, Apple's Runtime).
//
// The file is ccodolo-proxy itself, and the capability is permitted only, with
// no effective flag: cap_net_bind_service=p. The kernel then gives the program
// the capability in its permitted set when the container's bounding set has it,
// and starts the program with nothing when it has not. With the effective flag
// the kernel refuses to start the program at all in the second case, which is
// every launch on Docker (a person's run of scripts/verify.sh container: "exec:
// operation not permitted", with no-new-privileges set). So "serve" raises the
// capability itself (raiseBindCapability), and makes it ambient, which is how
// iron-proxy, its child, has it for port 53. iron-proxy's file is not changed.
//
// The image is built from scratch and has no setcap, so the build runs this
// program instead: sidecar/proxy/Dockerfile.

// capabilityAttr is the extended attribute that holds a file's capabilities.
const capabilityAttr = "security.capability"

// capNetBindService is CAP_NET_BIND_SERVICE of capabilities(7).
const capNetBindService = 10

// bindCapabilityName is the attribute's value as setcap would be given it.
const bindCapabilityName = "cap_net_bind_service=p"

// bindCapability is cap_net_bind_service=p as the kernel stores it: revision 2
// of struct vfs_cap_data, five little endian words. The first is the revision,
// with no effective flag. Then the permitted and the inheritable set, the low
// 32 bits of each and then the high 32 bits of each. Revision 2 has no owner, so
// the attribute means the same in every image store that it is unpacked in.
// https://github.com/torvalds/linux/blob/master/include/uapi/linux/capability.h
func bindCapability() []byte {
	const revision2 = 0x02000000
	b := make([]byte, 20)
	binary.LittleEndian.PutUint32(b[0:], revision2)
	binary.LittleEndian.PutUint32(b[4:], 1<<capNetBindService)
	return b
}

// bindCapabilityCmd is "bind-capability FILE...", which puts the capability on
// each file, and "bind-capability -check FILE...", which fails unless each file
// has exactly that. The check also raises the capability as "serve" does and
// prints what this process then holds, so that a run of it with the flags of a
// launch shows what the proxy will have.
func bindCapabilityCmd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("bind-capability", flag.ContinueOnError)
	check := fs.Bool("check", false, "change nothing: fail unless each FILE has the capability, and print what this process holds after it raises it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		return errors.New("bind-capability takes at least one file")
	}
	var failed []error
	if *check {
		raised, err := raiseBindCapability()
		if err != nil {
			failed = append(failed, fmt.Errorf("raise the capability: %w", err))
		}
		_, _ = fmt.Fprintf(out, "raised=%t\n%s", raised, processLimits())
	}
	for _, file := range fs.Args() {
		if err := bindCapabilityFile(file, *check); err != nil {
			failed = append(failed, err)
			continue
		}
		_, _ = fmt.Fprintf(out, "%s has %s\n", file, bindCapabilityName)
	}
	return errors.Join(failed...)
}

// bindCapabilityFile sets the capability on one file, unless check is set, and
// then reads it: a file system that drops the attribute must stop the build.
func bindCapabilityFile(file string, check bool) error {
	if !check {
		if err := setCapabilityAttr(file, bindCapability()); err != nil {
			return fmt.Errorf("set %s on %s: %w", capabilityAttr, file, err)
		}
	}
	got, err := getCapabilityAttr(file)
	if err != nil {
		return fmt.Errorf("read %s of %s: %w", capabilityAttr, file, err)
	}
	if !bytes.Equal(got, bindCapability()) {
		return fmt.Errorf("%s of %s is %x, and %s is %x", capabilityAttr, file, got, bindCapabilityName, bindCapability())
	}
	return nil
}

// limitLines picks, from the text of /proc/self/status, the lines that say what
// a process holds and may gain: its capability sets and no_new_privs.
func limitLines(status string) string {
	var b strings.Builder
	for _, line := range strings.Split(status, "\n") {
		for _, p := range []string{"CapPrm:", "CapEff:", "CapBnd:", "CapAmb:", "NoNewPrivs:"} {
			if strings.HasPrefix(line, p) {
				b.WriteString(line + "\n")
			}
		}
	}
	return b.String()
}
