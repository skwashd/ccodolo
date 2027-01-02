package rawtcp

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// Forwarder is the agent's half. It listens on each bind, and for each
// connection opens one to the proxy and sends the number of the entry.
type Forwarder struct {
	// Proxy is the address of the proxy's raw TCP port, "address:7001".
	Proxy string
	Binds []Bind
	// Dial connects to the proxy. Nil uses a five second timeout.
	Dial func(ctx context.Context, address string) (net.Conn, error)
	// Logf receives one line for a connection that failed. Nil logs nothing.
	Logf func(format string, args ...any)
	// Ready is called once, when every bind is listening. The holder opens its
	// lifeline here, so the agent starts only when the forwarder is there.
	Ready func()
}

// Run listens on every bind and forwards until ctx ends. If any address
// cannot be bound, it closes the others and fails: a forwarder that covers
// only some of the entries would send a program to the wrong place or nowhere.
func (f *Forwarder) Run(ctx context.Context) error {
	if len(f.Binds) == 0 {
		return errors.New("no addresses to listen on")
	}
	var lns []net.Listener
	closeAll := func() {
		for _, l := range lns {
			_ = l.Close()
		}
	}
	for _, b := range f.Binds {
		ln, err := net.Listen("tcp", b.Listen)
		if err != nil {
			closeAll()
			return fmt.Errorf("cannot listen on %s: %w. A program that listens on every address of the container cannot share this port", b.Listen, err)
		}
		lns = append(lns, ln)
	}
	if f.Ready != nil {
		f.Ready()
	}
	var wg sync.WaitGroup
	for i, ln := range lns {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f.accept(ln, f.Binds[i].Number)
		}()
	}
	<-ctx.Done()
	closeAll()
	wg.Wait()
	return nil
}

func (f *Forwarder) accept(ln net.Listener, number int) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go f.handle(c, number)
	}
}

func (f *Forwarder) logf(format string, args ...any) {
	if f.Logf != nil {
		f.Logf(format, args...)
	}
}

func (f *Forwarder) handle(c net.Conn, number int) {
	defer func() { _ = c.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	dial := f.Dial
	if dial == nil {
		d := &net.Dialer{}
		dial = func(ctx context.Context, a string) (net.Conn, error) { return d.DialContext(ctx, "tcp", a) }
	}
	up, err := dial(ctx, f.Proxy)
	if err != nil {
		f.logf("entry %d: cannot reach the proxy: %v", number, err)
		return
	}
	defer func() { _ = up.Close() }()
	hdr := [3]byte{Magic}
	binary.BigEndian.PutUint16(hdr[1:], uint16(number))
	_ = up.SetDeadline(time.Now().Add(30 * time.Second))
	var ans [1]byte
	if _, err := up.Write(hdr[:]); err != nil {
		return
	}
	if _, err := io.ReadFull(up, ans[:]); err != nil || ans[0] != Accepted {
		f.logf("entry %d: %v", number, ErrRefused)
		return
	}
	_ = up.SetDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); pipe(up, c) }()
	go func() { defer wg.Done(); pipe(c, up) }()
	wg.Wait()
}
