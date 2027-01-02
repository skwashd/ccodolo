package proxysidecar

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/ironpin"
	"golang.org/x/net/dns/dnsmessage"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
)

// When the decision service refuses, hangs, returns nonsense or is killed, what
// does the test server get? Each case first shows that the server can be
// reached, then breaks the service.
func TestIron_WhenTheServiceFails(t *testing.T) {
	type outcome struct {
		name string
		// svc builds the service for the case. Nil means the default one that allows.
		decide func(release <-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error)
		// serve replaces the gRPC server.
		serve func(net.Listener)
		// kill stops the service after the first request has passed.
		kill bool
		// reaches says whether the server gets the request. This is what iron-proxy
		// does, written down from a run, and a surprise is a test failure to read.
		reaches bool
		hangs   bool
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	cases := []outcome{
		{name: "refuses", decide: func(<-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			return refuseAll
		}},
		{name: "hangs", hangs: true, decide: func(rel <-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			return func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
				<-rel
				return nil, status.Error(codes.Unavailable, "released")
			}
		}},
		{name: "a gRPC error", decide: func(<-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			return func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
				return nil, status.Error(codes.Internal, "boom")
			}
		}},
		{name: "bytes that are not gRPC", serve: func(ln net.Listener) {
			for {
				c, err := ln.Accept()
				if err != nil {
					return
				}
				_, _ = c.Write([]byte("this is not http2 at all\r\n"))
				_ = c.Close()
			}
		}},
		{name: "killed", kill: true},
		{name: "never started", serve: func(ln net.Listener) { _ = ln.Close() }},
		// What iron-proxy treats as an answer: anything that is not REJECT is
		// "continue". These are the surprises.
		{name: "an empty answer (action unspecified)", reaches: true, decide: func(<-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			return func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
				return &transformv1.TransformRequestResponse{}, nil
			}
		}},
		{name: "an action number that does not exist", reaches: true, decide: func(<-chan struct{}) func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			return func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
				return &transformv1.TransformRequestResponse{Action: transformv1.TransformAction(99)}, nil
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			svc := &fakeService{decide: allowAll}
			if tc.decide != nil {
				svc.decide = tc.decide(release)
			}
			e := startIron(t, svc, ironOpts{carved: loopback, serve: tc.serve, noService: false})
			up := startUpstream(t, e.up, nil)
			url := "https://up.test:" + strconv.Itoa(up.port) + "/x"

			if !tc.kill {
				// Show that the server can be reached, with a proxy whose service allows.
				ok := &fakeService{decide: allowAll}
				e2 := startIron(t, ok, ironOpts{carved: loopback, sharedUp: &e.up})
				if resp, _, err := get(t, e2.client(false), url, "reach"); err != nil || resp.StatusCode != 200 {
					t.Fatalf("the server cannot be reached: %v %v", err, resp)
				}
				up.mu.Lock()
				up.hits = nil
				up.mu.Unlock()
			} else {
				if resp, _, err := get(t, e.client(false), url, "reach"); err != nil || resp.StatusCode != 200 {
					t.Fatalf("the server cannot be reached: %v %v", err, resp)
				}
				up.mu.Lock()
				up.hits = nil
				up.mu.Unlock()
				e.grpcSrv.Stop()
			}

			c := e.client(false)
			c.Timeout = 3 * time.Second
			resp, _, err := get(t, c, url, "case")
			status := "no response"
			if resp != nil {
				status = resp.Status
			}
			t.Logf("client got %s (err: %v), the server saw %d requests", status, err, up.count())
			switch {
			case tc.reaches:
				if up.count() == 0 {
					t.Errorf("expected iron-proxy to let this through, as read from its source, and it did not")
				}
			case tc.hangs:
				if err == nil {
					t.Errorf("a hung service did not hang the request: %v", resp)
				}
				if up.count() != 0 {
					t.Errorf("the server saw a request while the service hung")
				}
			default:
				if up.count() != 0 {
					t.Errorf("the server got %d requests when the service failed", up.count())
				}
				if err == nil && resp.StatusCode == 200 {
					t.Errorf("the client got a 200")
				}
			}
		})
	}
}

// The iron-proxy has no time limit on the decision service, so a service that
// hangs would hang a request for good. This is the reason for the watchdog.
func TestIron_NoTimeLimitOnTheService(t *testing.T) {
	slowTests(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	svc := &fakeService{decide: func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
		select {
		case <-release:
		case <-time.After(45 * time.Second):
		}
		return allowAll(nil)
	}}
	e := startIron(t, svc, ironOpts{carved: loopback})
	up := startUpstream(t, e.up, nil)
	c := e.client(false)
	c.Timeout = 60 * time.Second
	start := time.Now()
	resp, _, err := get(t, c, "https://up.test:"+strconv.Itoa(up.port)+"/", "slowsvc")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("a service that answers after %s was not waited for: %v %v", time.Since(start), err, resp)
	}
	t.Logf("iron-proxy waited %s for the service", time.Since(start).Round(time.Second))
}

// A reply that takes 60 seconds to start still arrives, with the header timeout we set.
func TestIron_ReplyThatStartsAfterSixtySeconds(t *testing.T) {
	slowTests(t)
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{carved: loopback})
	up := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(60 * time.Second)
		_, _ = fmt.Fprint(w, "late but whole")
	})
	c := e.client(false)
	c.Timeout = 120 * time.Second
	start := time.Now()
	resp, body, err := get(t, c, "https://up.test:"+strconv.Itoa(up.port)+"/", "late")
	if err != nil || resp.StatusCode != 200 || body != "late but whole" {
		t.Fatalf("after %s: %v %v %q", time.Since(start), err, resp, body)
	}
	t.Logf("the reply started after %s and arrived", time.Since(start).Round(time.Second))
}

// iron-proxy's default for the header timeout is 30 seconds. This shows why we set it.
func TestIron_DefaultHeaderTimeoutCutsOffASlowReply(t *testing.T) {
	slowTests(t)
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{carved: loopback, defaultTimeout: true})
	up := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Second)
		_, _ = fmt.Fprint(w, "late")
	})
	c := e.client(false)
	c.Timeout = 90 * time.Second
	resp, _, err := get(t, c, "https://up.test:"+strconv.Itoa(up.port)+"/", "late30")
	if err == nil && resp.StatusCode == 200 {
		t.Fatalf("the default header timeout did not cut off a 40 second reply")
	}
	t.Logf("with the default timeout the client got %v %v", resp != nil, err)
}

// Names that resolve to a refused address are not connected to.
func TestIron_RefusedRanges(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	// 127.0.0.1 is not carved here.
	e := startIron(t, svc, ironOpts{})
	up := startUpstream(t, e.up, nil)
	for _, tc := range []struct{ name, host string }{
		{"loopback", "loop.test"}, {"private 10.0.0.1", "ten.test"}, {"cloud metadata", "meta.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := e.client(false)
			c.Timeout = 8 * time.Second
			resp, _, err := get(t, c, "https://"+tc.host+":"+strconv.Itoa(up.port)+"/", "deny-"+tc.host)
			if err == nil && resp.StatusCode == 200 {
				t.Fatalf("%s was reached", tc.host)
			}
			t.Logf("%s: %v %v", tc.host, resp != nil && resp.StatusCode != 0, err)
		})
	}
	if up.count() != 0 {
		t.Errorf("the server got %d requests through a refused range", up.count())
	}
	if !strings.Contains(e.log.String(), "denied by upstream_deny_cidrs") {
		t.Errorf("the log does not say why:\n%s", e.log.String())
	}
	// With the address carved out, iron-proxy alone lets EVERY name that gives
	// it through. That is why the guard exists.
	e2 := startIron(t, svc, ironOpts{carved: loopback})
	up2 := startUpstream(t, e2.up, nil)
	for _, host := range []string{"private.test", "other.test"} {
		resp, _, err := get(t, e2.client(false), "https://"+host+":"+strconv.Itoa(up2.port)+"/", "carved-"+host)
		if err != nil || resp.StatusCode != 200 {
			t.Errorf("with 127.0.0.1 carved out, %s: %v %v", host, err, resp)
		}
	}
	// Other private ranges stay refused.
	if resp, _, err := get(t, e2.client(false), "https://ten.test:"+strconv.Itoa(up2.port)+"/", "carved-ten"); err == nil && resp.StatusCode == 200 {
		t.Error("10.0.0.1 was reached when only 127.0.0.1 was carved out")
	}
}

// iron-proxy answers DNS with its own address, and forwards nothing.
func TestIron_DNS(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{records: nil})
	ask := func(name string, typ dnsmessage.Type) dnsmessage.Message {
		t.Helper()
		msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 7, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET}}}
		b, _ := msg.Pack()
		c, err := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ports.DNS)))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write(b)
		buf := make([]byte, 1500)
		n, err := c.Read(buf)
		if err != nil {
			t.Fatalf("no answer for %s: %v", name, err)
		}
		var out dnsmessage.Message
		if err := out.Unpack(buf[:n]); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for _, name := range []string{"example.com.", "something.at.random.example.org.", "a1b2c3.exfil.attacker.test."} {
		m := ask(name, dnsmessage.TypeA)
		if len(m.Answers) != 1 {
			t.Fatalf("%s: %d answers", name, len(m.Answers))
		}
		if a, ok := m.Answers[0].Body.(*dnsmessage.AResource); !ok || a.A != [4]byte{127, 0, 0, 1} {
			t.Errorf("%s answered %v, want the proxy's address", name, m.Answers[0].Body)
		}
	}
	// Other types have no answer, and nothing is forwarded for them either.
	for _, typ := range []dnsmessage.Type{dnsmessage.TypeAAAA, dnsmessage.TypeTXT, dnsmessage.TypeMX} {
		if m := ask("example.com.", typ); len(m.Answers) != 0 {
			t.Errorf("type %v got %d answers", typ, len(m.Answers))
		}
	}
	// Nothing reached the upstream resolver, which is the one thing a lookup
	// could have carried data to.
	e.dns.mu.Lock()
	defer e.dns.mu.Unlock()
	if e.dns.queries != 0 {
		t.Errorf("iron-proxy forwarded %d lookups to its upstream resolver", e.dns.queries)
	}
}

func TestIron_StaticRecords(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{records: []rawRecord{{Name: "primary.db.example.com", IP: "127.0.1.1"}, {Name: "replica.db.example.com", IP: "127.0.1.2"}}})
	for name, want := range map[string][4]byte{"primary.db.example.com.": {127, 0, 1, 1}, "replica.db.example.com.": {127, 0, 1, 2}, "other.example.com.": {127, 0, 0, 1}} {
		msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 9, RecursionDesired: true},
			Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
		b, _ := msg.Pack()
		c, _ := net.Dial("udp", net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ports.DNS)))
		_ = c.SetDeadline(time.Now().Add(3 * time.Second))
		_, _ = c.Write(b)
		buf := make([]byte, 1500)
		n, err := c.Read(buf)
		_ = c.Close()
		if err != nil {
			t.Fatal(err)
		}
		var out dnsmessage.Message
		_ = out.Unpack(buf[:n])
		if len(out.Answers) != 1 || out.Answers[0].Body.(*dnsmessage.AResource).A != want {
			t.Errorf("%s: %+v, want %v", name, out.Answers, want)
		}
	}
}

// What iron-proxy listens on: the DNS and the two listeners we named, metrics on
// loopback, and nothing else. In particular no management API.
func TestIron_Listeners(t *testing.T) {
	svc := &fakeService{decide: allowAll}
	e := startIron(t, svc, ironOpts{})
	got := listenersOf(t, e.cmd.Process.Pid)
	want := map[string]bool{
		"tcp 127.0.0.1:" + strconv.Itoa(e.ports.InternalHTTP):  true,
		"tcp 127.0.0.1:" + strconv.Itoa(e.ports.InternalHTTPS): true,
		"tcp 127.0.0.1:" + strconv.Itoa(e.ports.Metrics):       true,
		"udp 127.0.0.1:" + strconv.Itoa(e.ports.DNS):           true,
	}
	for _, l := range got {
		if !want[l] {
			t.Errorf("iron-proxy listens on %s, which we did not configure", l)
		}
		delete(want, l)
	}
	for l := range want {
		t.Errorf("iron-proxy does not listen on %s", l)
	}
	// The management API is off: its flag was not set, and nothing answers.
	if strings.Contains(string(e.cfgBytes), "management") {
		t.Error("the config mentions the management API")
	}
	// Metrics answer on loopback.
	resp, err := http.Get("http://127.0.0.1:" + strconv.Itoa(e.ports.Metrics) + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

// An upload over 16 MiB. iron-proxy shows the service the first 16 MiB. What it
// does with the rest is what ironpin.ForwardsBodyRemainder records, and this test
// fails when the real binary does something else, so a bump cannot change it
// unseen.
func TestIron_UploadOverTheBodyLimit(t *testing.T) {
	for _, size := range []int{1 << 20, 8 << 20, 16<<20 - 1, 16 << 20, 16<<20 + 1, 17 << 20, 40 << 20} {
		var seen int
		svc := &fakeService{decide: func(in *transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			seen = len(in.GetRequest().GetBody())
			return allowAll(in)
		}}
		e := startIron(t, svc, ironOpts{carved: loopback})
		var got int64
		up := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
			got, _ = io.Copy(io.Discard, r.Body)
			_, _ = fmt.Fprintf(w, "%d", got)
		})
		req, _ := http.NewRequest(http.MethodPost, "https://up.test:"+strconv.Itoa(up.port)+"/up", io.LimitReader(zeroReader{}, int64(size)))
		req.ContentLength = int64(size)
		resp, err := e.client(false).Do(req)
		status := 0
		if resp != nil {
			status = resp.StatusCode
			_ = resp.Body.Close()
		}
		t.Logf("size %d: status %d, err %v; the service was shown %d bytes; the server read %d", size, status, err, seen, got)
		wantSeen := min(size, 16<<20)
		if seen != wantSeen {
			t.Errorf("size %d: the service was shown %d bytes, want %d", size, seen, wantSeen)
		}
		switch {
		case size < 16<<20:
			if got != int64(size) {
				t.Errorf("size %d: the server read %d", size, got)
			}
		case ironpin.ForwardsBodyRemainder:
			if err != nil || got != int64(size) {
				t.Errorf("size %d: ironpin says the rest is forwarded, and the server read %d (err %v)", size, got, err)
			}
		default:
			if got != 16<<20 {
				t.Errorf("size %d: ironpin says the body is cut at the limit, and the server read %d", size, got)
			}
		}
	}
}

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) { clear(p); return len(p), nil }

var _ = context.Background
var _ = os.Remove
var _ = filepath.Join
var _ grpc.Server
