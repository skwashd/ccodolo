// Command ccodolo-agent is the small program that sidecar images carry and
// the project image installs. It is static, and it has these commands:
//
//	ccodolo-agent version
//	ccodolo-agent export
//	ccodolo-agent hold [--wait <duration>] <addr>... -- <command>...
//	ccodolo-agent connect <host> <port>
//	ccodolo-agent known-hosts
//	ccodolo-agent forward --proxy <addr:7001> [--lifeline <addr:7000>] [--wait d] <addr:port>=<entry number>...
//	ccodolo-agent addr <ipv4 address>...
//
// This file holds what builds on every platform: the arguments. The commands
// need Linux, and are in main_linux.go.
package main

import (
	"errors"
	"fmt"
	"time"
)

// defaultWait is how long hold keeps trying to reach each address. The
// sidecar can still be starting when the agent container does.
const defaultWait = 30 * time.Second

type holdArgs struct {
	addrs   []string
	command []string
	wait    time.Duration
}

var errHoldUsage = errors.New("hold needs an address and a command, as in: ccodolo-agent hold [--wait <duration>] <addr> -- <command>")

// parseHold reads the arguments after "hold". At least one address and a
// command are needed, with "--" between them.
func parseHold(args []string) (holdArgs, error) {
	h := holdArgs{wait: defaultWait}
	if len(args) >= 2 && args[0] == "--wait" {
		d, err := time.ParseDuration(args[1])
		if err != nil || d < 0 {
			return h, fmt.Errorf("--wait %q is not a duration, such as 30s", args[1])
		}
		h.wait = d
		args = args[2:]
	}
	for i, a := range args {
		if a != "--" {
			continue
		}
		h.addrs, h.command = args[:i], args[i+1:]
		break
	}
	if len(h.addrs) == 0 || len(h.command) == 0 {
		return h, errHoldUsage
	}
	return h, nil
}
