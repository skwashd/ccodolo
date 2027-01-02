//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// forward listens on the agent's loopback addresses and passes each connection
// to the proxy, which connects to the host of the entry that the number
// names. It runs until it is stopped, and fails if any address cannot be bound.
func forward(f forwardArgs, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	fw := &rawtcp.Forwarder{
		Proxy: f.proxy,
		Binds: f.binds,
		Logf: func(format string, args ...any) {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: "+format+"\n", args...)
		},
	}
	return fw.Run(ctx)
}
