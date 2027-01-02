package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

var errForwardUsage = errors.New("forward needs the proxy and at least one address: ccodolo-agent forward --proxy <address:7001> [--lifeline <address:7000>] [--wait <duration>] <address:port>=<number>")

type forwardArgs struct {
	proxy string
	binds []rawtcp.Bind
	// lifeline is where the holder listens for the agent's lifeline, once the
	// forwarder is listening. Empty means none: this is a forwarder that is
	// not a holder.
	lifeline string
	// wait is how long to wait for the listed IP addresses to appear on this
	// container's loopback interface, which a container with NET_ADMIN adds
	// them to.
	wait time.Duration
}

// defaultAddrWait is how long forward waits for the addresses it is to bind.
const defaultAddrWait = 30 * time.Second

// parseForward reads the arguments after "forward":
//
//	--proxy <address:port> [--lifeline <address:port>] [--wait <duration>] <address:port>=<entry number>...
//
// Each bind is a loopback address and port that the forwarder listens on, and
// the number of the `tcp` entry that a connection to it means.
func parseForward(args []string) (forwardArgs, error) {
	f := forwardArgs{wait: defaultAddrWait}
	for len(args) >= 2 && strings.HasPrefix(args[0], "--") {
		switch args[0] {
		case "--proxy":
			if _, _, err := net.SplitHostPort(args[1]); err != nil {
				return f, fmt.Errorf("--proxy %q is not an address and port", args[1])
			}
			f.proxy = args[1]
		case "--lifeline":
			if _, _, err := net.SplitHostPort(args[1]); err != nil {
				return f, fmt.Errorf("--lifeline %q is not an address and port", args[1])
			}
			f.lifeline = args[1]
		case "--wait":
			d, err := time.ParseDuration(args[1])
			if err != nil || d < 0 {
				return f, fmt.Errorf("--wait %q is not a duration, such as 30s", args[1])
			}
			f.wait = d
		default:
			return f, fmt.Errorf("forward has no option %s", args[0])
		}
		args = args[2:]
	}
	if f.proxy == "" || len(args) == 0 {
		return f, errForwardUsage
	}
	for _, a := range args {
		listen, num, ok := strings.Cut(a, "=")
		n, err := strconv.Atoi(num)
		if !ok || err != nil || n < 1 || n > 65535 {
			return f, fmt.Errorf("%q is not <address:port>=<entry number>", a)
		}
		host, port, err := net.SplitHostPort(listen)
		if err != nil || net.ParseIP(host) == nil || port == "" {
			return f, fmt.Errorf("%q is not an IP address and a port", listen)
		}
		if p, perr := strconv.Atoi(port); perr != nil || p < 1 || p > 65535 {
			return f, fmt.Errorf("%q has no usable port", listen)
		}
		f.binds = append(f.binds, rawtcp.Bind{Listen: listen, Number: n})
	}
	return f, nil
}

// addressesToWaitFor returns the addresses of the binds that are not in
// 127.0.0.0/8. Linux has the whole of that range on the loopback interface
// already, and any other address has to be added to it by a container that
// holds NET_ADMIN, which is not this one.
func addressesToWaitFor(binds []rawtcp.Bind) []netip.Addr {
	var out []netip.Addr
	seen := map[netip.Addr]bool{}
	for _, b := range binds {
		hp, err := netip.ParseAddrPort(b.Listen)
		if err != nil || hp.Addr().IsLoopback() || seen[hp.Addr()] {
			continue
		}
		seen[hp.Addr()] = true
		out = append(out, hp.Addr())
	}
	return out
}

// waitForAddresses returns when each of want is an address of this container,
// or with an error when wait has passed or ctx ends. have lists the addresses.
// A forwarder that started before the addresses were added would fail to bind
// and stop, and the agent behind it would have no network.
func waitForAddresses(ctx context.Context, want []netip.Addr, wait time.Duration, have func() ([]netip.Addr, error), pause time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		list, err := have()
		if err != nil {
			return fmt.Errorf("listing this container's addresses: %w", err)
		}
		missing := missingFrom(want, list)
		if len(missing) == 0 {
			return nil
		}
		if !time.Now().Add(pause).Before(deadline) {
			return fmt.Errorf("the address %s was not added to the loopback interface in %s, so a tcp entry that is an IP address cannot be reached", missing[0], wait)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pause):
		}
	}
}

func missingFrom(want, have []netip.Addr) []netip.Addr {
	set := map[netip.Addr]bool{}
	for _, a := range have {
		set[a] = true
	}
	var missing []netip.Addr
	for _, a := range want {
		if !set[a] {
			missing = append(missing, a)
		}
	}
	return missing
}
