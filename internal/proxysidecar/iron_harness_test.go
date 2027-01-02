package proxysidecar

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
)

// iron is a real iron-proxy process, run from the config that BuildConfig
// writes, with a decision service that the test controls. It is the proof of
// what iron-proxy does, and not what the docs of it say.
type iron struct {
	t        *testing.T
	dir      string
	cmd      *exec.Cmd
	ports    Ports
	inside   string
	dns      *testDNS
	svc      *fakeService
	grpcSrv  *grpc.Server
	sock     string
	pool     *x509.CertPool
	up       upstreamCert
	log      *lockedBuffer
	caPEM    string
	cfgBytes []byte
	exited   chan struct{}
}

type ironOpts struct {
	// names maps the names the tests use to the address iron-proxy finds.
	names map[string]string
	// carved are the addresses taken out of the refused ranges.
	carved  []netip.Addr
	records []rawRecord
	// noService starts iron-proxy with nothing on the decision socket.
	noService bool
	// serve replaces the gRPC server on the decision socket.
	serve func(net.Listener)
	// defaultTimeout leaves the header timeout at iron-proxy's own default.
	defaultTimeout bool
	// swaps are the credentials that iron-proxy swaps, and env the real values, as
	// the sidecar would give them.
	swaps []Swap
	env   []string
	// aws is the key pair that iron-proxy signs AWS requests with, and env holds the real values.
	aws *AWSSign
	// sharedUp is the certificate of an upstream that another iron-proxy trusts.
	sharedUp *upstreamCert
}

var testNames = map[string]string{
	"up.test": "127.0.0.1", "other.test": "127.0.0.1", "private.test": "127.0.0.1",
	"ten.test": "10.0.0.1", "meta.test": "169.254.169.254", "loop.test": "127.0.0.1",
	"v6.test": "127.0.0.1", "pub.test": "127.0.0.1", "z.wild.test": "127.0.0.1", "wild.test": "127.0.0.1", "a.b.wild.test": "127.0.0.1", "registry.local.test": "127.0.0.1",
}

func startIron(t *testing.T, svc *fakeService, o ironOpts) *iron {
	t.Helper()
	bin := ironBinary(t)
	e := &iron{t: t, dir: shortDir(t), svc: svc, log: &lockedBuffer{}, inside: "127.0.0.1", exited: make(chan struct{})}
	names := o.names
	if names == nil {
		names = testNames
	}
	e.dns = startTestDNS(t, names)
	ca, pool := mustTLSCA(t)
	e.pool = pool
	cert := filepath.Join(e.dir, "ca.crt")
	key := filepath.Join(e.dir, "ca.key")
	must(t, os.WriteFile(cert, ca.CertPEM, 0o600))
	e.caPEM = cert
	must(t, os.WriteFile(key, ca.KeyPEM, 0o600))
	if o.sharedUp != nil {
		e.up = *o.sharedUp
	} else {
		e.up = makeUpstreamCert(t, e.dir, "up.test", "other.test", "private.test", "loop.test", "ten.test", "meta.test", "v6.test", "pub.test", "z.wild.test", "wild.test", "a.b.wild.test", "registry.local.test", "localhost")
	}

	e.ports = Ports{
		DNS: freeUDPPort(t), InternalHTTP: freeTCPPort(t), InternalHTTPS: freeTCPPort(t), Metrics: freeTCPPort(t),
		HTTP: 1, HTTPS: 1, Lifeline: 1, RawTCP: 1,
	}
	e.sock = filepath.Join(e.dir, "d.sock")
	cfg := BuildConfig(ConfigParams{
		InsideIP: netip.MustParseAddr(e.inside), Ports: e.ports, CACert: cert, CAKey: key,
		DecisionSocket: e.sock, Records: o.records, Carved: o.carved, UpstreamResolver: e.dns.addr, Swaps: o.swaps, AWS: o.aws,
	})
	if o.defaultTimeout {
		cfg.Proxy.UpstreamResponseHeaderTimeout = "30s"
	}
	var err error
	e.cfgBytes, err = cfg.Marshal()
	must(t, err)
	cfgPath := filepath.Join(e.dir, "iron.json")
	must(t, os.WriteFile(cfgPath, e.cfgBytes, 0o600))

	if !o.noService {
		ln, err := net.Listen("unix", e.sock)
		must(t, err)
		if o.serve != nil {
			go o.serve(ln)
		} else {
			e.grpcSrv = grpc.NewServer(grpc.MaxRecvMsgSize(decisiond.MaxReceiveMessageBytes))
			transformv1.RegisterTransformServiceServer(e.grpcSrv, svc)
			go func() { _ = e.grpcSrv.Serve(ln) }()
		}
		t.Cleanup(func() {
			if e.grpcSrv != nil {
				e.grpcSrv.Stop()
			}
			_ = ln.Close()
		})
	}

	e.cmd = exec.Command(bin, "-config", cfgPath)
	e.cmd.Env = append([]string{"SSL_CERT_FILE=" + e.up.pemFile}, o.env...)
	stderr, err := e.cmd.StderrPipe()
	must(t, err)
	must(t, e.cmd.Start())
	lg := NewLog(e.log, nil)
	go func() {
		FilterIronLog(stderr, lg)
		_ = e.cmd.Wait()
		close(e.exited)
	}()
	t.Cleanup(func() {
		_ = e.cmd.Process.Kill()
		<-e.exited
	})
	deadline := time.Now().Add(10 * time.Second)
	for {
		if c, err := net.DialTimeout("tcp", e.httpsAddr(), 100*time.Millisecond); err == nil {
			_ = c.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("iron-proxy did not start:\n%s", e.log.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	return e
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (e *iron) httpsAddr() string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ports.InternalHTTPS))
}
func (e *iron) httpAddr() string {
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(e.ports.InternalHTTP))
}

// client is an HTTP client that sends everything to iron-proxy's HTTPS
// listener, trusts the proxy's CA, and sets the server name from the URL.
func (e *iron) client(h2 bool) *http.Client { return clientTo(e.httpsAddr(), e.pool, h2) }

func clientTo(addr string, pool *x509.CertPool, h2 bool) *http.Client {
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
		TLSClientConfig:   &tls.Config{RootCAs: pool},
		ForceAttemptHTTP2: h2,
		DisableKeepAlives: true,
	}
	if !h2 {
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second}
}

// plainClient sends everything to iron-proxy's HTTP listener.
func (e *iron) plainClient() *http.Client {
	return &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, e.httpAddr())
		}, DisableKeepAlives: true},
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}
