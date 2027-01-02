package ctlsock

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func tempSock(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ctl")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "sub", "c.sock")
}

func TestSendAndSecondLoadIsRefused(t *testing.T) {
	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	// Windows has no such modes, and the socket is only made in a Linux container.
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("socket mode = %v, want 0600", fi.Mode().Perm())
		}
		if fi, _ := os.Stat(filepath.Dir(path)); fi.Mode().Perm() != 0o700 {
			t.Errorf("directory mode = %v, want 0700", fi.Mode().Perm())
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	var calls int
	var got string
	served := make(chan error, 1)
	go func() {
		served <- Serve(ctx, ln, func(doc []byte) (any, error) {
			calls++
			got = string(doc)
			return map[string]string{"hello": "world"}, nil
		})
	}()

	var out bytes.Buffer
	if err := Send(ctx, path, strings.NewReader(`{"a":1}`), &out); err != nil {
		t.Fatal(err)
	}
	if got != `{"a":1}` || strings.TrimSpace(out.String()) != `{"hello":"world"}` {
		t.Errorf("handler got %q, client got %q", got, out.String())
	}
	err = Send(ctx, path, strings.NewReader(`{"b":2}`), &out)
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "already loaded") {
		t.Errorf("second send: %v", err)
	}
	if calls != 1 {
		t.Errorf("handler ran %d times", calls)
	}
	cancel()
	if err := <-served; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve = %v", err)
	}
}

func TestBadDocumentEndsServe(t *testing.T) {
	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	go func() {
		served <- Serve(context.Background(), ln, func([]byte) (any, error) { return nil, errors.New("no good") })
	}()
	err = Send(context.Background(), path, strings.NewReader(`x`), &bytes.Buffer{})
	if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no good") {
		t.Errorf("Send = %v", err)
	}
	select {
	case err := <-served:
		if err == nil || err.Error() != "no good" {
			t.Errorf("Serve = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve kept running after a refused load")
	}
}

func TestEmptyAndOversizeInputAreNotSent(t *testing.T) {
	path := tempSock(t)
	if err := Send(context.Background(), path, strings.NewReader("  \n"), &bytes.Buffer{}); err == nil {
		t.Error("an empty document was sent")
	}
	big := strings.NewReader(strings.Repeat("a", MaxDocument+1))
	if err := Send(context.Background(), path, big, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("oversize: %v", err)
	}
	if err := Send(context.Background(), path, strings.NewReader("x"), &bytes.Buffer{}); err == nil {
		t.Error("sent with nothing listening")
	}
}

func TestListenReplacesAStaleSocketButNotAFile(t *testing.T) {
	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	// Leave the socket file behind, as a killed process does.
	ln.(interface{ SetUnlinkOnClose(bool) }).SetUnlinkOnClose(false)
	_ = ln.Close()
	if _, err := os.Lstat(path); err != nil {
		t.Fatal("the socket file is gone")
	}
	ln2, err := Listen(path)
	if err != nil {
		t.Fatalf("a stale socket was not replaced: %v", err)
	}
	_ = ln2.Close()

	file := filepath.Join(filepath.Dir(path), "plain")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(file); err == nil {
		t.Error("Listen replaced a file that is not a socket")
	}
}

func TestReloadTakesLaterDocumentsAndItsFailureDoesNotEndServe(t *testing.T) {
	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var loads, reloads []string
	served := make(chan error, 1)
	go func() {
		served <- ServeWithReload(ctx, ln,
			func(doc []byte) (any, error) { loads = append(loads, string(doc)); return "loaded", nil },
			func(doc []byte) (any, error) {
				reloads = append(reloads, string(doc))
				if strings.Contains(string(doc), "bad") {
					return nil, errors.New("not that")
				}
				return "reloaded", nil
			})
	}()
	var out bytes.Buffer
	for _, doc := range []string{`{"n":1}`, `{"n":2}`, `{"bad":3}`, `{"n":4}`} {
		out.Reset()
		err := Send(ctx, path, strings.NewReader(doc), &out)
		if strings.Contains(doc, "bad") {
			if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "not that") {
				t.Errorf("%s: %v", doc, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", doc, err)
		}
	}
	if len(loads) != 1 || loads[0] != `{"n":1}` {
		t.Errorf("loads: %v", loads)
	}
	if len(reloads) != 3 {
		t.Errorf("reloads: %v", reloads)
	}
	select {
	case err := <-served:
		t.Fatalf("Serve ended after a failed reload: %v", err)
	default:
	}
	cancel()
	if err := <-served; !errors.Is(err, context.Canceled) {
		t.Errorf("Serve ended with %v, want a cancel", err)
	}
}

// A refused load ends Serve only after a wait, in which the client reads the refusal. The sidecar stops when
// Serve returns, and on a runtime that ends the container with its first process the client would
// be killed before it printed the reason.
func TestRefusedLoadWaitsForTheClientToReadIt(t *testing.T) {
	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- Serve(context.Background(), ln, func([]byte) (any, error) { return nil, errors.New("port 53 is taken") })
	}()
	conn, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(`{"kind":"load"}`)); err != nil {
		t.Fatal(err)
	}
	_ = conn.(*net.UnixConn).CloseWrite()
	// A slow client: it has not read the reply yet, and Serve must still be there.
	select {
	case err := <-done:
		t.Fatalf("Serve returned before the client read the refusal: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	raw, err := io.ReadAll(conn)
	if err != nil || !strings.Contains(string(raw), "port 53 is taken") {
		t.Fatalf("reply %q, %v", raw, err)
	}
	_ = conn.Close()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "port 53 is taken") {
			t.Errorf("Serve returned %v", err)
		}
	case <-time.After(4 * RefusalGrace):
		t.Fatal("Serve did not return after the wait")
	}
}

// A handler may take longer than the limit for sending or reading: the proxy's
// load looks names up, asks the judge and waits for iron-proxy. The reply still
// arrives, so the launch is not told that the settings are already loaded when
// it tries again.
func TestAHandlerSlowerThanTheIOLimitIsStillAnswered(t *testing.T) {
	oldIO, oldReply := ioTimeout, replyTimeout
	t.Cleanup(func() { ioTimeout, replyTimeout = oldIO, oldReply })
	ioTimeout, replyTimeout = 100*time.Millisecond, 5*time.Second
	// Both servers below read the limits. They have returned before the limits are put
	// back: this runs before the cleanup above, and after the test has cancelled ctx.
	var servers sync.WaitGroup
	t.Cleanup(servers.Wait)

	path := tempSock(t)
	ln, err := Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slow := 4 * ioTimeout
	servers.Go(func() {
		_ = Serve(ctx, ln, func([]byte) (any, error) {
			time.Sleep(slow)
			return map[string]string{"loaded": "yes"}, nil
		})
	})
	var out bytes.Buffer
	if err := Send(ctx, path, strings.NewReader(`{"a":1}`), &out); err != nil {
		t.Fatalf("the reply of a slow load was lost: %v", err)
	}
	if strings.TrimSpace(out.String()) != `{"loaded":"yes"}` {
		t.Errorf("reply = %q", out.String())
	}

	// A sidecar that never answers is given up on after the limit for the reply.
	path2 := tempSock(t)
	ln2, err := Listen(path2)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	defer close(release)
	servers.Go(func() {
		_ = Serve(ctx, ln2, func([]byte) (any, error) {
			<-release
			return nil, nil
		})
	})
	replyTimeout = 200 * time.Millisecond
	start := time.Now()
	err = Send(ctx, path2, strings.NewReader(`{"a":1}`), &out)
	if err == nil || !strings.Contains(err.Error(), "read the reply") {
		t.Errorf("err = %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("gave up after %v", took)
	}
}
