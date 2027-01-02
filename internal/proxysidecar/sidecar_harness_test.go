package proxysidecar

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// sidecar is the whole proxy sidecar program, in this process, with a real
// iron-proxy as its child, listening on 127.0.0.2.
type sidecar struct {
	t      *testing.T
	p      *Proxy
	dir    string
	sock   string
	ports  Ports
	pool   *x509.CertPool
	up     upstreamCert
	dns    *testDNS
	log    *lockedBuffer
	ca     [2]string
	runErr chan error
	reply  proxywire.LoadReply
	loadEr error
	judge  *fakeJudge
}

const insideIP = "127.0.0.2"

type sidecarOpts struct {
	allow, tcp, deny []string
	// credentials are the names of [network.credentials] and their hosts, and secrets
	// the values that the load document carries.
	credentials map[string][]string
	secrets     []proxywire.SecretValue
	unknown     string
	published   []int
	outside     string
	load        func(*sidecar, *proxywire.LoadRequest)
	opts        func(*Options)
	// noLoad leaves the load to the test.
	noLoad bool
	// noIron is for a test that is refused before iron-proxy would start.
	noIron bool
	// judge is the judge for unknown = "judge". Nil makes one that scores every question 0.1.
	judge *fakeJudge
	// judgeURL, focus and threshold are what the policy says about the judge. startSidecar fills the URL.
	judgeURL, focus string
	// fromFlag is true when the focus was given with --focus.
	fromFlag  bool
	threshold float64
	// judgeKey is the key in the load document.
	judgeKey string
	// maxConns is max_connections in the load document, 0 for none.
	maxConns int
}

func newPolicy(t *testing.T, o sidecarOpts) netpolicy.Policy {
	t.Helper()
	if o.unknown == "" {
		o.unknown = "deny"
	}
	p, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: o.unknown, Allow: o.allow, TCP: o.tcp, Deny: o.deny, Credentials: o.credentials, Focus: o.focus, FocusFromFlag: o.fromFlag, JudgeURL: o.judgeURL, JudgeThreshold: o.threshold})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func startSidecar(t *testing.T, o sidecarOpts) *sidecar {
	t.Helper()
	bin := "/nonexistent/iron-proxy"
	if !o.noIron {
		bin = ironBinary(t)
	}
	s := &sidecar{t: t, dir: shortDir(t), log: &lockedBuffer{}, runErr: make(chan error, 1)}
	if o.unknown == "judge" {
		if o.judge == nil {
			o.judge = newFakeJudge(t, nil)
		}
		s.judge = o.judge
		o.judgeURL = o.judge.srv.URL
		if o.focus == "" {
			o.focus = "Triage and refine tickets."
		}
	}
	s.dns = startTestDNS(t, testNames)
	ca, pool := mustTLSCA(t)
	s.pool = pool
	s.up = makeUpstreamCert(t, s.dir, "up.test", "other.test", "private.test", "loop.test", "ten.test", "meta.test", "pub.test", "z.wild.test", "wild.test", "a.b.wild.test", "registry.local.test", "localhost")
	s.ports = Ports{
		DNS: freeUDPPort(t), HTTP: freeTCPPort(t), HTTPS: freeTCPPort(t), Lifeline: freeTCPPort(t), RawTCP: freeTCPPort(t),
		Metrics: freeTCPPort(t), InternalHTTP: freeTCPPort(t), InternalHTTPS: freeTCPPort(t),
	}
	opts := Options{
		IronProxy: bin, RunDir: filepath.Join(s.dir, "run"), Ports: s.ports, Log: s.log,
		ChildEnv: []string{"SSL_CERT_FILE=" + s.up.pemFile}, UpstreamResolver: s.dns.addr, Lookup: s.dns.lookup,
		LoadWait: 20 * time.Second, LifelineWait: 20 * time.Second,
		WatchEvery: 200 * time.Millisecond, WatchTimeout: time.Second,
	}
	if o.opts != nil {
		o.opts(&opts)
	}
	s.p = New(opts)
	s.sock = filepath.Join(s.dir, "ctl.sock")
	ln, err := ctlsock.Listen(s.sock)
	must(t, err)
	go func() { s.runErr <- s.p.Run(context.Background(), ln) }()
	t.Cleanup(func() {
		s.p.Close()
		select {
		case err := <-s.runErr:
			_ = err
		case <-time.After(5 * time.Second):
		}
	})

	pol := newPolicy(t, o)
	pj, err := pol.Marshal()
	must(t, err)
	req := proxywire.LoadRequest{
		Kind: proxywire.KindLoad, Version: proxywire.Version, Project: "triage", Policy: pj,
		InsideIP: insideIP, OutsideIP: o.outside, Ports: o.published, CACert: string(ca.CertPEM), CAKey: string(ca.KeyPEM),
		Secrets: o.secrets, JudgeKey: []byte(o.judgeKey), MaxConnections: o.maxConns,
	}
	if o.load != nil {
		o.load(s, &req)
	}
	s.ca = [2]string{string(ca.CertPEM), string(ca.KeyPEM)}
	if !o.noLoad {
		s.reply, s.loadEr = s.send(req)
	}
	return s
}

func (s *sidecar) send(doc any) (proxywire.LoadReply, error) {
	b, err := json.Marshal(doc)
	must(s.t, err)
	var out strings.Builder
	if err := ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(b)), &out); err != nil {
		return proxywire.LoadReply{}, err
	}
	var r proxywire.LoadReply
	_ = json.Unmarshal([]byte(out.String()), &r)
	return r, nil
}

func (s *sidecar) mustLoad() {
	s.t.Helper()
	if s.loadEr != nil {
		s.t.Fatalf("load failed: %v\nlog:\n%s", s.loadEr, s.log.String())
	}
}

func (s *sidecar) reload(pol netpolicy.Policy) (proxywire.ReloadReply, error) {
	pj, _ := pol.Marshal()
	b, _ := json.Marshal(proxywire.ReloadRequest{Kind: proxywire.KindReload, Version: proxywire.Version, Policy: pj})
	var out strings.Builder
	if err := ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(b)), &out); err != nil {
		return proxywire.ReloadReply{}, err
	}
	var r proxywire.ReloadReply
	_ = json.Unmarshal([]byte(out.String()), &r)
	return r, nil
}

// client sends everything to the address of a front, with the proxy's CA.
func (s *sidecar) client(name string, h2 bool) *http.Client {
	return clientTo(s.p.Addr(name).String(), s.pool, h2)
}

// holdLifeline connects to the lifeline from the given local address, as the
// agent container does.
func (s *sidecar) holdLifeline(from string) net.Conn {
	s.t.Helper()
	d := net.Dialer{}
	if from != "" {
		d.LocalAddr = &net.TCPAddr{IP: net.ParseIP(from)}
	}
	c, err := d.Dial("tcp", s.p.Addr("lifeline").String())
	must(s.t, err)
	s.t.Cleanup(func() { _ = c.Close() })
	return c
}

// policy is newPolicy with the judge that this sidecar was loaded with, for a reload.
func (s *sidecar) policy(o sidecarOpts) netpolicy.Policy {
	s.t.Helper()
	if o.unknown == "judge" && s.judge != nil {
		o.judgeURL = s.judge.srv.URL
		if o.focus == "" {
			o.focus = "Triage and refine tickets."
		}
	}
	return newPolicy(s.t, o)
}
