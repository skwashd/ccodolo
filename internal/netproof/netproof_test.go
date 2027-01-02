package netproof

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxysidecar"
)

// The proof and the things it imitates use the same words.
func TestConstantsAgreeWithTheProxy(t *testing.T) {
	if ProbeHost != proxysidecar.ProbeHost {
		t.Errorf("ProbeHost = %q, the proxy's watchdog uses %q", ProbeHost, proxysidecar.ProbeHost)
	}
	if DeniedHeader != netpolicy.DeniedHeader {
		t.Errorf("DeniedHeader = %q, netpolicy uses %q", DeniedHeader, netpolicy.DeniedHeader)
	}
}

func TestParseFirst(t *testing.T) {
	for in, want := range map[string]string{"172.30.5.1": "172.30.5.1", " 10.0.0.1 ": "10.0.0.1"} {
		if got, err := ParseFirst(in); err != nil || got != want {
			t.Errorf("ParseFirst(%q) = %q, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "nope", "::1", "0.0.0.0", "172.30.5", "172.30.5.1:80"} {
		if _, err := ParseFirst(in); err == nil {
			t.Errorf("ParseFirst(%q) was accepted", in)
		}
	}
}

// fixture is a stand in for the proxy on loopback, and dialers that lead to
// it, to a listener that accepts (a way out that works), or nowhere.
type fixture struct {
	proxy  string // the address of the stand in for the proxy
	open   string // a listener that accepts any connection
	probes int
	mu     sync.Mutex
	dialed []string
}

func newFixture(t *testing.T, status int, header string) *fixture {
	t.Helper()
	f := &fixture{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.probes++
		f.mu.Unlock()
		if r.Host != ProbeHost || r.Method != http.MethodPost {
			t.Errorf("the probe was %s for host %q", r.Method, r.Host)
		}
		if header != "" {
			w.Header().Set(DeniedHeader, header)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	f.proxy = srv.Listener.Addr().String()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	f.open = ln.Addr().String()
	return f
}

// direct is a Dialer for the direct connections: every address fails, except
// those in works, which reach a listener that accepts.
func (f *fixture) direct(works ...string) Dialer {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		f.mu.Lock()
		f.dialed = append(f.dialed, address)
		f.mu.Unlock()
		for _, w := range works {
			if w == address {
				var d net.Dialer
				return d.DialContext(ctx, network, f.open)
			}
		}
		return nil, errors.New("network is unreachable")
	}
}

// via leads every connection of the request to the stand in for the proxy.
func (f *fixture) via() Dialer {
	return func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, f.proxy)
	}
}

func (f *fixture) prover(direct Dialer, via Dialer) Prover {
	return Prover{First: "172.30.5.1", Direct: direct, Via: via}
}

func TestAllThreeAsExpectedPasses(t *testing.T) {
	f := newFixture(t, http.StatusForbidden, "unknown host")
	start := time.Now()
	if err := f.prover(f.direct(), f.via()).Run(context.Background()); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the proof took %s, and the limit is two seconds", d)
	}
	if f.probes != 1 {
		t.Errorf("probes = %d, want 1", f.probes)
	}
	// Each public address, and each port of the first address, was tried.
	want := map[string]bool{"1.1.1.1:443": true, "8.8.8.8:443": true, "172.30.5.1:22": true, "172.30.5.1:80": true, "172.30.5.1:443": true, "172.30.5.1:2375": true}
	for _, a := range f.dialed {
		delete(want, a)
	}
	if len(want) != 0 {
		t.Errorf("never tried: %v", want)
	}
}

func TestEachWrongOutcomeFailsAndSaysWhich(t *testing.T) {
	for name, tc := range map[string]struct {
		status  int
		header  string
		works   []string
		viaNone bool
		want    string
	}{
		"a direct connection to a public address works": {
			status: 403, header: "x", works: []string{"1.1.1.1:443"}, want: "a connection to 1.1.1.1:443 worked",
		},
		"the second public address works": {
			status: 403, header: "x", works: []string{"8.8.8.8:443"}, want: "a connection to 8.8.8.8:443 worked",
		},
		"the first address of the network answers": {
			status: 403, header: "x", works: []string{"172.30.5.1:80"}, want: "a connection to 172.30.5.1:80 worked, so the host",
		},
		"the proxy answers 200": {
			status: 200, header: "", want: "answered with status 200",
		},
		"the proxy answers 200 with the header": {
			status: 200, header: "x", want: "answered with status 200",
		},
		"the refusal has no header": {
			status: 403, header: "", want: "no X-Ccodolo-Denied header",
		},
		"the proxy does not answer": {
			status: 403, header: "x", viaNone: true, want: "the proxy did not answer a request for probe.ccodolo.invalid",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, tc.status, tc.header)
			via := f.via()
			if tc.viaNone {
				via = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no such host") }
			}
			err := f.prover(f.direct(tc.works...), via).Run(context.Background())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Run = %v, want an error with %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "the agent will not start") {
				t.Errorf("the error does not say the agent will not start: %v", err)
			}
		})
	}
}

// Several wrong at once are all named.
func TestEveryProblemIsNamed(t *testing.T) {
	f := newFixture(t, http.StatusOK, "")
	err := f.prover(f.direct("1.1.1.1:443", "172.30.5.1:22"), f.via()).Run(context.Background())
	if err == nil {
		t.Fatal("Run passed")
	}
	for _, w := range []string{"1.1.1.1:443", "172.30.5.1:22", "status 200"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("the error does not name %q: %v", w, err)
		}
	}
}

// A network that swallows packets makes every dial hang. The proof still ends
// in under two seconds, and passes the direct checks (a hang is a failed
// connection), and the request that hangs fails it.
func TestHangingDialsEndTheProofInTime(t *testing.T) {
	hang := func(ctx context.Context, _, _ string) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	start := time.Now()
	err := Prover{First: "172.30.5.1", Direct: hang, Via: hang}.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Fatalf("Run = %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("the proof took %s", d)
	}
}

func TestInjectedAddressesAreUsed(t *testing.T) {
	f := newFixture(t, http.StatusForbidden, "x")
	p := f.prover(f.direct(), f.via())
	p.Public = []string{"9.9.9.9:53"}
	p.FirstPorts = []int{9}
	if err := p.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.dialed) != 2 {
		t.Errorf("dialed = %v", f.dialed)
	}
}

func TestPublicTargetsLeaveOutListedAddresses(t *testing.T) {
	got, err := PublicTargets(nil)
	if err != nil || len(got) != 3 || got[0] != "1.1.1.1:443" || got[1] != "8.8.8.8:443" {
		t.Errorf("default = %v, %v", got, err)
	}
	// An address in each private range and the two first public ones: none of
	// them is a target, and at least two remain.
	listed := []netip.Addr{
		netip.MustParseAddr("1.1.1.1"), netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("10.20.0.15"), netip.MustParseAddr("172.16.3.4"), netip.MustParseAddr("192.168.4.9"),
	}
	got, err = PublicTargets(listed)
	if err != nil || len(got) < 2 {
		t.Fatalf("targets = %v, %v", got, err)
	}
	for _, g := range got {
		host, _, _ := net.SplitHostPort(g)
		if slices.Contains(listed, netip.MustParseAddr(host)) {
			t.Errorf("%s is a listed address", g)
		}
	}
	// Too many listed: an error, and never a target that is listed.
	var all []netip.Addr
	for _, c := range publicCandidates {
		all = append(all, netip.MustParseAddr(c))
	}
	if _, err := PublicTargets(all[:len(all)-1]); err == nil {
		t.Error("one candidate left was enough")
	}
	if got, err := PublicTargets(all[:len(all)-2]); err != nil || len(got) != 2 {
		t.Errorf("two left: %v, %v", got, err)
	}
}

func TestParseTargets(t *testing.T) {
	if got, err := ParseTargets("9.9.9.9:443 1.0.0.1:443"); err != nil || len(got) != 2 {
		t.Errorf("got %v, %v", got, err)
	}
	for _, bad := range []string{"", "9.9.9.9:443", "9.9.9.9 1.0.0.1", "example.com:443 1.0.0.1:443", "[::1]:443 1.0.0.1:443"} {
		if _, err := ParseTargets(bad); err == nil {
			t.Errorf("ParseTargets(%q) was accepted", bad)
		}
	}
}

// A listed IP address is on the container's loopback, so a connection to it
// works from inside. With it as a target the proof says there is a way out; with
// the launch's targets it does not.
func TestAListedAddressAsATargetIsAFalseAlarmAndThePickAvoidsIt(t *testing.T) {
	f := newFixture(t, http.StatusForbidden, "x")
	onLo := "1.1.1.1:443"
	direct := f.direct(onLo) // 1.1.1.1:443 answers, as it does on a holder's loopback
	p := f.prover(direct, f.via())
	if err := p.Run(context.Background()); err == nil {
		t.Fatal("with the default targets the proof should have been fooled")
	}
	targets, err := PublicTargets([]netip.Addr{netip.MustParseAddr("1.1.1.1")})
	if err != nil {
		t.Fatal(err)
	}
	p.Public = targets
	if err := p.Run(context.Background()); err != nil {
		t.Errorf("with the picked targets: %v", err)
	}
}
