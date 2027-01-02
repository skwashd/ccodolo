package main

import (
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

var errForwardUsage = errors.New("forward needs the proxy and at least one address: ccodolo-agent forward --proxy <address:7001> <address:port>=<number>")

type forwardArgs struct {
	proxy string
	binds []rawtcp.Bind
}

// parseForward reads the arguments after "forward":
//
//	--proxy <address:port> <address:port>=<entry number>...
//
// Each bind is a loopback address and port that the forwarder listens on, and
// the number of the `tcp` entry that a connection to it means.
func parseForward(args []string) (forwardArgs, error) {
	var f forwardArgs
	if len(args) < 3 || args[0] != "--proxy" {
		return f, errForwardUsage
	}
	if _, _, err := net.SplitHostPort(args[1]); err != nil {
		return f, fmt.Errorf("--proxy %q is not an address and port", args[1])
	}
	f.proxy = args[1]
	for _, a := range args[2:] {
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
