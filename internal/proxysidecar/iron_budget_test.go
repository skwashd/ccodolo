package proxysidecar

// The budget for hosts that no rule names, through the real, pinned iron-proxy
// (CCODOLO_TEST_IRON_PROXY, which scripts/verify.sh proxy sets): what the agent
// reads when a budget is spent, that a reload keeps the counts of hosts it did
// not change, that `net allow` lifts a host, and what the log says.

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

func TestSidecar_BudgetRefusalAndReload(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{unknown: "judge", allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	// An unknown host is reached on 443, the front that has no port in its name: unknown = "judge"
	// refuses another port for a host that no rule names, as unknown = "allow" does. Only the
	// phase after `net allow other.test:P` uses the port of the test server.
	viaPort := false
	status := func(host string, pad int) (int, string, string) {
		t.Helper()
		c, target := s.client("https", false), "https://"+host+"/"+strings.Repeat("a", pad)
		if viaPort {
			c, target = s.client("https:"+p, false), "https://"+host+":"+p+"/"+strings.Repeat("a", pad)
		}
		resp, body, err := get(t, c, target, "b")
		if err != nil {
			t.Fatalf("%s: %v", host, err)
		}
		return resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader), body
	}

	// A small request is paid for and goes on, to the judge, which says no. A URL over what the judge is shown is refused without asking, and has paid.
	if st, code, _ := status("other.test", 10); st != 403 || code != "judge_refused" {
		t.Fatalf("a small request: %d %q", st, code)
	}
	if st, code, _ := status("other.test", 7000); st != 403 || code != "judge_too_long" {
		t.Fatalf("7000 bytes: %d %q", st, code)
	}
	// The next does not fit, and the agent is told why and what to do.
	st, code, body := status("other.test", 2000)
	if st != netpolicy.RefusalStatus || code != "budget_spent" {
		t.Fatalf("a request over the budget: %d %q", st, code)
	}
	for _, want := range []string{"used up", "ccodolo net allow --project triage other.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal %q lacks %q", body, want)
		}
	}
	if strings.Contains(body, "aaaa") {
		t.Error("the refusal repeats the request")
	}
	// Another domain has a budget of its own.
	if _, code, _ := status("pub.test", 2000); code != "judge_refused" {
		t.Fatalf("another domain: %q", code)
	}

	// A reload that changes nothing about other.test keeps what it knows.
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", allow: []string{"up.test:" + p}, deny: []string{"zzz.example.com"}})); err != nil {
		t.Fatal(err)
	}
	if _, code, _ := status("other.test", 2000); code != "budget_spent" {
		t.Fatalf("after an unrelated reload: %q", code)
	}

	// `net allow other.test:P` is a reload with the host in allow. From then on
	// it is never counted, and the request reaches the server.
	before := up.count()
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", allow: []string{"up.test:" + p, "other.test:" + p}, deny: []string{"zzz.example.com"}})); err != nil {
		t.Fatal(err)
	}
	viaPort = true
	if st, _, _ := status("other.test", 5000); st != 200 || up.count() != before+1 {
		t.Fatalf("after net allow: status %d, %d requests reached the server", st, up.count()-before)
	}

	// The host starts again with a whole budget if it is taken out of allow:
	// the change names it, and the budget forgets it.
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", allow: []string{"up.test:" + p}, deny: []string{"zzz.example.com"}})); err != nil {
		t.Fatal(err)
	}
	viaPort = false
	if _, code, _ := status("other.test", 2000); code != "judge_refused" {
		t.Fatalf("after the host left allow: %q", code)
	}

	// What the budget counted is in the log, as numbers and a domain.
	s.p.mu.Lock()
	b := s.p.srv.Budget()
	s.p.mu.Unlock()
	s.p.logBudget(b)
	s.p.log.Close()
	var saw bool
	for _, raw := range strings.Split(s.log.String(), "\n") {
		l, ok := logline.Parse([]byte(raw))
		if !ok || l.Kind != logline.KindBudget {
			continue
		}
		if l.Host == "pub.test" && l.Counted > 2000 && l.Requests == 1 {
			saw = true
		}
		if strings.Contains(raw, "aaaa") {
			t.Errorf("the budget line holds request text: %s", raw)
		}
	}
	if !saw {
		t.Errorf("no budget line for pub.test in the log:\n%s", s.log.String())
	}
}

// A host in allow is never limited by the budget, whatever unknown is.
func TestSidecar_BudgetDoesNotLimitAHostInAllow(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{unknown: "allow", allow: []string{"up.test:" + strconv.Itoa(port), "other.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	// iron-proxy listens for the ports that the policy names, and unknown = "allow"
	// is for 443 and 80, so the host has to be in allow to be reached here. Its
	// large paths pass: the budget does not look at it.
	for i := 0; i < 3; i++ {
		resp, _, err := get(t, c, "https://other.test:"+p+"/"+strings.Repeat("a", 9000), "x")
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("a host in allow was limited: %v %v", resp, err)
		}
	}
}

// What turns one decided request into a stream that cannot be counted is refused
// to a host that no rule names, and still works for one in allow. The request
// is read off the front by the real iron-proxy, so this is what the agent gets.
func TestSidecar_StreamsToUnknownHostsAreRefused(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{unknown: "judge", allow: []string{"up.test:" + strconv.Itoa(port)}}
	}, wsHandler)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	raw := func(host, request string) *http.Response {
		t.Helper()
		front := "https"
		if host == "up.test" {
			front = "https:" + p
		}
		conn, err := tls.Dial("tcp", s.p.Addr(front).String(), &tls.Config{ServerName: host, RootCAs: s.pool, NextProtos: []string{"http/1.1"}})
		must(t, err)
		t.Cleanup(func() { _ = conn.Close() })
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
		_, _ = fmt.Fprint(conn, request)
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		must(t, err)
		return resp
	}
	upgrade := func(host string) string {
		hp := host
		if host == "up.test" {
			hp += ":" + p
		}
		return fmt.Sprintf("GET /ws HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\nSec-WebSocket-Version: 13\r\n\r\n", hp)
	}
	// A host in allow still gets its WebSocket.
	if resp := raw("up.test", upgrade("up.test")); resp.StatusCode != 101 {
		t.Fatalf("a WebSocket to a host in allow: %d", resp.StatusCode)
	}
	// One to a host that no rule names is refused before the upgrade.
	resp := raw("other.test", upgrade("other.test"))
	if resp.StatusCode != 403 || resp.Header.Get(netpolicy.DeniedHeader) != "stream_uncounted" {
		t.Fatalf("a WebSocket to an unknown host: %d %q", resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader))
	}
	body, _ := io.ReadAll(resp.Body)
	for _, want := range []string{"cannot be counted", "ccodolo net allow --project triage other.test"} {
		if !strings.Contains(string(body), want) {
			t.Errorf("the refusal %q lacks %q", body, want)
		}
	}
	hits := up.count()
	// A CONNECT to an unknown host is not a tunnel that anything inside is decided for.
	resp = raw("other.test", "CONNECT other.test:443 HTTP/1.1\r\nHost: other.test:443\r\n\r\n")
	if resp.StatusCode != 403 || resp.Header.Get(netpolicy.DeniedHeader) != "stream_uncounted" {
		t.Fatalf("a CONNECT to an unknown host: %d %q", resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader))
	}
	// A body in chunks with no length is read by iron-proxy and counted at what it was.
	chunk := strings.Repeat("x", 9000)
	resp = raw("other.test", fmt.Sprintf("POST /c HTTP/1.1\r\nHost: other.test\r\nTransfer-Encoding: chunked\r\nConnection: close\r\n\r\n%x\r\n%s\r\n0\r\n\r\n", len(chunk), chunk))
	if resp.StatusCode != 403 || resp.Header.Get(netpolicy.DeniedHeader) != "budget_spent" {
		t.Fatalf("a chunked body of 9000 bytes: %d %q", resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader))
	}
	if up.count() != hits {
		t.Fatalf("%d requests reached the server", up.count()-hits)
	}
}
