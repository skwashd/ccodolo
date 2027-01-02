package proxysidecar

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// What the agent writes reaches the log through Observation, so every field of
// it is hostile: escape codes in a path, a host, a method, a rule and an error
// from iron-proxy. None may reach the file, and no secret in any form.
func TestLogHoldsNoEscapeCodeAndNoSecret(t *testing.T) {
	esc := "\x1b"
	set, err := netpolicy.NewSecretSet([]netpolicy.SecretInput{{Name: "GH_TOKEN", Value: []byte("REALVALUE-1f2e3d4c5b6a7988"), Credential: true, Placeholder: []byte("PLACEHOLDER-QAZWSXEDCRFV"), Hosts: []string{"api.example.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	l := NewLog(&out, func() time.Time { return time.Unix(0, 0) })
	l.SetSecrets(set)
	l.Decision(decisiond.Observation{
		Decision: netpolicy.Decision{Allow: false, Code: netpolicy.CodeNotAllowed, Host: "ev" + esc + "[31mil.example.com", Port: 443, Rule: "allow " + esc + "]0;x\x07y"},
		Method:   "GE" + esc + "[2JT",
		Target:   "/p" + esc + "[31m/REALVAL" + esc + "[0mUE-1f2e3d4c5b6a7988?token=PLACEHOLDER-QAZWSXEDCRFV&a=b",
		InAllow:  true,
	})
	l.Decision(decisiond.Observation{
		Decision: netpolicy.Decision{Allow: false, Code: netpolicy.CodeNotAllowed, Host: "other.example.com", Port: 443},
		Method:   "GET", Target: "/secret/path?x=1", InAllow: false,
	})
	l.Close()
	s := out.String()
	for _, bad := range []string{esc, "\x07", "REALVALUE", "REALVAL", "PLACEHOLDER", "/secret/path", "x=1", "token=b"} {
		if strings.Contains(s, bad) {
			t.Errorf("the log holds %q:\n%s", bad, s)
		}
	}
	ls := strings.Split(strings.TrimSpace(s), "\n")
	first, _ := logline.Parse([]byte(ls[0]))
	if first.Host != "evil.example.com" || first.Method != "GET" || first.Path != "/p/[redacted GH_TOKEN]?token=&a=" {
		t.Errorf("first line: %+v", first)
	}
	second, _ := logline.Parse([]byte(ls[1]))
	if second.Path != "" || second.Inspected != logline.InspectedFull {
		t.Errorf("second line: %+v", second)
	}
}

// A line that iron-proxy wrote, with escape codes, is cleaned as well.
func TestLogCleansIronProxyLines(t *testing.T) {
	var out bytes.Buffer
	l := NewLog(&out, nil)
	FilterIronLog(strings.NewReader(`{"level":"INFO","msg":"hi\u001b[31m there","error":"GET https://x.example.com/a?b=c\u001b]0;t\u0007 failed"}`+"\n"), l)
	l.Close()
	if strings.ContainsAny(out.String(), "\x1b\x07") || strings.Contains(out.String(), "a?b=c") {
		t.Errorf("%q", out.String())
	}
}

func TestInspectedFieldFollowsNotFullyCheckedAndTCP(t *testing.T) {
	var out bytes.Buffer
	l := NewLog(&out, nil)
	l.Decision(decisiond.Observation{Decision: netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "a.example.com", Port: 443, NotFullyChecked: true}, Method: "POST", InAllow: true})
	l.Decision(decisiond.Observation{Decision: netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "a.example.com", Port: 443}, Method: "GET", InAllow: true})
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		got, _ := logline.Parse([]byte(line))
		want := logline.InspectedFull
		if got.Method == "POST" {
			want = logline.InspectedPart
		}
		if got.Inspected != want || got.Action != logline.ActionHTTP || got.Decision != logline.DecisionAllowed {
			t.Errorf("%+v", got)
		}
	}
}

// clientHello returns the first record of a real TLS client's handshake.
func clientHello(t *testing.T, name string) []byte {
	t.Helper()
	c, s := net.Pipe()
	got := make(chan []byte, 1)
	go func() {
		buf := make([]byte, 4096)
		n, _ := s.Read(buf)
		got <- buf[:n]
		_ = s.Close()
	}()
	go func() {
		_ = tls.Client(c, &tls.Config{ServerName: name, InsecureSkipVerify: true}).Handshake() //nolint:gosec // the handshake is never finished
	}()
	return <-got
}

func TestServerNameReadsARealClientHello(t *testing.T) {
	for _, name := range []string{"api.example.com", "UP.test", "a-b.c.example.org"} {
		rec := clientHello(t, name)
		want := strings.ToLower(name)
		if got := serverName(rec); got != want {
			t.Errorf("serverName(%s) = %q", name, got)
		}
	}
	for _, bad := range [][]byte{nil, {0x16}, {0x17, 3, 3, 0, 5, 1, 0, 0, 1, 0}, bytes.Repeat([]byte{0x16, 3, 1}, 20)} {
		if got := serverName(bad); got != "" {
			t.Errorf("serverName(%v) = %q", bad, got)
		}
	}
	// A hello cut short at any point is "", and never a panic.
	rec := clientHello(t, "cut.example.com")
	for i := range rec {
		_ = serverName(rec[:i])
	}
	// A name with an escape code in it is not a host name.
	if got := plainHost("a\x1b[31m.example.com"); got != "" {
		t.Errorf("plainHost kept %q", got)
	}
}

// Every form of a secret that the decision service looks for is taken out of the
// path and the query names before they are written, and one with an escape code
// in its middle is too. The value is 24 bytes, so that its base64 has no padding.
func TestLogRedactsEveryFormOfASecret(t *testing.T) {
	v := []byte("sk-live-0123456789abcdef")
	set, err := netpolicy.NewSecretSet([]netpolicy.SecretInput{{Name: "API_KEY", Value: v, Placeholder: []byte("PLACEHOLDER-api-key-zxcvbnm")}})
	if err != nil {
		t.Fatal(err)
	}
	var percentUpper, percentLower strings.Builder
	for _, c := range v {
		fmt.Fprintf(&percentUpper, "%%%02X", c)
		fmt.Fprintf(&percentLower, "%%%02x", c)
	}
	forms := map[string]string{
		"plain":         string(v),
		"query escaped": url.QueryEscape(string(v)),
		"path escaped":  url.PathEscape(string(v)),
		"percent upper": percentUpper.String(),
		"percent lower": percentLower.String(),
		"hex lower":     hex.EncodeToString(v),
		"hex upper":     strings.ToUpper(hex.EncodeToString(v)),
		"base64":        base64.StdEncoding.EncodeToString(v),
		"base64 url":    base64.URLEncoding.EncodeToString(v),
		"base64 raw":    base64.RawURLEncoding.EncodeToString(v),
	}
	for name, form := range forms {
		for _, where := range []string{"/v1/" + form + "/x", "/v1?" + form + "=1", "/v1?a=" + form} {
			var out bytes.Buffer
			l := NewLog(&out, nil)
			l.SetSecrets(set)
			l.Decision(decisiond.Observation{
				Decision: netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "up.example.com", Port: 443}, Method: "GET", Target: where, InAllow: true,
			})
			l.Close()
			if strings.Contains(out.String(), form) || strings.Contains(out.String(), "sk-live") {
				t.Errorf("%s in %s: the form is in the log: %s", name, where, out.String())
			}
			if strings.Contains(where, "a="+form) {
				continue // a query value is dropped, and nothing is left to say
			}
			if !strings.Contains(out.String(), "[redacted API_KEY]") {
				t.Errorf("%s in %s: not redacted: %s", name, where, out.String())
			}
		}
	}
	// An escape code in the middle of the plain form.
	var out bytes.Buffer
	l := NewLog(&out, nil)
	l.SetSecrets(set)
	l.Decision(decisiond.Observation{Decision: netpolicy.Decision{Code: netpolicy.CodeNotAllowed, Host: "h.example.com", Port: 443}, Method: "GET",
		Target: "/" + string(v[:8]) + "\x1b[31m" + string(v[8:]), InAllow: true})
	l.Close()
	if strings.Contains(out.String(), "sk-live") || strings.Contains(out.String(), "0123456789abcdef") {
		t.Errorf("a secret with an escape code in it got through: %s", out.String())
	}
}

// Connections are added in a loop while sweeps run. After each sweep, no
// connection that was in the set when it started is still open to the denied
// host: a connection added during the sweep waits for it, and one added after
// it is decided by the new policy.
func TestConnSetSweepMissesNoConnection(t *testing.T) {
	for run := range 20 {
		var s ConnSet
		var closedMu sync.Mutex
		closed := map[int]bool{}
		var next atomic.Int64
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
					id := int(next.Add(1))
					host := "denied.test"
					if id%3 == 0 {
						host = "kept.test"
					}
					s.add(host, id, func() { closedMu.Lock(); closed[id] = true; closedMu.Unlock() })
				}
			}()
		}
		var allowDenied atomic.Bool
		allowDenied.Store(true)
		for range 30 {
			allowDenied.Store(true)
			before := func(hp HostPort) bool { return true }
			after := func(hp HostPort) bool { return hp.Host != "denied.test" }
			s.Sweep(before, func() {}, after)
			// Whatever the sweep saw, and that is still in the set, was closed if it was denied.
			s.mu.Lock()
			for tc := range s.m {
				closedMu.Lock()
				ok := closed[tc.port]
				closedMu.Unlock()
				if tc.host == "denied.test" && tc.gen < s.gen && !ok {
					t.Errorf("run %d: a connection to the denied host that was in the set before the sweep is open", run)
				}
			}
			s.mu.Unlock()
		}
		close(stop)
		wg.Wait()
	}
}

// Sweep reports what it closed and what it could not match.
func TestConnSetSweepReports(t *testing.T) {
	var s ConnSet
	var closed []string
	s.add("a.test", 443, func() { closed = append(closed, "a1") })
	s.add("a.test", 443, func() { closed = append(closed, "a2") })
	s.add("b.test", 443, func() { closed = append(closed, "b") })
	s.add("", 443, func() { closed = append(closed, "unknown") })
	swapped := false
	got, unmatched := s.Sweep(func(HostPort) bool { return !swapped }, func() { swapped = true }, func(hp HostPort) bool { return hp.Host == "b.test" })
	if got[HostPort{"a.test", 443}] != 2 || len(got) != 1 || unmatched != 1 || len(closed) != 2 {
		t.Errorf("closed %v, unmatched %d, calls %v", got, unmatched, closed)
	}
}
