package rawtcp

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// Event is one connection, for the log. It holds the host and port that the
// entry names, the bytes each way and the time. It holds no request, because
// nothing is inspected.
type Event struct {
	Number   int
	Host     string
	Port     int
	Result   string // "connected", "refused" or "failed"
	Reason   string
	BytesIn  int64 // from the agent
	BytesOut int64 // to the agent
	Duration time.Duration
}

// Server is the proxy's half. It takes connections on a listener, reads the
// number of an entry, connects to that entry's host and joins the two.
type Server struct {
	// Entries are the entries of tcp. The number of an entry is its place, from 1.
	Entries []Entry
	// Lookup resolves a name. Nil uses the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Dial connects to "ip:port". Nil connects with a 15 second timeout.
	Dial func(ctx context.Context, address string) (net.Conn, error)
	// Log is called once for each connection. Nil logs nothing.
	Log func(Event)
	// HeaderTimeout is how long a new connection has to send its number.
	// Zero means five seconds.
	HeaderTimeout time.Duration
	// MaxConns is the most connections open at once. Zero means 256.
	MaxConns int

	slots chan struct{}
	once  sync.Once
}

func (s *Server) init() {
	s.once.Do(func() {
		n := s.MaxConns
		if n <= 0 {
			n = 256
		}
		s.slots = make(chan struct{}, n)
	})
}

// BadAddress says why a name must not lead to this address: loopback, link
// local, unspecified, multicast, or a cloud metadata service. The address of
// an entry that is an IP address is the user's word, and is not checked.
func BadAddress(a netip.Addr) string {
	a = a.Unmap().WithZone("")
	switch {
	case a.IsLoopback():
		return "loopback"
	case a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast():
		return "link local"
	case a.IsUnspecified() || a.IsMulticast():
		return "unspecified or multicast"
	}
	for _, m := range metadata {
		if a == m {
			return "cloud metadata"
		}
	}
	return ""
}

var metadata = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("fd20:ce::254"),
	netip.MustParseAddr("100.100.100.200"),
	netip.MustParseAddr("168.63.129.16"),
	netip.MustParseAddr("192.0.0.192"),
}

// Serve takes connections from ln until it is closed.
func (s *Server) Serve(ln net.Listener) error {
	s.init()
	for {
		c, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		select {
		case s.slots <- struct{}{}:
		default:
			_ = c.Close()
			s.log(Event{Result: "refused", Reason: "too many connections"})
			continue
		}
		go func() {
			defer func() { <-s.slots }()
			s.handle(c)
		}()
	}
}

func (s *Server) log(e Event) {
	if s.Log != nil {
		s.Log(e)
	}
}

func (s *Server) handle(c net.Conn) {
	defer func() { _ = c.Close() }()
	start := time.Now()
	wait := s.HeaderTimeout
	if wait <= 0 {
		wait = 5 * time.Second
	}
	_ = c.SetReadDeadline(time.Now().Add(wait))
	var hdr [3]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil || hdr[0] != Magic {
		s.log(Event{Result: "refused", Reason: "no entry number", Duration: time.Since(start)})
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	n := int(binary.BigEndian.Uint16(hdr[1:]))
	if n < 1 || n > len(s.Entries) {
		_, _ = c.Write([]byte{Refused})
		s.log(Event{Number: n, Result: "refused", Reason: "no such entry", Duration: time.Since(start)})
		return
	}
	e := s.Entries[n-1]
	ev := Event{Number: n, Host: e.Host, Port: e.Port}
	up, reason := s.connect(e)
	if up == nil {
		_, _ = c.Write([]byte{Refused})
		ev.Result, ev.Reason, ev.Duration = "refused", reason, time.Since(start)
		if reason == "could not connect" {
			ev.Result = "failed"
		}
		s.log(ev)
		return
	}
	defer func() { _ = up.Close() }()
	if _, err := c.Write([]byte{Accepted}); err != nil {
		return
	}
	var in, out atomic.Int64
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); in.Store(pipe(up, c)) }()
	go func() { defer wg.Done(); out.Store(pipe(c, up)) }()
	wg.Wait()
	ev.Result, ev.BytesIn, ev.BytesOut, ev.Duration = "connected", in.Load(), out.Load(), time.Since(start)
	s.log(ev)
}

// pipe copies src to dst, and then closes the write side of dst so the other
// end sees the end of the stream. It returns the bytes copied.
func pipe(dst, src net.Conn) int64 {
	n, _ := io.Copy(dst, src)
	if cw, ok := dst.(interface{ CloseWrite() error }); ok {
		_ = cw.CloseWrite()
	} else {
		_ = dst.Close()
	}
	return n
}

// connect opens the connection for an entry. A name is looked up first, and is
// refused when any address it has is one that a name must not lead to: it does
// not choose another. The connection is made to the address that was
// checked, so the name is not looked up a second time.
func (s *Server) connect(e Entry) (net.Conn, string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var addrs []netip.Addr
	if e.IP {
		a, err := netip.ParseAddr(e.Host)
		if err != nil {
			return nil, "bad entry"
		}
		addrs = []netip.Addr{a}
	} else {
		lookup := s.Lookup
		if lookup == nil {
			lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
				return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			}
		}
		var err error
		addrs, err = lookup(ctx, e.Host)
		if err != nil || len(addrs) == 0 {
			return nil, "name did not resolve"
		}
		// Every address is checked before any is dialled, and the name is refused as
		// a whole if one is bad.
		for _, a := range addrs {
			if why := BadAddress(a); why != "" {
				return nil, "name leads to a " + why + " address"
			}
		}
	}
	dial := s.Dial
	if dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		dial = func(ctx context.Context, address string) (net.Conn, error) {
			return d.DialContext(ctx, "tcp", address)
		}
	}
	// Try each checked address in turn, within the one time limit above.
	for _, a := range addrs {
		up, err := dial(ctx, net.JoinHostPort(a.Unmap().String(), strconv.Itoa(e.Port)))
		if err == nil {
			return up, ""
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, "could not connect"
}
