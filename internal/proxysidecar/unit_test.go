package proxysidecar

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the golden file (run with -update to make it): %v", err)
	}
	if string(want) != string(got) {
		t.Errorf("%s differs from the golden copy. Run with -update only for an intended change, and say why in the commit message.\n got: %s", name, got)
	}
}

func TestConfigGolden(t *testing.T) {
	base := ConfigParams{
		InsideIP: netip.MustParseAddr("10.77.0.2"), Ports: DefaultPorts(),
		CACert: "/run/ccodolo/ca.crt", CAKey: "/run/ccodolo/ca.key", DecisionSocket: "/run/ccodolo/decision.sock",
	}
	withTCP := base
	withTCP.Records = []rawtcp.Record{{Name: "primary.db.example.com", IP: "127.0.1.1"}, {Name: "replica.db.example.com", IP: "127.0.1.2"}}
	withPrivate := withTCP
	withPrivate.Carved = []netip.Addr{netip.MustParseAddr("10.20.0.30"), netip.MustParseAddr("fd00::5")}
	for name, p := range map[string]ConfigParams{"default": base, "tcp": withTCP, "private": withPrivate} {
		t.Run(name, func(t *testing.T) {
			b, err := BuildConfig(p).Marshal()
			if err != nil {
				t.Fatal(err)
			}
			golden(t, "iron-proxy-"+name+".json", b)
			// It is JSON, so it is YAML, and it holds no secret: paths and addresses only.
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			for _, bad := range []string{"BEGIN", "token", "password", "secret"} {
				if strings.Contains(strings.ToLower(string(b)), strings.ToLower(bad)) {
					t.Errorf("the config mentions %q", bad)
				}
			}
		})
	}
}

// The settings that the task and design name, read from the struct and not from the golden file.
func TestConfigSettings(t *testing.T) {
	c := BuildConfig(ConfigParams{InsideIP: netip.MustParseAddr("10.77.0.2"), Ports: DefaultPorts(), CACert: "c", CAKey: "k", DecisionSocket: "/s"})
	if c.Proxy.UpstreamResponseHeaderTimeout != "10m" {
		t.Errorf("the header timeout is %s", c.Proxy.UpstreamResponseHeaderTimeout)
	}
	if c.Proxy.MaxRequestBodyBytes != decisiond.MaxRequestBodyBytes || decisiond.MaxRequestBodyBytes != 16<<20 {
		t.Errorf("max_request_body_bytes %d", c.Proxy.MaxRequestBodyBytes)
	}
	if !strings.HasPrefix(c.Metrics.Listen, "127.0.0.1:") || c.DNS.Listen != "10.77.0.2:53" || c.DNS.ProxyIP != "10.77.0.2" {
		t.Errorf("metrics %q dns %q proxy ip %q", c.Metrics.Listen, c.DNS.Listen, c.DNS.ProxyIP)
	}
	if !strings.HasPrefix(c.Proxy.HTTPListen, "127.0.0.1:") || !strings.HasPrefix(c.Proxy.HTTPSListen, "127.0.0.1:") {
		t.Errorf("iron-proxy listens on %q and %q: it must be on loopback", c.Proxy.HTTPListen, c.Proxy.HTTPSListen)
	}
	if c.DNS.UpstreamResolver != "" {
		t.Error("a production config has an upstream resolver")
	}
	if len(c.Transforms) != 1 || c.Transforms[0].Name != "grpc" || !c.Transforms[0].Config.SendRequestBody || c.Transforms[0].Config.Target != "unix:///s" {
		t.Errorf("transforms %+v", c.Transforms)
	}
	if c.TLS.Mode != "mitm" {
		t.Error("TLS is not terminated")
	}
	b, _ := c.Marshal()
	if strings.Contains(string(b), "management") || strings.Contains(string(b), "passthrough") || strings.Contains(string(b), "tunnel") {
		t.Error("the config turns on something that must be off")
	}
}

func TestDenyCIDRs(t *testing.T) {
	for _, s := range []string{"127.0.0.1", "10.0.0.1", "172.31.255.255", "192.168.1.1", "169.254.169.254", "100.64.0.1", "100.100.100.200", "0.0.0.0", "224.0.0.1", "255.255.255.255", "240.0.0.1", "198.18.0.1",
		"::1", "fe80::1", "fd00:ec2::254", "fc00::1", "ff02::1", "::", "::ffff:10.0.0.1", "::ffff:127.0.0.1", "2002:0a00:0001::1", "64:ff9b::a00:1"} {
		if !Refused(netip.MustParseAddr(s)) {
			t.Errorf("%s is not refused", s)
		}
	}
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "172.32.0.1", "100.63.255.255", "100.128.0.1", "192.169.0.1", "2606:4700::1111", "2001:4860:4860::8888", "::ffff:8.8.8.8"} {
		if Refused(netip.MustParseAddr(s)) {
			t.Errorf("%s is refused, and it is public", s)
		}
	}
	if len(DenyCIDRs) < 20 {
		t.Error("the list is short")
	}
}

func TestCarvingAnAddressOutOfTheRefusedRanges(t *testing.T) {
	carve := []netip.Addr{netip.MustParseAddr("10.20.0.30"), netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("fd00::5"), netip.MustParseAddr("::ffff:10.20.0.31")}
	cidrs := DenyCIDRsExcept(carve)
	var prefixes []netip.Prefix
	for _, c := range cidrs {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			t.Fatal(err)
		}
		prefixes = append(prefixes, p)
	}
	refused := func(s string) bool {
		a := netip.MustParseAddr(s)
		for _, p := range prefixes {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	for _, s := range []string{"10.20.0.30", "10.20.0.31", "127.0.0.1", "fd00::5"} {
		if refused(s) {
			t.Errorf("%s was carved out and is still refused", s)
		}
	}
	// Everything next to them is still refused: the neighbours, the rest of the
	// range, and the other ranges.
	for _, s := range []string{"10.20.0.29", "10.20.0.32", "10.20.0.0", "10.0.0.1", "10.255.255.255", "127.0.0.2", "127.0.0.0", "127.255.255.255", "fd00::4", "fd00::6", "fd00:ec2::254", "192.168.1.1", "169.254.169.254", "::1"} {
		if !refused(s) {
			t.Errorf("%s was opened by carving other addresses out", s)
		}
	}
	// The result is a complete cover: no address that was open is now refused.
	for _, s := range []string{"8.8.8.8", "1.1.1.1", "2606:4700::1111"} {
		if refused(s) {
			t.Errorf("%s became refused", s)
		}
	}
	// No carve, no change.
	if got := DenyCIDRsExcept(nil); fmt.Sprint(got) != fmt.Sprint(DenyCIDRs) {
		t.Error("carving nothing changed the list")
	}
	if got := DenyCIDRsExcept([]netip.Addr{netip.MustParseAddr("8.8.8.8")}); fmt.Sprint(got) != fmt.Sprint(DenyCIDRs) {
		t.Error("carving a public address changed the list")
	}
}

func TestGuardReview(t *testing.T) {
	look := func(table map[string]string) LookupFunc {
		return func(_ context.Context, h string) ([]netip.Addr, error) {
			ip, ok := table[h]
			if !ok {
				return nil, fmt.Errorf("no such host")
			}
			return []netip.Addr{netip.MustParseAddr(ip)}, nil
		}
	}
	priv := PrivateHosts{Entries: []string{"git.corp.example:443"}, Addresses: []netip.Addr{netip.MustParseAddr("10.1.2.3")}}
	g := NewGuard(priv, look(map[string]string{"git.corp.example": "10.1.2.3", "alias.example.com": "10.1.2.3", "public.example.com": "93.184.216.34"}))
	allow := func(host string, port int) netpolicy.Decision {
		return netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: host, Port: port}
	}
	ctx := context.Background()
	for name, tc := range map[string]struct {
		d    netpolicy.Decision
		want netpolicy.Code
	}{
		"the listed host and port":          {allow("git.corp.example", 443), netpolicy.CodeAllowed},
		"the listed host on another port":   {allow("git.corp.example", 8443), netpolicy.CodePrivateAddress},
		"another name for the same address": {allow("alias.example.com", 443), netpolicy.CodePrivateAddress},
		"a public name":                     {allow("public.example.com", 443), netpolicy.CodeAllowed},
		"a name that does not resolve":      {allow("nothing.example.com", 443), netpolicy.CodeLookupFailed},
		"a refusal stays a refusal":         {netpolicy.Decision{Code: netpolicy.CodeNotAllowed, Host: "alias.example.com", Port: 443}, netpolicy.CodeNotAllowed},
	} {
		got := g.Review(ctx, tc.d)
		if got.Code != tc.want || got.Allow != (tc.want == netpolicy.CodeAllowed) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
	// With no private host, the guard does nothing, and never looks anything up.
	none := NewGuard(PrivateHosts{}, func(context.Context, string) ([]netip.Addr, error) {
		t.Error("a lookup with no private host")
		return nil, nil
	})
	if got := none.Review(ctx, allow("alias.example.com", 443)); !got.Allow {
		t.Error("the guard refused with nothing to guard")
	}
	// After a reload that drops the private host, the address stays guarded.
	g.Set(PrivateHosts{Addresses: priv.Addresses})
	if got := g.Review(ctx, allow("git.corp.example", 443)); got.Allow {
		t.Error("a name for the address was allowed when the private host was dropped")
	}
}

// The name of the host leads to the machine that runs the containers. The judge and
// unknown = "allow" cannot open it, under that name or another, and a rule of the user's for the
// name itself can.
func TestGuardRefusesTheHostUnlessTheUserNamedIt(t *testing.T) {
	table := map[string]string{HostName: "203.0.113.113", "alias.example.com": "203.0.113.113", "public.example.com": "93.184.216.34"}
	lookups := 0
	g := NewGuard(PrivateHosts{}, func(_ context.Context, h string) ([]netip.Addr, error) {
		lookups++
		ip, ok := table[h]
		if !ok {
			return nil, fmt.Errorf("no such host")
		}
		return []netip.Addr{netip.MustParseAddr(ip)}, nil
	})
	ctx := context.Background()
	d := func(host, rule string) netpolicy.Decision {
		return netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: host, Port: 8080, Rule: rule}
	}
	// With no address for the host, the guard does nothing and looks nothing up.
	if got := g.Review(ctx, d(HostName, "")); !got.Allow || lookups != 0 {
		t.Errorf("with no host address: %+v, %d lookups", got, lookups)
	}
	g.SetHost([]netip.Addr{netip.MustParseAddr("203.0.113.113")})
	for name, tc := range map[string]struct {
		d    netpolicy.Decision
		want netpolicy.Code
	}{
		"the name, allowed by the judge or by unknown": {d(HostName, ""), netpolicy.CodePrivateAddress},
		"the name, by a rule of the user's":            {d(HostName, "host.docker.internal:8080"), netpolicy.CodeAllowed},
		"another name for the address":                 {d("alias.example.com", ""), netpolicy.CodePrivateAddress},
		"another name, by a rule":                      {d("alias.example.com", "*.example.com"), netpolicy.CodePrivateAddress},
		"a public name":                                {d("public.example.com", ""), netpolicy.CodeAllowed},
	} {
		got := g.Review(ctx, tc.d)
		if got.Code != tc.want || got.Allow != (tc.want == netpolicy.CodeAllowed) {
			t.Errorf("%s: got %+v", name, got)
		}
	}
}

func TestReviewRefusesACutBodyWhenTheProxyWouldCutIt(t *testing.T) {
	g := NewGuard(PrivateHosts{}, nil)
	d := netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "up.example.com", Port: 443, NotFullyChecked: true}
	if got := Review(g, false)(context.Background(), d); got.Allow || got.Code != netpolicy.CodeBodyTooLarge {
		t.Errorf("got %+v", got)
	}
	if got := Review(g, true)(context.Background(), d); !got.Allow {
		t.Errorf("a proxy that forwards the rest was refused: %+v", got)
	}
	d.NotFullyChecked = false
	if got := Review(g, false)(context.Background(), d); !got.Allow {
		t.Errorf("a small body was refused: %+v", got)
	}
}

func TestFindPrivateHostsPortsAndWarnings(t *testing.T) {
	look := func(_ context.Context, h string) ([]netip.Addr, error) {
		switch h {
		case "git.corp.example":
			return []netip.Addr{netip.MustParseAddr("10.1.2.3")}, nil
		case "wiki.corp.example":
			return []netip.Addr{netip.MustParseAddr("192.168.4.4"), netip.MustParseAddr("93.184.216.34")}, nil
		case "public.example.com":
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		}
		return nil, fmt.Errorf("no such host")
	}
	pol, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"git.corp.example:443", "wiki.corp.example", "public.example.com:8443", "*.corp.example:443", "gone.example.com:443"}})
	if err != nil {
		t.Fatal(err)
	}
	got := FindPrivateHosts(context.Background(), &pol, look)
	if len(got.Entries) != 1 || got.Entries[0] != "git.corp.example:443" {
		t.Errorf("entries %v", got.Entries)
	}
	if len(got.Addresses) != 1 || got.Addresses[0].String() != "10.1.2.3" {
		t.Errorf("addresses %v", got.Addresses)
	}
	if len(got.Warnings) != 2 || !strings.Contains(strings.Join(got.Warnings, " "), "wiki.corp.example:443") || !strings.Contains(strings.Join(got.Warnings, " "), "gone.example.com:443 could not be looked up") {
		t.Errorf("warnings %v", got.Warnings)
	}
}

func TestFrontLimitsConnectionsAndRefusesTheRestAfterAWait(t *testing.T) {
	back, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = back.Close() }()
	go func() {
		for {
			c, err := back.Accept()
			if err != nil {
				return
			}
			go func() { _, _ = io.Copy(c, c); _ = c.Close() }()
		}
	}()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = ln.Close() }()
	f := &Front{Target: func() (string, error) { return back.Addr().String(), nil }, Slots: make(chan struct{}, 3), Wait: 300 * time.Millisecond}
	go f.Serve(ln)
	var open []net.Conn
	for i := 0; i < 3; i++ {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		open = append(open, c)
		_, _ = c.Write([]byte("x"))
		b := make([]byte, 1)
		_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(c, b); err != nil {
			t.Fatalf("connection %d was not served: %v", i, err)
		}
	}
	// The fourth waits, and is closed when no slot frees.
	c, _ := net.Dial("tcp", ln.Addr().String())
	start := time.Now()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, err := c.Read(make([]byte, 1))
	if err != io.EOF && err == nil {
		t.Errorf("the fourth connection was served: %v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 2*time.Second {
		t.Errorf("the fourth connection was closed after %s, want about the wait of 300ms", d)
	}
	// A slot that frees in time is used.
	c2, _ := net.Dial("tcp", ln.Addr().String())
	time.AfterFunc(100*time.Millisecond, func() { _ = open[0].Close() })
	_, _ = c2.Write([]byte("y"))
	b := make([]byte, 1)
	_ = c2.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(c2, b); err != nil {
		t.Errorf("a connection that waited for a slot was not served: %v", err)
	}
	for _, c := range append(open, c, c2) {
		_ = c.Close()
	}
	s := f.Stats()
	if s.Refused != 1 || s.Accepted != 4 || s.PeakConns != 3 {
		t.Errorf("stats %+v", s)
	}
}

func TestFrontClosesAConnectionThatSendsNothing(t *testing.T) {
	back, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = back.Close() }()
	go func() {
		for {
			if c, err := back.Accept(); err != nil {
				return
			} else {
				_ = c
			}
		}
	}()
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer func() { _ = ln.Close() }()
	f := &Front{Target: func() (string, error) { return back.Addr().String(), nil }, Slots: make(chan struct{}, 1), FirstByte: 200 * time.Millisecond}
	go f.Serve(ln)
	c, _ := net.Dial("tcp", ln.Addr().String())
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Error("read data from a silent connection")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Error("the silent connection was not closed")
	}
	// And the slot is free again.
	if len(f.Slots) != 0 {
		t.Errorf("%d slots still held", len(f.Slots))
	}
}

func TestFilterIronLogDropsRequestLinesAndRedactsURLs(t *testing.T) {
	in := strings.Join([]string{
		`{"time":"t","level":"INFO","msg":"https proxy starting","addr":"127.0.0.1:7443"}`,
		`{"time":"t","level":"INFO","msg":"request","audit":{"host":"api.example.com","method":"GET","path":"/v1/secret-path","action":"allow","status_code":200}}`,
		`{"time":"t","level":"WARN","msg":"request","audit":{"host":"x.example.com","method":"POST","path":"/p?token=ABC","action":"reject","status_code":403}}`,
		`{"time":"t","level":"ERROR","msg":"request","audit":{"host":"user:pw@ten.example.com:8443/path?q=1","path":"/leak?q=1","action":"error","status_code":502},"error":"Get \"https://ten.example.com:8443/leak?q=1\": denied by upstream_deny_cidrs: 10.0.0.1 in 10.0.0.0/8"}`,
		`{"time":"t","level":"WARN","msg":"tunnel transform error","error":"dial https://h.example.com/a?b=c failed"}`,
		`not json at all https://x.example.com/secret?k=v`,
	}, "\n")
	var out lockedBuffer
	FilterIronLog(strings.NewReader(in), NewLog(&out, func() time.Time { return time.Unix(0, 0) }))
	got := out.String()
	for _, secret := range []string{"secret-path", "token=ABC", "/leak", "q=1", "user:pw", "secret?k=v", "a?b=c"} {
		if strings.Contains(got, secret) {
			t.Errorf("the filtered log holds %q:\n%s", secret, got)
		}
	}
	for _, want := range []string{"https proxy starting", `"kind":"upstream_error"`, `"host":"ten.example.com:8443"`, `"status":502`, "denied by upstream_deny_cidrs", `"tunnel transform error"`, "<url>"} {
		if !strings.Contains(got, want) {
			t.Errorf("the filtered log lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != 4 {
		t.Errorf("expected 4 lines (start, upstream error, tunnel error, garbage), got:\n%s", got)
	}
}

func TestLogLinesHoldNoRequestText(t *testing.T) {
	var out lockedBuffer
	l := NewLog(&out, func() time.Time { return time.Unix(0, 0) })
	l.Decision(decisiond.Observation{Decision: netpolicy.Decision{Allow: false, Code: netpolicy.CodeNotAllowed, Host: "up.example.com", Port: 443, Rule: "allow x"}, Method: "GET", Duration: 1500 * time.Microsecond})
	l.TCP(rawtcp.Event{Number: 2, Host: "10.1.1.1", Port: 5432, Result: "connected", BytesIn: 10, BytesOut: 20, Duration: time.Second})
	var lines []map[string]any
	for _, s := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, m)
	}
	if lines[0]["host"] != "up.example.com" || lines[0]["code"] != "not_allowed" || lines[0]["ms"] != 1.5 || lines[0]["time"] == nil {
		t.Errorf("decision line %v", lines[0])
	}
	if lines[1]["host"] != "10.1.1.1" || lines[1]["bytes_sent"] != float64(10) || lines[1]["bytes_received"] != float64(20) {
		t.Errorf("tcp line %v", lines[1])
	}
	var nilLog *Log
	nilLog.Event("nothing") // a nil log is fine
}

var _ = bytes.NewReader
var _ sync.Mutex

// A line of 3 MiB must not stop the reader: iron-proxy blocks on its next
// write if nothing drains its standard error.
func TestFilterIronLogSurvivesAVeryLongLine(t *testing.T) {
	long := `{"time":"t","level":"WARN","msg":"` + strings.Repeat("A", 3<<20) + `"}`
	in := `{"level":"INFO","msg":"before"}` + "\n" + long + "\n" + strings.Repeat("x", 5<<20) + "\n" + `{"level":"INFO","msg":"after"}` + "\n"
	var out lockedBuffer
	FilterIronLog(strings.NewReader(in), NewLog(&out, func() time.Time { return time.Unix(0, 0) }))
	got := out.String()
	for _, want := range []string{"before", "after", "too long and was dropped"} {
		if !strings.Contains(got, want) {
			t.Errorf("the log lacks %q:\n%.500s", want, got)
		}
	}
	if len(got) > 2000 || strings.Contains(got, "AAAA") || strings.Contains(got, "xxxx") {
		t.Errorf("the dropped lines left content in the log (%d bytes)", len(got))
	}
	if strings.Count(got, "too long") != 2 {
		t.Errorf("want one note for each long line:\n%s", got)
	}
}

func TestAddressesThatMustStayRefusedAreNeverCarvedOut(t *testing.T) {
	realBadAddress(t)
	for _, ip := range []string{"127.0.0.1", "127.5.5.5", "169.254.169.254", "169.254.1.1", "0.0.0.0", "100.100.100.200", "168.63.129.16", "192.0.0.192",
		"::1", "fe80::1", "fd00:ec2::254", "fd20:ce::254", "::ffff:127.0.0.1", "::ffff:169.254.169.254", "::", "224.0.0.1"} {
		look := func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{netip.MustParseAddr(ip)}, nil }
		pol, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"x.example.com:443"}})
		if err != nil {
			t.Fatal(err)
		}
		got := FindPrivateHosts(context.Background(), &pol, look)
		if len(got.Addresses) != 0 || len(got.Entries) != 0 {
			t.Errorf("%s was carved out: %+v", ip, got)
		}
		if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "x.example.com") || !strings.Contains(got.Warnings[0], "stays refused") {
			t.Errorf("%s: warnings %v", ip, got.Warnings)
		}
		cidrs := DenyCIDRsExcept(got.Addresses)
		if fmt.Sprint(cidrs) != fmt.Sprint(DenyCIDRs) {
			t.Errorf("%s changed the list of refused ranges", ip)
		}
	}
	// A private address still is, and a name with both keeps the private one and warns of the other.
	look := func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("10.1.2.3"), netip.MustParseAddr("169.254.169.254")}, nil
	}
	pol, _ := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"x.example.com:443"}})
	got := FindPrivateHosts(context.Background(), &pol, look)
	if len(got.Addresses) != 1 || got.Addresses[0].String() != "10.1.2.3" || len(got.Warnings) != 1 {
		t.Errorf("%+v", got)
	}
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func TestGuardCache(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1000, 0)}
	var mu sync.Mutex
	calls := 0
	answer := "93.184.216.34"
	fail := false
	release := make(chan struct{})
	var block bool
	look := func(context.Context, string) ([]netip.Addr, error) {
		mu.Lock()
		calls++
		a, f, b := answer, fail, block
		mu.Unlock()
		if b {
			<-release
		}
		if f {
			return nil, fmt.Errorf("servfail")
		}
		return []netip.Addr{netip.MustParseAddr(a)}, nil
	}
	g := NewGuard(PrivateHosts{Entries: []string{"git.corp.example:443"}, Addresses: []netip.Addr{netip.MustParseAddr("10.1.2.3")}}, look)
	g.now = clock.now
	d := netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "api.example.com", Port: 443}
	ctx := context.Background()
	n := func() int { mu.Lock(); defer mu.Unlock(); return calls }

	// Many requests, one lookup.
	for i := 0; i < 50; i++ {
		if !g.Review(ctx, d).Allow {
			t.Fatal("refused")
		}
	}
	if n() != 1 {
		t.Errorf("%d lookups for 50 requests", n())
	}
	// A fresh lookup after the time, and the name has turned to a carved address.
	mu.Lock()
	answer = "10.1.2.3"
	mu.Unlock()
	clock.add(GuardCacheTTL - time.Millisecond)
	if !g.Review(ctx, d).Allow || n() != 1 {
		t.Error("the answer was looked up again too soon")
	}
	clock.add(2 * time.Millisecond)
	if got := g.Review(ctx, d); got.Allow || got.Code != netpolicy.CodePrivateAddress {
		t.Errorf("a name that turned to a carved address after the cache ran out: %+v", got)
	}
	if n() != 2 {
		t.Errorf("%d lookups", n())
	}
	// A failure is refused with its own code, and kept for a shorter time.
	mu.Lock()
	fail = true
	mu.Unlock()
	clock.add(GuardCacheTTL)
	got := g.Review(ctx, d)
	if got.Allow || got.Code != netpolicy.CodeLookupFailed || !strings.Contains(got.Message("p"), "could not be looked up") {
		t.Errorf("a failed lookup: %+v", got)
	}
	before := n()
	g.Review(ctx, d)
	if n() != before {
		t.Error("a failure was not kept at all")
	}
	mu.Lock()
	fail = false
	answer = "93.184.216.34"
	mu.Unlock()
	clock.add(GuardFailureTTL + time.Millisecond)
	if !g.Review(ctx, d).Allow {
		t.Error("a failure was kept longer than its time")
	}
	if GuardFailureTTL >= GuardCacheTTL {
		t.Error("a failure is kept as long as an answer")
	}

	// Lookups of one name that are in flight are joined.
	mu.Lock()
	block, calls = true, 0
	mu.Unlock()
	d2 := netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "slow.example.com", Port: 443}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); g.Review(ctx, d2) }()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	if n() != 1 {
		t.Errorf("%d lookups for 20 joined requests", n())
	}
}

func TestFindPrivateHostsWarnsOfAPortedNameThatDoesNotResolve(t *testing.T) {
	look := func(context.Context, string) ([]netip.Addr, error) { return nil, fmt.Errorf("no such host") }
	pol, _ := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"git.corp.example:443", "plain.example.com"}})
	got := FindPrivateHosts(context.Background(), &pol, look)
	if len(got.Failed) != 1 || got.Failed[0] != "git.corp.example:443" {
		t.Errorf("failed %v", got.Failed)
	}
	if len(got.Warnings) != 1 || !strings.Contains(got.Warnings[0], "git.corp.example:443 could not be looked up") {
		t.Errorf("warnings %v", got.Warnings)
	}
}

// With credentials the config gains the secrets transform, after the grpc one so
// that the decision service sees the placeholder and never the real value. It
// has the placeholder, which is not secret, and the name of a variable, and
// never a real value. The configs above, which have none, did not change.
func TestConfigGoldenCredentials(t *testing.T) {
	p := ConfigParams{
		InsideIP: netip.MustParseAddr("10.77.0.2"), Ports: DefaultPorts(),
		CACert: "/run/ccodolo/ca.crt", CAKey: "/run/ccodolo/ca.key", DecisionSocket: "/run/ccodolo/decision.sock",
		Swaps: []Swap{
			{Var: SwapVar(0), Placeholder: "PLACEHOLDER-gh-AAAABBBBCCCC", Hosts: []string{"api.github.com", "github.com"}},
			{Var: SwapVar(1), Placeholder: "PLACEHOLDER-api-DDDDEEEEFFFF", Hosts: []string{"api.anthropic.com"}},
		},
	}
	c := BuildConfig(p)
	b, err := c.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "iron-proxy-credentials.json", b)
	if len(c.Transforms) != 2 || c.Transforms[0].Name != "grpc" || c.Transforms[1].Name != "secrets" {
		t.Fatalf("transforms = %+v", c.Transforms)
	}
	for _, e := range c.Transforms[1].Secrets {
		if e.Source.Type != "env" || !strings.HasPrefix(e.Source.Var, "CCODOLO_CRED_") {
			t.Errorf("source = %+v", e.Source)
		}
		for _, r := range e.Rules {
			if !r.RequireTLS {
				t.Errorf("rule %+v can swap over plain HTTP", r)
			}
		}
	}
	// No swaps, no transform: the config is what it was.
	p.Swaps = nil
	if got := BuildConfig(p).Transforms; len(got) != 1 {
		t.Errorf("a config with no credentials has %d transforms", len(got))
	}
}

// A body that the search could not read is marked in the log with its own field.
func TestLogMarksAnUnreadableBody(t *testing.T) {
	var buf bytes.Buffer
	l := NewLog(&buf, nil)
	l.Decision(decisiond.Observation{Decision: netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed, Host: "example.com", Port: 443, Unreadable: true}, Method: "POST"})
	out := buf.String()
	for _, w := range []string{`"inspected":"part"`, `"body_unreadable":true`, `"code":"allowed"`} {
		if !strings.Contains(out, w) {
			t.Errorf("the log lacks %s: %s", w, out)
		}
	}
}
