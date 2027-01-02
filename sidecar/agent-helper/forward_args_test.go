package main

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

func TestParseForwardOptions(t *testing.T) {
	f, err := parseForward([]string{"--proxy", "172.30.5.2:7001", "--lifeline", "127.0.0.1:7000", "--wait", "5s", "127.0.1.1:5432=1", "10.20.0.15:5432=2"})
	if err != nil {
		t.Fatal(err)
	}
	if f.proxy != "172.30.5.2:7001" || f.lifeline != "127.0.0.1:7000" || f.wait != 5*time.Second {
		t.Errorf("forward = %+v", f)
	}
	want := []rawtcp.Bind{{Listen: "127.0.1.1:5432", Number: 1}, {Listen: "10.20.0.15:5432", Number: 2}}
	if len(f.binds) != 2 || f.binds[0] != want[0] || f.binds[1] != want[1] {
		t.Errorf("binds = %v", f.binds)
	}
	// The older form still parses, with no lifeline and the default wait.
	old, err := parseForward([]string{"--proxy", "172.30.5.2:7001", "127.0.1.1:5432=1"})
	if err != nil || old.lifeline != "" || old.wait != defaultAddrWait {
		t.Errorf("old form = %+v, %v", old, err)
	}
}

func TestParseForwardRefuses(t *testing.T) {
	for name, args := range map[string][]string{
		"no arguments":     nil,
		"no proxy":         {"127.0.1.1:5432=1"},
		"no bind":          {"--proxy", "1.2.3.4:7001"},
		"a bad lifeline":   {"--proxy", "1.2.3.4:7001", "--lifeline", "nope", "127.0.1.1:5432=1"},
		"a bad wait":       {"--proxy", "1.2.3.4:7001", "--wait", "soon", "127.0.1.1:5432=1"},
		"an unknown flag":  {"--proxy", "1.2.3.4:7001", "--frob", "x", "127.0.1.1:5432=1"},
		"a bad entry":      {"--proxy", "1.2.3.4:7001", "127.0.1.1:5432=0"},
		"a name as a bind": {"--proxy", "1.2.3.4:7001", "db.example.com:5432=1"},
	} {
		if _, err := parseForward(args); err == nil {
			t.Errorf("%s: parseForward accepted %v", name, args)
		}
	}
}

func TestAddressesToWaitFor(t *testing.T) {
	got := addressesToWaitFor([]rawtcp.Bind{
		{Listen: "127.0.1.1:5432"}, {Listen: "10.20.0.15:5432"}, {Listen: "10.20.0.15:5433"}, {Listen: "10.20.0.16:80"},
	})
	if len(got) != 2 || got[0].String() != "10.20.0.15" || got[1].String() != "10.20.0.16" {
		t.Errorf("addresses = %v", got)
	}
}

func TestWaitForAddresses(t *testing.T) {
	want := []netip.Addr{netip.MustParseAddr("10.20.0.15")}
	calls := 0
	have := func() ([]netip.Addr, error) {
		calls++
		if calls < 3 {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("10.20.0.15")}, nil
	}
	if err := waitForAddresses(context.Background(), want, time.Second, have, time.Millisecond); err != nil || calls != 3 {
		t.Errorf("err = %v after %d calls", err, calls)
	}
	// Never added: it fails and names the address.
	never := func() ([]netip.Addr, error) { return nil, nil }
	err := waitForAddresses(context.Background(), want, 20*time.Millisecond, never, 5*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "10.20.0.15") {
		t.Errorf("err = %v", err)
	}
	// Nothing to wait for is not a wait.
	if err := waitForAddresses(context.Background(), nil, time.Second, never, time.Millisecond); err != nil {
		t.Errorf("err = %v", err)
	}
	// Ctrl+C ends the wait.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForAddresses(ctx, want, time.Minute, never, time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestStartLifelineEndsWhenTheConnectionCloses(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	if err := startLifeline(ctx, addr, time.Minute, func(err error) { ended <- err }); err != nil {
		t.Fatal(err)
	}
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	// A second connection is closed at once.
	c2, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c2.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Error("a second connection was held")
	}
	select {
	case err := <-ended:
		t.Fatalf("ended while the lifeline was open: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	_ = c.Close()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("end(%v)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not end when the lifeline closed")
	}
}

func TestStartLifelineGivesUpWhenNoneArrives(t *testing.T) {
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	_ = free.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ended := make(chan error, 1)
	if err := startLifeline(ctx, addr, 50*time.Millisecond, func(err error) { ended <- err }); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-ended:
		if err == nil || !strings.Contains(err.Error(), "no lifeline") {
			t.Errorf("end(%v)", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not give up")
	}
}
