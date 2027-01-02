// Package lifeline is the connection that keeps a sidecar alive. ccodolo
// hands the terminal to the runtime and is gone, so it cannot clean up. The
// agent container opens a TCP connection to port 7000 of each sidecar at
// start, before any agent code runs, and holds it until it ends. A sidecar
// exits when that connection closes, or when none arrives in time.
//
// There is no token on the port, on purpose: see "The Sidecars Are Targets"
// in docs/development/network-controls.md. Whoever connects first holds it,
// and a second connection is closed at once. Ending it only removes access,
// so it fails closed.
package lifeline

import (
	"io"
	"net"
	"sync"
	"time"
)

// Holder keeps the first connection to a listener. Make one with New.
type Holder struct {
	mu     sync.Mutex
	conn   net.Conn
	remote net.Addr
	done   chan struct{}
	once   sync.Once
}

// New returns a Holder that holds nothing yet.
func New() *Holder { return &Holder{done: make(chan struct{})} }

// Serve accepts connections on ln until it is closed. The first is the
// lifeline: Serve sets keepalive on it and holds it, and Done is closed when
// it ends. Any other connection is closed at once.
func (h *Holder) Serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		h.mu.Lock()
		if h.conn != nil {
			h.mu.Unlock()
			_ = c.Close()
			continue
		}
		h.conn, h.remote = c, c.RemoteAddr()
		h.mu.Unlock()
		if tc, ok := c.(*net.TCPConn); ok {
			_ = tc.SetKeepAlive(true)
			_ = tc.SetKeepAlivePeriod(10 * time.Second)
		}
		go func() {
			_, _ = io.Copy(io.Discard, c)
			h.once.Do(func() { close(h.done) })
		}()
	}
}

// Held reports whether a lifeline has arrived.
func (h *Holder) Held() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.conn != nil
}

// Remote is the address the lifeline came from, which is the agent
// container's address on the network that the sidecar is listening on. It is
// nil before the lifeline arrives.
func (h *Holder) Remote() net.Addr {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.remote
}

// Done is closed when the held connection has ended.
func (h *Holder) Done() <-chan struct{} { return h.done }

// Close drops the held connection, if any.
func (h *Holder) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn != nil {
		_ = h.conn.Close()
	}
}
