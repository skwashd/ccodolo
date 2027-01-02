package proxysidecar

// What `ccodolo net allow` and `net deny` rely on, run against the real,
// pinned iron-proxy (CCODOLO_TEST_IRON_PROXY, which scripts/verify.sh proxy
// sets): a reload that closes what a deny leaves open, the hook that tells
// budgets which hosts changed, and the log with its path, its digest, its size
// limit and its joined repeats.

import (
	"bufio"
	"context"
	"crypto/sha1" //nolint:gosec // the WebSocket handshake is defined with SHA-1
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// wsHandler upgrades to a WebSocket that echoes each read until the client goes.
func wsHandler(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		_, _ = fmt.Fprint(w, "plain")
		return
	}
	conn, rw, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return
	}
	defer func() { _ = conn.Close() }()
	sum := sha1.Sum([]byte(r.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11")) //nolint:gosec
	_, _ = fmt.Fprintf(rw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n", base64.StdEncoding.EncodeToString(sum[:]))
	_ = rw.Flush()
	buf := make([]byte, 64)
	for {
		n, err := rw.Read(buf)
		if err != nil {
			return
		}
		_, _ = rw.Write(append([]byte("echo:"), buf[:n]...))
		_ = rw.Flush()
	}
}

// openWS opens a WebSocket to host through the proxy's front and returns the
// connection and its reader.
func openWS(t *testing.T, s *sidecar, host string, port int) (*tls.Conn, *bufio.Reader) {
	t.Helper()
	conn, err := tls.Dial("tcp", s.p.Addr("https:"+strconv.Itoa(port)).String(), &tls.Config{ServerName: host, RootCAs: s.pool, NextProtos: []string{"http/1.1"}})
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, _ = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: %s:%d\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", host, port)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil || resp.StatusCode != 101 {
		t.Fatalf("the upgrade to %s: %v %v", host, err, resp)
	}
	return conn, br
}

// echoes reports whether the WebSocket still answers.
func echoes(conn *tls.Conn, br *bufio.Reader) bool {
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err := conn.Write([]byte("ping")); err != nil {
		return false
	}
	buf := make([]byte, 64)
	n, err := br.Read(buf)
	return err == nil && string(buf[:n]) == "echo:ping"
}

// A WebSocket was opened while its host was allowed. iron-proxy decides the
// request that opens it and nothing after, so a deny does not reach it. The
// front closes it, and leaves the connection to another host alone.
func TestSidecar_ReloadClosesAnOpenConnectionToADeniedHost(t *testing.T) {
	for _, how := range []string{"removed from allow", "denied"} {
		t.Run(how, func(t *testing.T) {
			var up *upstream
			s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
				p := strconv.Itoa(port)
				return sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}}
			}, wsHandler)
			s.mustLoad()
			s.holdLifeline("")
			p := strconv.Itoa(up.port)

			a1, ar1 := openWS(t, s, "up.test", up.port)
			a2, ar2 := openWS(t, s, "up.test", up.port)
			b, br := openWS(t, s, "other.test", up.port)
			for name, ok := range map[string]bool{"up 1": echoes(a1, ar1), "up 2": echoes(a2, ar2), "other": echoes(b, br)} {
				if !ok {
					t.Fatalf("%s did not echo before the reload", name)
				}
			}

			var next netpolicy.Policy
			if how == "denied" {
				next = newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, deny: []string{"up.test"}})
			} else {
				next = newPolicy(t, sidecarOpts{allow: []string{"other.test:" + p}})
			}
			reply, err := s.reload(next)
			must(t, err)
			if reply.Connections == nil || len(reply.Connections.Closed) != 1 {
				t.Fatalf("the reply does not say what was closed: %+v", reply.Connections)
			}
			if c := reply.Connections.Closed[0]; c.Host != "up.test" || c.Port != up.port || c.Connections != 2 {
				t.Errorf("closed: %+v", c)
			}
			if reply.Connections.Unmatched != 0 {
				t.Errorf("unmatched: %d", reply.Connections.Unmatched)
			}
			if echoes(a1, ar1) || echoes(a2, ar2) {
				t.Error("a connection to the denied host still works after the reload")
			}
			if !echoes(b, br) {
				t.Error("the connection to the host that was not changed was closed")
			}
			// A new request to the denied host is refused.
			resp, _, err := get(t, s.client("https:"+p, false), "https://up.test:"+p+"/", "after")
			if err != nil || resp.StatusCode != 403 {
				t.Errorf("a new request to the denied host: %v %v", err, resp)
			}
		})
	}
}

// A reload that only adds a host closes nothing, and a connection to a host
// that was refused before is not counted as closed.
func TestSidecar_ReloadThatLoosensClosesNothing(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, wsHandler)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	a, ar := openWS(t, s, "up.test", up.port)
	reply, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}}))
	must(t, err)
	if reply.Connections == nil || len(reply.Connections.Closed) != 0 {
		t.Errorf("closed: %+v", reply.Connections)
	}
	if !echoes(a, ar) {
		t.Error("the connection was closed by a reload that allowed more")
	}
}

// A pooled connection that is idle is decided again on its next request, with
// no closing needed.
func TestSidecar_ReloadRefusesTheNextRequestOnAPooledConnection(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	if resp, _, err := get(t, c, "https://up.test:"+p+"/", "one"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	_, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"other.test:" + p}}))
	must(t, err)
	// The client may reuse the connection or find it closed and dial again.
	// Either way the answer is a refusal, and the server sees nothing.
	resp, _, err := get(t, c, "https://up.test:"+p+"/", "two")
	if err != nil || resp.StatusCode != 403 {
		t.Errorf("the next request on the pooled connection: %v %v", err, resp)
	}
	if _, ok := up.byID("two"); ok {
		t.Error("the server saw the request")
	}
}

// Every decision made while a reload goes on is the old policy's or the new one's,
// and never a mix. a.test is allowed before and denied after, and b.test the
// other way round. A mix would show as not_allowed.
func TestSidecar_ReloadIsAtomicUnderLoad(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		return sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, deny: []string{"other.test"}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	oldPol := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, deny: []string{"other.test"}})
	newPol := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, deny: []string{"up.test"}})

	var wg sync.WaitGroup
	stop := make(chan struct{})
	var mu sync.Mutex
	seen := map[string]int{}
	for _, host := range []string{"up.test", "other.test"} {
		for range 3 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				c := s.client("https:"+p, false)
				for {
					select {
					case <-stop:
						return
					default:
					}
					req, _ := http.NewRequest(http.MethodGet, "https://"+host+":"+p+"/", nil)
					resp, err := c.Do(req)
					if err != nil {
						continue // a connection that a reload closed
					}
					code := resp.Header.Get("X-Ccodolo-Denied")
					_ = resp.Body.Close()
					if code == "" {
						code = "allowed"
					}
					mu.Lock()
					seen[host+" "+code]++
					mu.Unlock()
				}
			}()
		}
	}
	for i := range 12 {
		pol := newPol
		if i%2 == 1 {
			pol = oldPol
		}
		if _, err := s.reload(pol); err != nil {
			t.Fatal(err)
		}
		time.Sleep(40 * time.Millisecond)
	}
	close(stop)
	wg.Wait()
	for k, n := range seen {
		switch k {
		case "up.test allowed", "up.test denied", "other.test allowed", "other.test denied":
		default:
			t.Errorf("%d decisions were %q, which neither policy makes", n, k)
		}
	}
	if len(seen) < 3 {
		t.Errorf("the load did not see both policies: %v", seen)
	}
}

// Budgets and the judge's memory learn which hosts a reload changed, through
// Options.OnReload.
func TestSidecar_ReloadTellsTheHookWhichHostsChanged(t *testing.T) {
	var mu sync.Mutex
	var got []netpolicy.Change
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		return sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, opts: func(o *Options) {
			o.OnReload = func(c netpolicy.Change) { mu.Lock(); got = append(got, c); mu.Unlock() }
		}}
	}, nil)
	s.mustLoad()
	p := strconv.Itoa(up.port)
	// A reload that is refused is not a change, and the hook is not called.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "x.example.com:9999"}})); err == nil {
		t.Fatal("a port with no listener was accepted by a reload")
	}
	mu.Lock()
	n := len(got)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("a refused reload called the hook %d times", n)
	}
	_, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p}, deny: []string{"other.test"}}))
	must(t, err)
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("the hook was called %d times", len(got))
	}
	c := got[0]
	has := func(h string) bool {
		for _, x := range c.Hosts {
			if strings.HasPrefix(x, h) {
				return true
			}
		}
		return false
	}
	if !has("other.test") || has("up.test") {
		t.Errorf("hosts that changed: %v", c.Hosts)
	}
	if c.UnknownChanged || c.Old == nil || c.New == nil {
		t.Errorf("%+v", c)
	}
}

// status says which policy is loaded, and that matches the lines of the log.
func TestSidecar_StatusAndTheDigestOnEachLine(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}, opts: func(o *Options) { o.Session = "0a1b2c3d" }}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	status := func() proxywire.StatusReply {
		var out strings.Builder
		must(t, ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(proxywire.StatusDocument())), &out))
		var r proxywire.StatusReply
		must(t, json.Unmarshal([]byte(out.String()), &r))
		return r
	}
	first := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p}})
	if got := status(); got.Policy != first.Digest() || got.Agent != "claude" {
		t.Errorf("status says %+v, the saved policy is %q for claude", got, first.Digest())
	}
	c := s.client("https:"+p, false)
	_, _, _ = get(t, c, "https://up.test:"+p+"/a", "x")
	second := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p}, deny: []string{"zzz.example.com"}})
	reply, err := s.reload(second)
	must(t, err)
	if reply.Policy != second.Digest() || status().Policy != second.Digest() {
		t.Errorf("after a reload: reply %q, status %q, want %q", reply.Policy, status().Policy, second.Digest())
	}
	_, _, _ = get(t, c, "https://up.test:"+p+"/b", "y")
	s.p.log.Close()
	var sawFirst, sawSecond bool
	for _, raw := range strings.Split(s.log.String(), "\n") {
		l, ok := logline.Parse([]byte(raw))
		if !ok || l.Session != "0a1b2c3d" || l.Policy == "" {
			if ok {
				t.Errorf("a line has no session or policy: %s", raw)
			}
			continue
		}
		if l.Kind == logline.KindDecision && l.Path == "/a" && l.Policy == first.Digest() {
			sawFirst = true
		}
		if l.Kind == logline.KindDecision && l.Path == "/b" && l.Policy == second.Digest() {
			sawSecond = true
		}
	}
	if !sawFirst || !sawSecond {
		t.Errorf("each request has to carry the digest of the policy that decided it:\n%s", s.log.String())
	}
}

// The log has the path of an allowed host with the query values dropped and the
// secret taken out, no path for a host that is not in allow, and the same
// refusal said once with a count.
func TestSidecar_LogPathsRedactionAndJoinedRepeats(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		return sidecarOpts{
			allow: []string{"up.test:" + p}, credentials: map[string][]string{"GH_TOKEN": {"up.test"}},
			secrets: []proxywire.SecretValue{{Name: "GH_TOKEN", Credential: true, Value: []byte(testReal), Placeholder: []byte(testPH)}},
		}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	// The real value in the path, which the agent can only know if it was given
	// it some other way.
	_, _, _ = get(t, c, "https://up.test:"+p+"/v1/"+testReal+"/x?token=abc&page=2", "one")
	for range 12 {
		_, _, _ = get(t, c, "https://nothere.test:"+p+"/private/path?k=v", "many")
	}
	s.p.log.Close()
	log := s.log.String()
	for _, bad := range []string{testReal, "abc", "page=2", "/private/path", "k=v"} {
		if strings.Contains(log, bad) {
			t.Errorf("the log holds %q:\n%s", bad, log)
		}
	}
	var saw bool
	var refusals, lines int
	for _, raw := range strings.Split(log, "\n") {
		l, ok := logline.Parse([]byte(raw))
		if !ok {
			continue
		}
		if l.Path == "/v1/[redacted GH_TOKEN]/x?token=&page=" {
			saw = true
		}
		if l.Host == "nothere.test" {
			lines++
			refusals += l.Times()
			if l.Path != "" {
				t.Errorf("a host that is not in allow has a path: %+v", l)
			}
		}
	}
	if !saw {
		t.Errorf("the path of the allowed host is not in the log as expected:\n%s", log)
	}
	if lines != 2 || refusals != 12 {
		t.Errorf("12 refusals of one request should be 2 lines (the first and the count): %d lines, %d refusals", lines, refusals)
	}
}

// A full log says so once, and the proxy goes on deciding.
func TestSidecar_FullLogSaysSoAndDecisionsGoOn(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}, opts: func(o *Options) { o.LogMax = 6000 }}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	for i := range 80 {
		_, _, _ = get(t, c, fmt.Sprintf("https://up.test:%s/fill/%d", p, i), "fill")
	}
	if !s.p.log.Full() {
		t.Fatalf("the log never filled:\n%s", s.log.String())
	}
	if n := len(s.log.String()); n > 6000 {
		t.Errorf("%d bytes written over a limit of 6000", n)
	}
	if strings.Count(s.log.String(), `"kind":"log_full"`) != 1 {
		t.Errorf("the notice must be there once:\n%s", s.log.String())
	}
	// Both answers are the same as before.
	if resp, _, err := get(t, c, "https://up.test:"+p+"/after", "after"); err != nil || resp.StatusCode != 200 {
		t.Errorf("an allowed request after the log filled: %v %v", err, resp)
	}
	if resp, _, err := get(t, c, "https://nothere.test:"+p+"/", "refused"); err != nil || resp.StatusCode != 403 {
		t.Errorf("a refused request after the log filled: %v %v", err, resp)
	}
	var out strings.Builder
	must(t, ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(proxywire.StatusDocument())), &out))
	if !strings.Contains(out.String(), `"log_full":true`) {
		t.Errorf("status does not say that the log is full: %s", out.String())
	}
}

// A status or a reload that arrives before the load is answered and is not the
// load: it does not use up the one chance, and does not stop the proxy. `ccodolo
// net` run while a launch starts must not kill the new session.
func TestSidecar_StatusAndReloadBeforeTheLoadDoNotStopIt(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}, noLoad: true}
	}, nil)
	pol := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(up.port)}})
	var out strings.Builder
	err := ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(proxywire.StatusDocument())), &out)
	if err == nil || !strings.Contains(err.Error(), proxywire.NotLoadedMessage) {
		t.Errorf("status before the load: %v", err)
	}
	if _, err := s.reload(pol); err == nil || !strings.Contains(err.Error(), proxywire.NotLoadedMessage) {
		t.Errorf("reload before the load: %v", err)
	}
	// A second of each, and still nothing has stopped it.
	_ = ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(proxywire.StatusDocument())), &out)
	select {
	case <-s.p.Done():
		t.Fatalf("a status or a reload stopped the proxy: %v", s.p.Err())
	default:
	}
	pj, _ := pol.Marshal()
	reply, err := s.send(proxywire.LoadRequest{
		Kind: proxywire.KindLoad, Version: proxywire.Version, Project: "triage", Policy: pj,
		InsideIP: insideIP, CACert: s.ca[0], CAKey: s.ca[1],
	})
	if err != nil {
		t.Fatalf("the real load after them: %v\n%s", err, s.log.String())
	}
	_ = reply
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	if resp, _, err := get(t, s.client("https:"+p, false), "https://up.test:"+p+"/", "ok"); err != nil || resp.StatusCode != 200 {
		t.Errorf("the proxy does not run after them: %v %v", err, resp)
	}
}

// A reload for another agent is refused by the proxy whatever the host sends.
func TestSidecar_ReloadRefusesAnotherAgent(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	p := strconv.Itoa(up.port)
	other, err := netpolicy.Build(netpolicy.Input{Agent: "codex", Unknown: "deny", Allow: []string{"up.test:" + p}})
	must(t, err)
	_, err = s.reload(other)
	if err == nil || !strings.Contains(err.Error(), `"codex"`) || !strings.Contains(err.Error(), `"claude"`) {
		t.Errorf("a reload for another agent: %v", err)
	}
}

// WebSockets are opened in a loop while reloads allow and deny their host. After a
// deny has been answered, no WebSocket that got its 101 before the answer is
// still open.
func TestSidecar_NoConnectionOpenedDuringADenyReloadIsLeftOpen(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, wsHandler)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	allow := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p}})
	deny := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p}, deny: []string{"up.test"}})

	type wsConn struct {
		c  *tls.Conn
		br *bufio.Reader
	}
	var mu sync.Mutex
	var open []wsConn
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				conn, err := tls.Dial("tcp", s.p.Addr("https:"+p).String(), &tls.Config{ServerName: "up.test", RootCAs: s.pool, NextProtos: []string{"http/1.1"}})
				if err != nil {
					continue
				}
				_, _ = fmt.Fprintf(conn, "GET /ws HTTP/1.1\r\nHost: up.test:%s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", p)
				br := bufio.NewReader(conn)
				resp, err := http.ReadResponse(br, nil)
				if err != nil || resp.StatusCode != 101 {
					_ = conn.Close()
					continue
				}
				mu.Lock()
				open = append(open, wsConn{conn, br})
				mu.Unlock()
			}
		}()
	}
	defer func() { close(stop); wg.Wait() }()
	total := 0
	defer func() {
		if total < 6 {
			t.Errorf("only %d connections were open at a deny, so the test proved little", total)
		}
	}()
	for round := range 6 {
		if _, err := s.reload(allow); err != nil {
			t.Fatal(err)
		}
		time.Sleep(60 * time.Millisecond)
		if _, err := s.reload(deny); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		got := append([]wsConn(nil), open...)
		open = nil
		mu.Unlock()
		total += len(got)
		for i, w := range got {
			if echoes(w.c, w.br) {
				t.Fatalf("round %d: connection %d of %d to the denied host got its 101 before the deny was answered, and is still open", round, i, len(got))
			}
			_ = w.c.Close()
		}
	}
}
