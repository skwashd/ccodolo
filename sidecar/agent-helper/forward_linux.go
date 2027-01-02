//go:build linux

package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// lifelineWait is how long the holder waits for the agent's lifeline, as the
// sidecars do.
const lifelineWait = 2 * time.Minute

// localAddresses lists the addresses of this container's interfaces.
func localAddresses() ([]netip.Addr, error) {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Addr
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil {
			out = append(out, p.Addr())
		}
	}
	return out, nil
}

// forward waits for the addresses it is to listen on, listens on each, and
// passes each connection to the proxy, which connects to the host of the entry
// that the number names. It runs until it is stopped, and fails if any address
// cannot be bound.
//
// With a lifeline address it is the holder of a session: once every address is
// bound it listens for the agent's lifeline, and it stops when that closes, so
// that the holder never outlives the agent. The agent's hold waits for the
// lifeline, so the agent starts only after the forwarder is listening.
func forward(f forwardArgs, stderr io.Writer) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if err := waitForAddresses(ctx, addressesToWaitFor(f.binds), f.wait, localAddresses, 100*time.Millisecond); err != nil {
		return err
	}
	var (
		mu      sync.Mutex
		endErr  error
		lifeErr error
	)
	end := func(err error) {
		mu.Lock()
		endErr = err
		mu.Unlock()
		cancel()
	}
	fw := &rawtcp.Forwarder{
		Proxy: f.proxy,
		Binds: f.binds,
		Logf: func(format string, args ...any) {
			_, _ = fmt.Fprintf(stderr, "ccodolo-agent: "+format+"\n", args...)
		},
	}
	if f.lifeline != "" {
		fw.Ready = func() {
			if err := startLifeline(ctx, f.lifeline, lifelineWait, end); err != nil {
				lifeErr = err
				cancel()
			}
		}
	}
	err := fw.Run(ctx)
	mu.Lock()
	defer mu.Unlock()
	switch {
	case lifeErr != nil:
		return lifeErr
	case err != nil:
		return err
	}
	return endErr
}
