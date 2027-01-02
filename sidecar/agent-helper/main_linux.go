//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path"
	"runtime"
	"syscall"
	"time"

	"github.com/skwashd/ccodolo/internal/netproof"
)

// interfaceVersion is the version of what ccodolo and a sidecar agree on. The
// images carry it as the label ccodolo.interface.
const interfaceVersion = "1"

// version is set by the release with -ldflags.
var version = "dev"

// retryEvery is the pause between tries to reach an address.
const retryEvery = 250 * time.Millisecond

// held keeps the duplicated descriptors reachable, so a finaliser never
// closes one before the command starts.
var held []*os.File

func main() {
	if path.Base(os.Args[0]) == signName {
		os.Exit(runSign(os.Args[1:], os.Stderr))
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "usage: ccodolo-agent version | export | hold <addr>... -- <command>... | connect <host> <port> | known-hosts | forward --proxy <addr> [--lifeline <addr>] [--wait d] <bind>=<n>... | addr <ip>...")
		return 2
	}
	switch args[0] {
	case "version":
		_, _ = fmt.Fprintf(stdout, "ccodolo-agent %s interface %s\n", version, interfaceVersion)
		return 0
	case "export":
		if err := export(stdout); err != nil {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
			return 1
		}
		return 0
	case "connect":
		return runConnect(args[1:], sessionEnv(), os.Stdin, stdout, stderr)
	case "known-hosts":
		return runKnownHosts(sessionEnv(), stdout, stderr)
	case "forward":
		f, err := parseForward(args[1:])
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
			return 2
		}
		if err := forward(f, stderr); err != nil {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
			return 1
		}
		return 0
	case "addr":
		return runAddr(args[1:], stdout, stderr)
	case "hold":
		h, err := parseHold(args[1:])
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
			return 2
		}
		// hold returns only when it could not start the command.
		_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", hold(h))
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "ccodolo-agent: unknown command %q\n", args[0])
	return 2
}

// export writes this program to w. The sidecar images are built from scratch,
// so they have no cat to do it.
func export(w io.Writer) error {
	self, err := os.Executable()
	if err != nil {
		self = os.Args[0]
	}
	f, err := os.Open(self)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(w, f)
	return err
}

// dialHeld connects to addr, trying again until wait has passed, and turns on
// TCP keepalive.
func dialHeld(addr string, wait time.Duration) (*net.TCPConn, error) {
	d := net.Dialer{
		Timeout:         3 * time.Second,
		KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: 15 * time.Second, Interval: 15 * time.Second, Count: 4},
	}
	deadline := time.Now().Add(wait)
	for {
		c, err := d.Dial("tcp", addr)
		if err == nil {
			tc, ok := c.(*net.TCPConn)
			if !ok {
				_ = c.Close()
				return nil, fmt.Errorf("%s is not a TCP address", addr)
			}
			return tc, nil
		}
		if !time.Now().Add(retryEvery).Before(deadline) {
			return nil, fmt.Errorf("cannot reach %s: %w", addr, err)
		}
		time.Sleep(retryEvery)
	}
}

// hold connects to every address, then replaces this process with the
// command. It is not a parent: the command takes the same PID, so session.sh
// stays PID 1 and keeps its trap. Each connection is duplicated without
// close-on-exec first, so the command inherits it and the sidecar sees it
// close when the command, and everything it started, has ended.
func hold(h holdArgs) error {
	path, err := exec.LookPath(h.command[0])
	if err != nil {
		return err
	}
	for _, addr := range h.addrs {
		c, err := dialHeld(addr, h.wait)
		if err != nil {
			return err
		}
		f, err := c.File() // a duplicate, with close-on-exec set
		if err != nil {
			return err
		}
		if _, _, errno := syscall.RawSyscall(syscall.SYS_FCNTL, f.Fd(), syscall.F_SETFD, 0); errno != 0 {
			return fmt.Errorf("keeping the connection to %s open: %w", addr, errno)
		}
		held = append(held, f)
	}
	runtime.KeepAlive(held)
	// With [network] on, prove that the network is what ccodolo made before the
	// command exists. See runProof.
	if err := runProof(context.Background(), os.LookupEnv, func(first string, targets []string) netproof.Prover {
		return netproof.Prover{First: first, Public: targets}
	}); err != nil {
		return err
	}
	return syscall.Exec(path, h.command, os.Environ())
}
