package proxysidecar

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
	"github.com/skwashd/ccodolo/internal/netca"
)

// The tests that run the real iron-proxy are gated on the variable below, which
// names the binary. Without it they say NOT RUN and skip, so `quick` stays fast
// and never claims a pass it did not earn. scripts/verify.sh proxy runs them.
const ironEnv = "CCODOLO_TEST_IRON_PROXY"

func ironBinary(t *testing.T) string {
	t.Helper()
	p := os.Getenv(ironEnv)
	if p == "" {
		t.Skipf("NOT RUN: set %s to the path of the pinned iron-proxy binary", ironEnv)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("%s is set to %s, which cannot be read: %v", ironEnv, p, err)
	}
	return p
}

// slow reports whether to run the tests that take a minute.
func slowTests(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("NOT RUN: slow test, skipped with -short")
	}
}

// shortDir is a directory with a short path, because a Unix socket path is
// limited to about 100 bytes.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ccp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
}

// nextPort hands out ports below the range that the system uses for the source
// of outgoing connections, which is where a port that was free a moment ago
// gets taken by a client socket. Each is checked on both loopback addresses that
// the tests use.
var nextPort atomic.Int64

// requireLoopbackAddresses skips a test on a machine that has only 127.0.0.1. Linux
// answers on all of 127.0.0.0/8. macOS does not, until a person adds the addresses
// with `sudo ifconfig lo0 alias 127.0.0.2` and the same for 127.0.0.3.
func requireLoopbackAddresses(t *testing.T) {
	t.Helper()
	for _, a := range []string{"127.0.0.2", "127.0.0.3"} {
		ln, err := net.Listen("tcp", net.JoinHostPort(a, "0"))
		if err != nil {
			t.Skipf("NOT RUN: this machine cannot listen on %s (%v). On macOS, add it with: sudo ifconfig lo0 alias %s", a, err, a)
		}
		_ = ln.Close()
	}
}

func init() { nextPort.Store(int64(12000 + os.Getpid()%9000)) }

func freeTCPPort(t *testing.T) int {
	t.Helper()
	requireLoopbackAddresses(t)
	for i := 0; i < 1000; i++ {
		p := int(nextPort.Add(1))
		if p > 30000 {
			nextPort.Store(12000)
			continue
		}
		var lns []net.Listener
		ok := true
		for _, a := range []string{"127.0.0.1", "127.0.0.2", "127.0.0.3"} {
			ln, err := net.Listen("tcp", net.JoinHostPort(a, strconv.Itoa(p)))
			if err != nil {
				ok = false
				break
			}
			lns = append(lns, ln)
		}
		for _, ln := range lns {
			_ = ln.Close()
		}
		if ok {
			return p
		}
	}
	t.Fatal("no free port")
	return 0
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	requireLoopbackAddresses(t)
	for i := 0; i < 1000; i++ {
		p := int(nextPort.Add(1))
		pc, err := net.ListenPacket("udp", net.JoinHostPort("127.0.0.2", strconv.Itoa(p)))
		if err == nil {
			_ = pc.Close()
			return p
		}
	}
	t.Fatal("no free port")
	return 0
}

// seq orders events across the test client, the decision service and the
// upstream: a decision comes before the upstream sees the request when its
// number is the lower.
var seq atomic.Int64

// lockedBuffer is a bytes.Buffer that can be written from many goroutines.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// testDNS answers A queries from a table, over UDP. iron-proxy uses it for the
// names it connects to, so a test can give a name an address on loopback or
// in a private range.
type testDNS struct {
	addr    string
	mu      sync.Mutex
	names   map[string]string
	queries int
	pc      net.PacketConn
}

func startTestDNS(t *testing.T, names map[string]string) *testDNS {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	d := &testDNS{addr: pc.LocalAddr().String(), names: names, pc: pc}
	t.Cleanup(func() { _ = pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			resp := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: m.ID, Response: true, Authoritative: true, RecursionDesired: m.RecursionDesired},
				Questions: m.Questions,
			}
			name := strings.TrimSuffix(strings.ToLower(q.Name.String()), ".")
			d.mu.Lock()
			d.queries++
			ip, ok := d.names[name]
			d.mu.Unlock()
			if ok && q.Type == dnsmessage.TypeA {
				var a [4]byte
				copy(a[:], net.ParseIP(ip).To4())
				resp.Answers = append(resp.Answers, dnsmessage.Resource{
					Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 1},
					Body:   &dnsmessage.AResource{A: a},
				})
			} else if !ok {
				resp.RCode = dnsmessage.RCodeNameError
			}
			out, err := resp.Pack()
			if err == nil {
				_, _ = pc.WriteTo(out, from)
			}
		}
	}()
	return d
}

func (d *testDNS) lookup(_ context.Context, host string) ([]netipAddr, error) {
	d.mu.Lock()
	ip, ok := d.names[strings.ToLower(host)]
	d.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("no such host %s", host)
	}
	return []netipAddr{mustAddr(ip)}, nil
}

// upstreamCert makes a certificate for the names that the tests use.
type upstreamCert struct {
	cert    tls.Certificate
	pemFile string
}

func makeUpstreamCert(t *testing.T, dir string, names ...string) upstreamCert {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "test upstream"},
		DNSNames:     names,
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		IsCA:         true, BasicConstraintsValid: true,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "upstream.pem")
	if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return upstreamCert{cert: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pemFile: p}
}

// hit is one request that reached a test upstream.
type hit struct {
	id    string
	seq   int64
	proto string
	host  string
	path  string
	tls   bool
	body  int64
	// header and query are what the server received.
	header http.Header
	query  string
}

type upstream struct {
	srv  *httptest.Server
	port int
	mu   sync.Mutex
	hits []hit
}

func (u *upstream) record(r *http.Request, n int64) {
	u.mu.Lock()
	u.hits = append(u.hits, hit{id: r.Header.Get("X-Test-Id"), seq: seq.Add(1), proto: r.Proto, host: r.Host, path: r.URL.Path, tls: r.TLS != nil, body: n, header: r.Header.Clone(), query: r.URL.RawQuery})
	u.mu.Unlock()
}

func (u *upstream) all() []hit {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]hit(nil), u.hits...)
}

func (u *upstream) count() int { return len(u.all()) }

func (u *upstream) byID(id string) (hit, bool) {
	for _, h := range u.all() {
		if h.id == id {
			return h, true
		}
	}
	return hit{}, false
}

// startUpstream runs a TLS server with HTTP/2 on loopback. handler may be nil
// for an echo of the method and path. Every request is recorded first.
func startUpstream(t *testing.T, cert upstreamCert, handler http.HandlerFunc) *upstream {
	t.Helper()
	u := &upstream{}
	u.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Count the body as it arrives, but do not keep it.
		var n int64
		if handler == nil || r.Method == http.MethodPost || r.Method == http.MethodPut {
			if r.Body != nil && handler == nil {
				n, _ = copyCount(r.Body)
			}
		}
		u.record(r, n)
		if handler != nil {
			handler(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = fmt.Fprintf(w, "upstream %s %s %s", r.Method, r.URL.Path, r.Proto)
	}))
	u.srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert.cert}, NextProtos: []string{"h2", "http/1.1"}}
	u.srv.EnableHTTP2 = true
	u.srv.StartTLS()
	t.Cleanup(u.srv.Close)
	u.port = u.srv.Listener.Addr().(*net.TCPAddr).Port
	return u
}

func copyCount(r interface{ Read([]byte) (int, error) }) (int64, error) {
	var n int64
	buf := make([]byte, 64<<10)
	for {
		m, err := r.Read(buf)
		n += int64(m)
		if err != nil {
			return n, nil
		}
	}
}

// fakeService is a decision service that a test controls, in place of the real
// one. It records each call.
type fakeService struct {
	transformv1.UnimplementedTransformServiceServer
	mu    sync.Mutex
	calls []fakeCall
	// responseHeaders are the headers of the request that iron-proxy sends with each
	// response, which is the request as it is after the other transforms.
	responseHeaders []map[string][]string
	decide          func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error)
}

type fakeCall struct {
	seq     int64
	method  string
	url     string
	host    string
	sni     string
	target  string
	id      string
	body    int
	headers map[string][]string
}

func (f *fakeService) TransformRequest(ctx context.Context, in *transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
	r := in.GetRequest()
	id := ""
	if h := r.GetHeaders()["X-Test-Id"]; h != nil && len(h.Values) > 0 {
		id = h.Values[0]
	}
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{seq: seq.Add(1), method: r.GetMethod(), url: r.GetUrl(), host: r.GetHost(), sni: in.GetContext().GetSni(), target: in.GetContext().GetTunnel().GetTarget(), id: id, body: len(r.GetBody()), headers: headerMap(r)})
	f.mu.Unlock()
	return f.decide(in)
}

func (f *fakeService) TransformResponse(_ context.Context, in *transformv1.TransformResponseRequest) (*transformv1.TransformResponseResponse, error) {
	f.mu.Lock()
	f.responseHeaders = append(f.responseHeaders, headerMap(in.GetRequest()))
	f.mu.Unlock()
	return &transformv1.TransformResponseResponse{Action: transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE}, nil
}

func (f *fakeService) all() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakeService) byID(id string) (fakeCall, bool) {
	for _, c := range f.all() {
		if c.id == id {
			return c, true
		}
	}
	return fakeCall{}, false
}

var (
	allowAll = func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
		return &transformv1.TransformRequestResponse{Action: transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE}, nil
	}
	refuseAll = func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
		return &transformv1.TransformRequestResponse{
			Action: transformv1.TransformAction_TRANSFORM_ACTION_REJECT,
			Response: &transformv1.HttpResponse{StatusCode: 403, Body: []byte("refused by the test\n"),
				Headers: map[string]*transformv1.HeaderValues{"X-Ccodolo-Denied": {Values: []string{"test"}}}},
		}, nil
	}
)

func mustTLSCA(t *testing.T) (*netca.CA, *x509.CertPool) {
	t.Helper()
	ca, err := netca.Generate(time.Now())
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca.CertPEM) {
		t.Fatal("bad CA pem")
	}
	return ca, pool
}

// headerMap is the headers of a request message, as a plain map.
func headerMap(r *transformv1.HttpRequest) map[string][]string {
	out := map[string][]string{}
	for k, v := range r.GetHeaders() {
		out[k] = append([]string(nil), v.GetValues()...)
	}
	return out
}
