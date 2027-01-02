package lifeline

import (
	"net"
	"testing"
	"time"
)

func TestFirstConnectionIsHeldAndASecondIsClosed(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	h := New()
	go h.Serve(ln)
	if h.Held() || h.Remote() != nil {
		t.Fatal("held before any connection")
	}
	first, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, h.Held)
	if h.Remote().String() != first.LocalAddr().String() {
		t.Errorf("remote %v, want %v", h.Remote(), first.LocalAddr())
	}
	second, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = second.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := second.Read(make([]byte, 1)); err == nil {
		t.Error("a second connection was kept")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("a second connection was not closed")
	}
	select {
	case <-h.Done():
		t.Fatal("done while the lifeline is open")
	default:
	}
	_ = first.Close()
	select {
	case <-h.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("done was not closed when the lifeline ended")
	}
}

func TestCloseEndsTheHeldConnection(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = ln.Close() }()
	h := New()
	go h.Serve(ln)
	c, _ := net.Dial("tcp", ln.Addr().String())
	defer func() { _ = c.Close() }()
	waitFor(t, h.Held)
	h.Close()
	select {
	case <-h.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("not done after Close")
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}
