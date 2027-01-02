package rawtcp

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// echoTagged listens on address and answers each connection with its own tag,
// then echoes what it receives, so a test can tell receivers apart.
func echoTagged(t *testing.T, address, tag string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Skipf("cannot listen on %s: %v", address, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = c.Write([]byte(tag + "\n"))
				_, _ = io.Copy(c, c)
			}()
		}
	}()
	return ln
}

type events struct {
	mu sync.Mutex
	l  []Event
}

func (e *events) add(ev Event) { e.mu.Lock(); e.l = append(e.l, ev); e.mu.Unlock() }
func (e *events) last(t *testing.T) Event {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		e.mu.Lock()
		n := len(e.l)
		var ev Event
		if n > 0 {
			ev = e.l[n-1]
		}
		e.mu.Unlock()
		if n > 0 {
			return ev
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no event was logged")
	return Event{}
}

func startServer(t *testing.T, s *Server) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() { _ = s.Serve(ln) }()
	return ln.Addr().String()
}

func readLine(t *testing.T, c net.Conn) string {
	t.Helper()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	var sb strings.Builder
	b := make([]byte, 1)
	for {
		if _, err := c.Read(b); err != nil {
			return sb.String()
		}
		if b[0] == '\n' {
			return sb.String()
		}
		sb.WriteByte(b[0])
	}
}

func header(n int) []byte {
	h := []byte{Magic, 0, 0}
	binary.BigEndian.PutUint16(h[1:], uint16(n))
	return h
}

func TestLayoutGivesEachNameItsOwnAddressAndKeepsIPs(t *testing.T) {
	l, err := LayoutOf([]Entry{
		{Host: "primary.db.example.com", Port: 5432},
		{Host: "replica.db.example.com", Port: 5432},
		{Host: "10.20.0.15", Port: 5432, IP: true},
		{Host: "primary.db.example.com", Port: 6432},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []Bind{{"127.0.1.1:5432", 1}, {"127.0.1.2:5432", 2}, {"10.20.0.15:5432", 3}, {"127.0.1.1:6432", 4}}
	for i, b := range want {
		if l.Binds[i] != b {
			t.Errorf("bind %d is %v, want %v", i, l.Binds[i], b)
		}
	}
	if len(l.Records) != 2 || l.Records[0] != (Record{"primary.db.example.com", "127.0.1.1"}) {
		t.Errorf("records: %v", l.Records)
	}
	if len(l.Addresses) != 1 || l.Addresses[0] != "10.20.0.15" {
		t.Errorf("addresses: %v", l.Addresses)
	}
}

func TestLayoutRefusesDuplicatesAndTooMany(t *testing.T) {
	if _, err := LayoutOf([]Entry{{Host: "a.example.com", Port: 1}, {Host: "a.example.com", Port: 1}}); err == nil {
		t.Error("the same host and port twice was accepted")
	}
	var many []Entry
	for i := 0; i <= MaxEntries; i++ {
		many = append(many, Entry{Host: "h" + strconv.Itoa(i) + ".example.com", Port: 5432})
	}
	if _, err := LayoutOf(many); err == nil {
		t.Error("too many entries were accepted")
	}
	if _, err := LayoutOf([]Entry{{Host: "a.example.com", Port: 0}}); err == nil {
		t.Error("a missing port was accepted")
	}
}

// Two entries on one port reach two different receivers, through the real
// forwarder on two loopback addresses and the real server.
func TestTwoEntriesOnOnePortReachTheirOwnReceivers(t *testing.T) {
	// Receivers: literal IP entries, which the user named, so loopback is fine.
	r1 := echoTagged(t, "127.0.2.1:0", "primary")
	r2 := echoTagged(t, "127.0.2.2:0", "replica")
	p1 := r1.Addr().(*net.TCPAddr).Port
	p2 := r2.Addr().(*net.TCPAddr).Port
	// Entry 1 is a name that the stub lookup sends to a routable looking
	// address, and the dial stub maps it to the receiver. Entry 2 is an IP.
	ev := &events{}
	srv := &Server{
		Entries: []Entry{{Host: "primary.db.example.com", Port: 5432}, {Host: "127.0.2.2", Port: p2, IP: true}},
		Lookup: func(_ context.Context, host string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.9.9.9")}, nil
		},
		Dial: func(ctx context.Context, address string) (net.Conn, error) {
			if address == "10.9.9.9:5432" {
				address = "127.0.2.1:" + strconv.Itoa(p1)
			}
			var d net.Dialer
			return d.DialContext(ctx, "tcp", address)
		},
		Log: ev.add,
	}
	proxy := startServer(t, srv)

	// Forwarder listens on two loopback addresses, same port number.
	free, err := net.Listen("tcp", "127.0.1.1:0")
	if err != nil {
		t.Skip("cannot bind 127.0.1.1:", err)
	}
	port := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	fw := &Forwarder{
		Proxy: proxy,
		Binds: []Bind{
			{Listen: "127.0.1.1:" + strconv.Itoa(port), Number: 1},
			{Listen: "127.0.1.2:" + strconv.Itoa(port), Number: 2},
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fw.Run(ctx) }()
	time.Sleep(100 * time.Millisecond)

	for _, tc := range []struct{ addr, want string }{
		{"127.0.1.1:" + strconv.Itoa(port), "primary"},
		{"127.0.1.2:" + strconv.Itoa(port), "replica"},
	} {
		c, err := net.Dial("tcp", tc.addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := readLine(t, c); got != tc.want {
			t.Errorf("%s reached %q, want %q", tc.addr, got, tc.want)
		}
		_, _ = c.Write([]byte("ping\n"))
		if got := readLine(t, c); got != "ping" {
			t.Errorf("echo through %s was %q", tc.addr, got)
		}
		_ = c.Close()
	}
	e := ev.last(t)
	if e.Result != "connected" || e.Port == 0 || e.BytesIn == 0 && e.BytesOut == 0 {
		t.Errorf("event: %+v", e)
	}
	cancel()
	if err := <-done; err != nil {
		t.Error(err)
	}
}

func TestUnlistedAndOutOfRangeNumbersAreRefusedAndConnectNothing(t *testing.T) {
	var dialed int
	var mu sync.Mutex
	ev := &events{}
	srv := &Server{
		Entries: []Entry{{Host: "10.1.2.3", Port: 5432, IP: true}},
		Dial: func(context.Context, string) (net.Conn, error) {
			mu.Lock()
			dialed++
			mu.Unlock()
			return nil, io.EOF
		},
		Log: ev.add,
	}
	addr := startServer(t, srv)
	for _, n := range []int{0, 2, 65535} {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(header(n))
		b := make([]byte, 1)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, b); err != nil || b[0] != Refused {
			t.Errorf("number %d: %v %v", n, b, err)
		}
		_ = c.Close()
	}
	mu.Lock()
	defer mu.Unlock()
	if dialed != 0 {
		t.Errorf("an unlisted entry caused %d connections", dialed)
	}
}

func TestGarbageGetsNoReplyAndNoConnection(t *testing.T) {
	var dialed bool
	srv := &Server{
		Entries:       []Entry{{Host: "10.1.2.3", Port: 5432, IP: true}},
		Dial:          func(context.Context, string) (net.Conn, error) { dialed = true; return nil, io.EOF },
		HeaderTimeout: 300 * time.Millisecond,
	}
	addr := startServer(t, srv)
	for _, payload := range [][]byte{
		[]byte("GET / HTTP/1.1\r\n\r\n"),
		{0x00, 0x00, 0x01},
		{Magic}, // short
		nil,     // nothing: the timeout closes it
	} {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = c.Write(payload)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		b := make([]byte, 8)
		if n, _ := c.Read(b); n != 0 {
			t.Errorf("payload %q got a reply %v", payload, b[:n])
		}
		_ = c.Close()
	}
	if dialed {
		t.Error("garbage caused a connection")
	}
}

func TestANameThatLeadsSomewhereDangerousIsRefusedButTheLiteralIPIsNot(t *testing.T) {
	for _, bad := range []string{"127.0.0.1", "::1", "169.254.169.254", "fd00:ec2::254", "100.100.100.200", "::ffff:127.0.0.1", "fe80::1", "0.0.0.0"} {
		var dialed bool
		srv := &Server{
			Entries: []Entry{{Host: "db.example.com", Port: 5432}},
			Lookup: func(context.Context, string) ([]netip.Addr, error) {
				// A good address first, then the bad one: the name is refused as a whole.
				return []netip.Addr{netip.MustParseAddr("10.9.9.9"), netip.MustParseAddr(bad)}, nil
			},
			Dial: func(context.Context, string) (net.Conn, error) { dialed = true; return nil, io.EOF },
		}
		addr := startServer(t, srv)
		c, _ := net.Dial("tcp", addr)
		_, _ = c.Write(header(1))
		b := make([]byte, 1)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, b); err != nil || b[0] != Refused {
			t.Errorf("%s: %v %v", bad, b, err)
		}
		_ = c.Close()
		if dialed {
			t.Errorf("%s: the proxy connected anyway", bad)
		}
	}
	// The same address as a literal entry is the user's word.
	r := echoTagged(t, "127.0.2.3:0", "literal")
	port := r.Addr().(*net.TCPAddr).Port
	srv := &Server{Entries: []Entry{{Host: "127.0.2.3", Port: port, IP: true}}}
	addr := startServer(t, srv)
	c, _ := net.Dial("tcp", addr)
	defer func() { _ = c.Close() }()
	_, _ = c.Write(header(1))
	b := make([]byte, 1)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(c, b); err != nil || b[0] != Accepted {
		t.Fatalf("a listed IP address was refused: %v %v", b, err)
	}
	if got := readLine(t, c); got != "literal" {
		t.Errorf("reached %q", got)
	}
}

func TestDialsTheCheckedAddressAndNotTheNameAgain(t *testing.T) {
	var got string
	srv := &Server{
		Entries: []Entry{{Host: "db.example.com", Port: 5432}},
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.9.9.9")}, nil
		},
		Dial: func(_ context.Context, a string) (net.Conn, error) { got = a; return nil, io.EOF },
	}
	addr := startServer(t, srv)
	c, _ := net.Dial("tcp", addr)
	_, _ = c.Write(header(1))
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(c)
	_ = c.Close()
	if got != "10.9.9.9:5432" {
		t.Errorf("dialed %q", got)
	}
}

func TestForwarderFailsWhenAnAddressIsTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.1.9:0")
	if err != nil {
		t.Skip(err)
	}
	defer func() { _ = taken.Close() }()
	port := strconv.Itoa(taken.Addr().(*net.TCPAddr).Port)
	f := &Forwarder{Proxy: "127.0.0.1:1", Binds: []Bind{{"127.0.1.8:" + port, 1}, {"127.0.1.9:" + port, 2}}}
	err = f.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "cannot share") {
		t.Fatalf("got %v", err)
	}
	// The first address was released again.
	ln, err := net.Listen("tcp", "127.0.1.8:"+port)
	if err != nil {
		t.Errorf("the forwarder kept an address after failing: %v", err)
	} else {
		_ = ln.Close()
	}
}

func TestBadAddress(t *testing.T) {
	for _, s := range []string{"10.0.0.1", "192.168.1.1", "8.8.8.8", "2606:4700::1"} {
		if why := BadAddress(netip.MustParseAddr(s)); why != "" {
			t.Errorf("%s is refused: %s", s, why)
		}
	}
}

func TestANameWithSeveralAddressesTriesEachCheckedOne(t *testing.T) {
	r := echoTagged(t, "127.0.2.5:0", "second")
	var tried []string
	srv := &Server{
		Entries: []Entry{{Host: "db.example.com", Port: 5432}},
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.9.9.1"), netip.MustParseAddr("10.9.9.2")}, nil
		},
		Dial: func(ctx context.Context, address string) (net.Conn, error) {
			tried = append(tried, address)
			if address == "10.9.9.2:5432" {
				var d net.Dialer
				return d.DialContext(ctx, "tcp", r.Addr().String())
			}
			return nil, io.EOF
		},
	}
	addr := startServer(t, srv)
	c, _ := net.Dial("tcp", addr)
	defer func() { _ = c.Close() }()
	_, _ = c.Write(header(1))
	b := make([]byte, 1)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c, b); err != nil || b[0] != Accepted {
		t.Fatalf("the second address was not tried: %v %v", b, err)
	}
	if got := readLine(t, c); got != "second" {
		t.Errorf("reached %q", got)
	}
	if len(tried) != 2 || tried[0] != "10.9.9.1:5432" {
		t.Errorf("tried %v", tried)
	}
}

func TestNoAddressIsDialledWhenOneFailsTheCheck(t *testing.T) {
	var dialled bool
	srv := &Server{
		Entries: []Entry{{Host: "db.example.com", Port: 5432}},
		Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("10.9.9.1"), netip.MustParseAddr("169.254.169.254")}, nil
		},
		Dial: func(context.Context, string) (net.Conn, error) { dialled = true; return nil, io.EOF },
	}
	addr := startServer(t, srv)
	c, _ := net.Dial("tcp", addr)
	defer func() { _ = c.Close() }()
	_, _ = c.Write(header(1))
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	_, _ = io.ReadAll(c)
	if dialled {
		t.Error("an address was dialled for a name that has a bad one")
	}
}

// Ready is called once every bind is listening, and not when one fails.
func TestForwarderReadyIsCalledOnceListening(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var dialedInReady error
	var calls atomic.Int32
	f := &Forwarder{Proxy: "127.0.0.1:1", Binds: []Bind{{Listen: addr, Number: 1}}, Ready: func() {
		calls.Add(1)
		c, err := net.Dial("tcp", addr)
		dialedInReady = err
		if err == nil {
			_ = c.Close()
		}
	}}
	done := make(chan error, 1)
	go func() { done <- f.Run(ctx) }()
	for range 100 {
		if calls.Load() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 || dialedInReady != nil {
		t.Errorf("Ready called %d times, and the bind was not listening in it: %v", calls.Load(), dialedInReady)
	}

	// A bind that is taken fails the forwarder before Ready.
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = taken.Close() }()
	called := false
	bad := &Forwarder{Proxy: "127.0.0.1:1", Binds: []Bind{{Listen: taken.Addr().String(), Number: 1}}, Ready: func() { called = true }}
	if err := bad.Run(context.Background()); err == nil || called {
		t.Errorf("Run = %v, Ready called = %v", err, called)
	}
}
