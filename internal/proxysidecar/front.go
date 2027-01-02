package proxysidecar

import (
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skwashd/ccodolo/internal/proxymem"
)

// Limits are the limits on the connections of the agent, which iron-proxy
// cannot set for itself: it has no setting for the number of connections, the
// number of requests in flight, or the size of a header.
const (
	// MaxConns is the most connections open at once through the proxy's
	// listeners for inspected traffic when the user has not set max_connections:
	// the load document's MaxConnections replaces it, and the proxy's memory is sized
	// from whichever applies: see proxymem. HTTP/2 puts many requests
	// on one connection, and nothing here limits that.
	MaxConns = proxymem.DefaultConns
	// SlotWait is how long a new connection waits for a free slot before it is
	// refused.
	SlotWait = 2 * time.Second
	// FirstByteWait is how long a new connection to an inspected port has to
	// send its first byte, which is a TLS hello or the start of a request.
	FirstByteWait = 15 * time.Second
)

// Stats are counts for one front, for the measurement of a real workload.
type Stats struct {
	Accepted  int64
	Refused   int64 // for want of a slot
	PeakConns int64
	BytesIn   int64 // from the agent
	BytesOut  int64 // to the agent
}

// Front takes connections on a listener and passes each to a target. It limits
// how many are open, and refuses the rest after a short wait.
type Front struct {
	// Target gives the address to connect to for a new connection, or an error
	// to close it.
	Target func() (string, error)
	// Slots is shared by the fronts that count against one limit. Nil means a
	// limit of its own of MaxConns.
	Slots chan struct{}
	// Wait is SlotWait when zero.
	Wait time.Duration
	// FirstByte is how long the agent has to send the first byte, and 0 means
	// no limit, which is right for a port where the server speaks first.
	FirstByte time.Duration
	// Dial connects to the target. Nil uses a ten second timeout.
	Dial func(address string) (net.Conn, error)
	// Conns, when it is set, gets each connection with the server name that a
	// TLS handshake on it asked for, and Port, so that a reload can close the
	// connections to a host that it denies. It needs FirstByte.
	Conns *ConnSet
	Port  int

	stats Stats
	open  atomic.Int64
	once  sync.Once
}

func (f *Front) init() {
	f.once.Do(func() {
		if f.Slots == nil {
			f.Slots = make(chan struct{}, MaxConns)
		}
		if f.Wait <= 0 {
			f.Wait = SlotWait
		}
		if f.Dial == nil {
			d := net.Dialer{Timeout: 10 * time.Second}
			f.Dial = func(a string) (net.Conn, error) { return d.Dial("tcp", a) }
		}
	})
}

// Stats returns the counts so far.
func (f *Front) Stats() Stats {
	return Stats{
		Accepted:  atomic.LoadInt64(&f.stats.Accepted),
		Refused:   atomic.LoadInt64(&f.stats.Refused),
		PeakConns: atomic.LoadInt64(&f.stats.PeakConns),
		BytesIn:   atomic.LoadInt64(&f.stats.BytesIn),
		BytesOut:  atomic.LoadInt64(&f.stats.BytesOut),
	}
}

// Serve takes connections until ln is closed.
func (f *Front) Serve(ln net.Listener) {
	f.init()
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c)
	}
}

func (f *Front) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	timer := time.NewTimer(f.Wait)
	defer timer.Stop()
	select {
	case f.Slots <- struct{}{}:
	case <-timer.C:
		atomic.AddInt64(&f.stats.Refused, 1)
		return
	}
	defer func() { <-f.Slots }()
	atomic.AddInt64(&f.stats.Accepted, 1)
	n := f.open.Add(1)
	defer f.open.Add(-1)
	for {
		peak := atomic.LoadInt64(&f.stats.PeakConns)
		if n <= peak || atomic.CompareAndSwapInt64(&f.stats.PeakConns, peak, n) {
			break
		}
	}
	addr, err := f.Target()
	if err != nil {
		return
	}
	up, err := f.Dial(addr)
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()

	host := ""
	if f.FirstByte > 0 {
		// A connection that sends nothing holds a slot for good. Wait for the
		// first byte, and then stop watching.
		_ = c.SetReadDeadline(time.Now().Add(f.FirstByte))
		var b [1]byte
		if _, err := io.ReadFull(c, b[:]); err != nil {
			return
		}
		_ = c.SetReadDeadline(time.Time{})
		first := b[:]
		if f.Conns != nil {
			// What the agent has sent is held back until the connection is in the
			// set, so that a reload that sweeps the set sees every connection
			// that could have a request decided: the first request needs the
			// handshake, and the handshake needs these bytes.
			var ok bool
			if first, host, ok = f.readHello(c, b[0]); !ok {
				return
			}
			forget := f.Conns.add(host, f.Port, func() { _ = c.Close(); _ = up.Close() })
			defer forget()
		}
		if _, err := up.Write(first); err != nil {
			return
		}
		atomic.AddInt64(&f.stats.BytesIn, int64(len(first)))
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); atomic.AddInt64(&f.stats.BytesIn, copyHalf(up, c)) }()
	go func() { defer wg.Done(); atomic.AddInt64(&f.stats.BytesOut, copyHalf(c, up)) }()
	wg.Wait()
}

// readHello reads the rest of a TLS record that starts a handshake, and returns
// what has been read, to pass on, and the server name in it. A first byte that
// does not start a handshake, a record that is too long and a name that cannot be
// read give "", and the connection goes on. ok is false when a read failed, and the
// connection ends.
func (f *Front) readHello(c net.Conn, first byte) (sent []byte, host string, ok bool) {
	if first != 0x16 {
		return []byte{first}, "", true
	}
	_ = c.SetReadDeadline(time.Now().Add(f.FirstByte))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	rec := make([]byte, 5, 5+maxHelloRecord)
	rec[0] = first
	if _, err := io.ReadFull(c, rec[1:]); err != nil {
		return nil, "", false
	}
	n := int(rec[3])<<8 | int(rec[4])
	if n > maxHelloRecord {
		return rec, "", true
	}
	rec = rec[:5+n]
	if _, err := io.ReadFull(c, rec[5:]); err != nil {
		return nil, "", false
	}
	return rec, serverName(rec), true
}

// copyHalf copies src to dst and then closes the write side of dst.
func copyHalf(dst, src net.Conn) int64 {
	n, _ := io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
	return n
}

// errNoLifeline is what a published port reports before the agent's
// lifeline has arrived, and its address is not known.
var errNoLifeline = errors.New("the agent container has not connected yet")
