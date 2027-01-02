package proxysidecar

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
)

var loopback = []netip.Addr{netip.MustParseAddr("127.0.0.1")}

func get(t *testing.T, c *http.Client, url, id string) (*http.Response, string, error) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("X-Test-Id", id)
	resp, err := c.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b), nil
}

// A test first shows that the server can be reached, and then what the
// decision service sees before the server does.
func TestIron_RequestsAreSeenBeforeTheServer(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{carved: loopback})
	up := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redir":
			http.Redirect(w, r, "https://up.test:"+strconv.Itoa(portOf(r))+"/target", http.StatusFound)
		case "/sse":
			w.Header().Set("Content-Type", "text/event-stream")
			f := w.(http.Flusher)
			for i := 0; i < 5; i++ {
				_, _ = fmt.Fprintf(w, "data: %d\n\n", i)
				f.Flush()
				time.Sleep(200 * time.Millisecond)
			}
		default:
			_, _ = fmt.Fprintf(w, "ok %s %s", r.Proto, r.URL.Path)
		}
	})
	base := "https://up.test:" + strconv.Itoa(up.port)

	check := func(t *testing.T, id string) {
		t.Helper()
		call, ok := svc.byID(id)
		if !ok {
			t.Fatalf("the decision service never saw %s", id)
		}
		h, ok := up.byID(id)
		if !ok {
			t.Fatalf("the server never saw %s", id)
		}
		if call.seq >= h.seq {
			t.Errorf("the service saw %s at %d, after the server at %d", id, call.seq, h.seq)
		}
	}

	t.Run("HTTP/1.1", func(t *testing.T) {
		resp, body, err := get(t, e.client(false), base+"/h1", "h1")
		if err != nil || resp.StatusCode != 200 || resp.ProtoMajor != 1 || !strings.HasPrefix(body, "ok ") {
			t.Fatalf("%v %v %q", err, resp, body)
		}
		check(t, "h1")
		c, _ := svc.byID("h1")
		// What the service is told: a URL that is only a path, the Host with
		// the port, and the server name.
		if c.host != "up.test:"+strconv.Itoa(up.port) || c.sni != "up.test" || c.url != "/h1" || c.method != "GET" {
			t.Errorf("the service saw %+v", c)
		}
		if h, _ := up.byID("h1"); h.host != "up.test:"+strconv.Itoa(up.port) || !h.tls {
			t.Errorf("the server saw %+v", h)
		}
	})
	t.Run("HTTP/2 from the client", func(t *testing.T) {
		resp, body, err := get(t, e.client(true), base+"/h2", "h2")
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("%v %v", err, resp)
		}
		if resp.ProtoMajor != 2 {
			t.Errorf("the client spoke %s to iron-proxy, so HTTP/2 is not offered", resp.Proto)
		}
		t.Logf("client side %s, server side saw %s: %s", resp.Proto, func() string { h, _ := up.byID("h2"); return h.proto }(), body)
		check(t, "h2")
	})
	t.Run("redirect is not followed by the proxy", func(t *testing.T) {
		c := e.client(false)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, _, err := get(t, c, base+"/redir", "redir")
		if err != nil || resp.StatusCode != http.StatusFound {
			t.Fatalf("%v %v", err, resp)
		}
		check(t, "redir")
		before := len(svc.all())
		// The client follows it, and the second request is decided on its own.
		resp, body, err := get(t, e.client(false), base+"/redir", "redir2")
		if err != nil || resp.StatusCode != 200 || !strings.Contains(body, "/target") {
			t.Fatalf("%v %v %q", err, resp, body)
		}
		if got := len(svc.all()) - before; got != 2 {
			t.Errorf("a followed redirect made %d decisions, want 2", got)
		}
	})
	t.Run("server sent events arrive one at a time", func(t *testing.T) {
		req, _ := http.NewRequest(http.MethodGet, base+"/sse", nil)
		req.Header.Set("X-Test-Id", "sse")
		start := time.Now()
		resp, err := e.client(false).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		sc := bufio.NewScanner(resp.Body)
		var at []time.Duration
		for sc.Scan() {
			if strings.HasPrefix(sc.Text(), "data:") {
				at = append(at, time.Since(start))
			}
		}
		if len(at) != 5 {
			t.Fatalf("got %d events", len(at))
		}
		// The server takes 800 ms to send them all. If the proxy held them
		// until the end, the first would arrive after that.
		if at[0] > 500*time.Millisecond || at[4]-at[0] < 600*time.Millisecond {
			t.Errorf("events arrived at %v: they were buffered", at)
		}
		check(t, "sse")
	})
	t.Run("WebSocket upgrade", func(t *testing.T) {
		wsUp := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
			if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				_, _ = fmt.Fprint(w, "plain")
				return
			}
			hj, ok := w.(http.Hijacker)
			if !ok {
				http.Error(w, "no hijack", 500)
				return
			}
			conn, rw, _ := hj.Hijack()
			defer func() { _ = conn.Close() }()
			sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
			_ = rw.Flush()
			buf := make([]byte, 64)
			n, _ := rw.Read(buf)
			_, _ = rw.Write(append([]byte("echo:"), buf[:n]...))
			_ = rw.Flush()
		})
		conn, err := tls.Dial("tcp", e.httpsAddr(), &tls.Config{ServerName: "up.test", RootCAs: e.pool, NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: up.test:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\nX-Test-Id: ws\r\n\r\n", wsUp.port)
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil || resp.StatusCode != 101 {
			t.Fatalf("%v %v", err, resp)
		}
		_, _ = conn.Write([]byte("hello"))
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		buf := make([]byte, 64)
		n, _ := br.Read(buf)
		if string(buf[:n]) != "echo:hello" {
			t.Errorf("got %q through the upgraded connection", buf[:n])
		}
		call, ok := svc.byID("ws")
		h, ok2 := wsUp.byID("ws")
		if !ok || !ok2 || call.seq >= h.seq {
			t.Errorf("the service did not see the upgrade first: %v %v %v %v", call, h, ok, ok2)
		}
	})
	t.Run("plain HTTP on the plain listener", func(t *testing.T) {
		ph := startPlainUpstream(t)
		url := "http://up.test:" + strconv.Itoa(ph.port) + "/plain"
		resp, body, err := get(t, e.plainClient(), url, "plain")
		if err != nil || resp.StatusCode != 200 || !strings.Contains(body, "plain") {
			t.Fatalf("%v %v %q", err, resp, body)
		}
		call, ok := svc.byID("plain")
		h, ok2 := ph.byID("plain")
		if !ok || !ok2 || call.seq >= h.seq || call.sni != "" {
			t.Errorf("%+v %+v", call, h)
		}
	})
	t.Run("HTTPS on another port keeps its port", func(t *testing.T) {
		// Every request above went to up.test:<random port>, and the server
		// listening there answered. The server never listens on 443.
		if up.port == 443 || up.count() == 0 {
			t.Fatal("test set up wrong")
		}
		for _, h := range up.all() {
			if h.host != "up.test:"+strconv.Itoa(up.port) {
				t.Errorf("the server saw Host %q", h.host)
			}
		}
	})
}

func portOf(r *http.Request) int {
	_, p, _ := net.SplitHostPort(r.Host)
	n, _ := strconv.Atoi(p)
	return n
}

func startPlainUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	u.port = ln.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.record(r, 0)
		_, _ = fmt.Fprint(w, "plain ok")
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return u
}

// Connections that are not requests never reach the service, and never the server.
func TestIron_BadConnectionsReachNothing(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{carved: loopback})
	up := startUpstream(t, e.up, nil)
	hostPort := "up.test:" + strconv.Itoa(up.port)
	// First show that the server can be reached.
	if resp, _, err := get(t, e.client(false), "https://"+hostPort+"/", "reach"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("the server cannot be reached: %v %v", err, resp)
	}
	baseCalls, baseHits := len(svc.all()), up.count()

	t.Run("no server name", func(t *testing.T) {
		conn, err := tls.Dial("tcp", e.httpsAddr(), &tls.Config{InsecureSkipVerify: true, ServerName: ""})
		if err == nil {
			// The handshake may finish before iron-proxy decides. Send a request.
			_, _ = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: %s\r\nX-Test-Id: nosni\r\n\r\n", hostPort)
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			b, _ := io.ReadAll(conn)
			t.Logf("handshake finished, then: %q", firstLine(b))
			_ = conn.Close()
		} else {
			t.Logf("handshake refused: %v", err)
		}
	})
	t.Run("a Host that differs from the server name", func(t *testing.T) {
		conn, err := tls.Dial("tcp", e.httpsAddr(), &tls.Config{ServerName: "up.test", RootCAs: e.pool})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = conn.Close() }()
		_, _ = fmt.Fprintf(conn, "GET / HTTP/1.1\r\nHost: other.test:%d\r\nX-Test-Id: otherhost\r\nConnection: close\r\n\r\n", up.port)
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		b, _ := io.ReadAll(conn)
		line := firstLine(b)
		_, sawService := svc.byID("otherhost")
		t.Logf("status %q, the decision service saw it: %v", line, sawService)
		if strings.Contains(line, " 200") {
			t.Errorf("a request with another Host was served: %q", line)
		}
	})
	t.Run("a protocol that is not HTTP", func(t *testing.T) {
		// Not TLS at all, on the HTTPS listener.
		c, _ := net.Dial("tcp", e.httpsAddr())
		_, _ = c.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n"))
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, _ = io.ReadAll(c)
		_ = c.Close()
		// TLS, and then not HTTP.
		conn, err := tls.Dial("tcp", e.httpsAddr(), &tls.Config{ServerName: "up.test", RootCAs: e.pool, NextProtos: []string{"http/1.1"}})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = conn.Write([]byte("\x00\x01\x02 not http \xff\xfe\r\n\r\n"))
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, _ := io.ReadAll(conn)
		t.Logf("TLS then garbage: %q", firstLine(b))
		_ = conn.Close()
		// Not HTTP on the plain listener.
		c2, _ := net.Dial("tcp", e.httpAddr())
		_, _ = c2.Write([]byte("SSH-2.0-OpenSSH_9.6\r\n\r\n"))
		_ = c2.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, _ = io.ReadAll(c2)
		t.Logf("plain garbage: %q", firstLine(b))
		_ = c2.Close()
	})
	if got := len(svc.all()) - baseCalls; got > 1 {
		// The only call allowed is the "other Host" request, which reached the
		// service and was refused by iron-proxy or the service, never served.
		t.Errorf("%d unexpected calls reached the decision service", got)
	}
	if up.count() != baseHits {
		t.Errorf("the server saw %d requests that were not requests", up.count()-baseHits)
	}
}

func firstLine(b []byte) string {
	if i := bytes.IndexByte(b, '\n'); i >= 0 {
		b = b[:i]
	}
	if len(b) > 100 {
		b = b[:100]
	}
	return strings.TrimSpace(string(b))
}

// A request with a very long URL must not stop the proxy: whatever iron-proxy
// writes about it has to be drained.
func TestIron_VeryLongURLDoesNotStopTheLog(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{carved: loopback})
	up := startUpstream(t, e.up, nil)
	hp := "up.test:" + strconv.Itoa(up.port)
	for _, n := range []int{100 << 10, 2 << 20} {
		req, _ := http.NewRequest(http.MethodGet, "https://"+hp+"/"+strings.Repeat("a", n), nil)
		resp, err := e.client(false).Do(req)
		if err == nil {
			_ = resp.Body.Close()
		}
		t.Logf("%d byte path: %v %v", n, err, resp != nil)
	}
	// iron-proxy still answers, so it was not blocked on a write.
	if resp, _, err := get(t, e.client(false), "https://"+hp+"/ok", "after-long"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("iron-proxy stopped answering after a long URL: %v %v", err, resp)
	}
}
