package proxysidecar

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
	"google.golang.org/grpc"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
	"github.com/skwashd/ccodolo/internal/ironpin"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// The sidecar with its real iron-proxy and the real decision service: an
// allowed request, a refused one, the same port, the log and the secrets.
func TestSidecar_AllowRefuseAndTheLog(t *testing.T) {
	up := (*upstream)(nil)
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"private.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	base := "https://private.test:" + strconv.Itoa(up.port)

	// An allowed request goes through, on the port it named.
	c := s.client("https:"+strconv.Itoa(up.port), false)
	resp, body, err := get(t, c, base+"/ok/secret-path?token=SECRETQUERY", "allowed")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v\n%s", err, resp, s.log.String())
	}
	if h, ok := up.byID("allowed"); !ok || h.host != "private.test:"+strconv.Itoa(up.port) {
		t.Errorf("the server saw %+v (%q)", h, body)
	}

	// A refused one gets the reason, and the server never sees it.
	resp, body, err = get(t, c, "https://up.test:"+strconv.Itoa(up.port)+"/x", "refused")
	if err != nil || resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "not_allowed" {
		t.Fatalf("%v %v", err, resp)
	}
	if !strings.Contains(body, "up.test") || !strings.Contains(body, "ccodolo net allow --project triage up.test:"+strconv.Itoa(up.port)) {
		t.Errorf("the refusal text is %q", body)
	}
	if _, ok := up.byID("refused"); ok {
		t.Error("the server saw a refused request")
	}

	// The log holds the host, the code and the time. The host is in allow, so its
	// path is there, with the names of the query and none of its values. The host
	// that is not in allow has no path at all.
	log := s.log.String()
	for _, secret := range []string{"SECRETQUERY", `"path":"/x"`} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, `"path":"/ok/secret-path?token="`) {
		t.Errorf("the log lacks the path of the allowed host, with the query value dropped:\n%s", log)
	}
	for _, want := range []string{`"kind":"decision"`, `"code":"allowed"`, `"code":"not_allowed"`, `"host":"private.test"`, `"port":` + strconv.Itoa(up.port)} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s:\n%s", want, log)
		}
	}
	// Every line is JSON.
	for _, l := range strings.Split(strings.TrimSpace(log), "\n") {
		var m map[string]any
		if err := jsonUnmarshal(l, &m); err != nil {
			t.Errorf("not JSON: %s", l)
		}
	}
}

func startSidecarWithUpstream(t *testing.T, up **upstream, mk func(port int) sidecarOpts, h http.HandlerFunc) *sidecar {
	t.Helper()
	bin := ironBinary(t)
	_ = bin
	// The upstream needs the certificate that the sidecar's iron-proxy trusts,
	// and the sidecar needs the upstream's port in its policy. Make the
	// certificate first by starting the upstream with a throwaway sidecar
	// directory, which the sidecar then reuses.
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, "up.test", "other.test", "private.test", "loop.test", "ten.test", "meta.test", "pub.test", "z.wild.test", "registry.local.test", "localhost")
	u := startUpstream(t, cert, h)
	*up = u
	o := mk(u.port)
	prev := o.opts
	o.opts = func(op *Options) {
		op.ChildEnv = []string{"SSL_CERT_FILE=" + cert.pemFile}
		if prev != nil {
			prev(op)
		}
	}
	s := startSidecar(t, o)
	return s
}

func jsonUnmarshal(s string, v any) error { return json.Unmarshal([]byte(s), v) }

// The private host that the user listed with its port is reached. Another name for
// the same address is not.
func TestSidecar_PrivateHostAndAnotherNameForIt(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		// private.test is listed with its port, and resolves to 127.0.0.1.
		// *.wild.test is a wildcard with the port: z.wild.test also resolves to
		// 127.0.0.1, and the policy lets it through.
		return sidecarOpts{allow: []string{"private.test:" + p, "*.wild.test:" + p}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)

	if len(s.reply.PrivateHosts) != 1 || s.reply.PrivateHosts[0] != "private.test:"+p {
		t.Errorf("private hosts: %v", s.reply.PrivateHosts)
	}
	resp, body, err := get(t, c, "https://private.test:"+p+"/", "private")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the private host, listed with its port, was not reached: %v %v %q\n%s", err, resp, body, s.log.String())
	}
	resp, body, err = get(t, c, "https://z.wild.test:"+p+"/", "another")
	if err != nil || resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "private_address" {
		t.Fatalf("another name for the same address was not refused: %v %v %q", err, resp, body)
	}
	if _, ok := up.byID("another"); ok {
		t.Error("the server saw the request under another name")
	}
	// Other private ranges stay out of reach: iron-proxy refuses them itself.
	if strings.Contains(string(s.readConfig()), `"10.0.0.0/8"`) == false {
		t.Error("10.0.0.0/8 is not in the refused list")
	}
}

func (s *sidecar) readConfig() []byte {
	b, err := os.ReadFile(filepath.Join(s.dir, "run", "iron-proxy.json"))
	must(s.t, err)
	return b
}

// A name that resolves to an address in a refused range, with no exception.
func TestSidecar_NoPrivateHostMeansNothingIsCarved(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"loop.test:" + strconv.Itoa(port)}}
	}, nil)
	// loop.test resolves to 127.0.0.1 and has its port, so it is carved: the
	// same as private.test above. Without the port, it is not.
	s.mustLoad()
	if len(s.reply.PrivateHosts) != 1 {
		t.Fatalf("%v", s.reply.PrivateHosts)
	}
	var up2 *upstream
	s2 := startSidecarWithUpstream(t, &up2, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"loop.test"}, unknown: "deny"}
	}, nil)
	s2.mustLoad()
	if len(s2.reply.PrivateHosts) != 0 || len(s2.reply.Warnings) == 0 || !strings.Contains(s2.reply.Warnings[0], "loop.test:443") {
		t.Errorf("a private name with no port: hosts %v, warnings %v", s2.reply.PrivateHosts, s2.reply.Warnings)
	}
	if strings.Contains(string(s2.readConfig()), `"127.0.0.0/8"`) == false {
		t.Error("nothing is carved out, so 127.0.0.0/8 must be in the list whole")
	}
}

// Raw TCP through the forwarder, the proxy's table and two receivers.
func TestSidecar_RawTCPByNumber(t *testing.T) {
	r1 := tagged(t, "127.0.5.1:0", "primary")
	r2 := tagged(t, "127.0.5.2:0", "replica")
	dial := func(ctx context.Context, address string) (net.Conn, error) {
		var d net.Dialer
		switch address {
		case "10.20.0.15:5432":
			return d.DialContext(ctx, "tcp", r1.Addr().String())
		case "10.9.9.9:5432":
			return d.DialContext(ctx, "tcp", r2.Addr().String())
		}
		return nil, fmt.Errorf("no route to %s", address)
	}
	s := startSidecar(t, sidecarOpts{
		allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))},
		tcp:   []string{"10.20.0.15:5432", "replica.db.example.com:5432"},
		opts: func(o *Options) {
			o.RawDial = dial
			o.RawLookup = func(_ context.Context, host string) ([]netipAddr, error) {
				if host == "replica.db.example.com" {
					return []netipAddr{mustAddr("10.9.9.9")}, nil
				}
				return nil, fmt.Errorf("no such host")
			}
		},
	})
	s.mustLoad()
	s.holdLifeline("")
	pol := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}, tcp: []string{"10.20.0.15:5432", "replica.db.example.com:5432"}})
	layout, err := rawtcp.LayoutOf(proxywire.TCPEntries(&pol))
	must(t, err)

	// The forwarder listens where the layout says. The test cannot add 10.20.0.15
	// to a loopback interface, so it listens on loopback addresses with the same numbers.
	port := freeTCPPort(t)
	fw := &rawtcp.Forwarder{Proxy: s.p.Addr("tcp").String(), Binds: []rawtcp.Bind{
		{Listen: "127.0.1.1:" + strconv.Itoa(port), Number: layout.Binds[0].Number},
		{Listen: "127.0.1.2:" + strconv.Itoa(port), Number: layout.Binds[1].Number},
		{Listen: "127.0.1.3:" + strconv.Itoa(port), Number: 3}, // no such entry
	}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = fw.Run(ctx) }()
	time.Sleep(150 * time.Millisecond)
	for addr, want := range map[string]string{"127.0.1.1": "primary", "127.0.1.2": "replica", "127.0.1.3": ""} {
		c, err := net.DialTimeout("tcp", addr+":"+strconv.Itoa(port), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
		b, _ := io.ReadAll(io.LimitReader(c, 64))
		_ = c.Close()
		if got := strings.TrimSpace(string(b)); got != want {
			t.Errorf("%s reached %q, want %q", addr, got, want)
		}
	}
	// The log holds the host, the bytes and the time.
	time.Sleep(100 * time.Millisecond)
	log := s.log.String()
	if !strings.Contains(log, `"kind":"tcp"`) || !strings.Contains(log, `"host":"10.20.0.15"`) || !strings.Contains(log, `"bytes_received"`) {
		t.Errorf("the log of a tcp connection:\n%s", log)
	}
	// A DNS answer for a tcp name is its loopback address.
	if got := dnsA(t, net.JoinHostPort(insideIP, strconv.Itoa(s.ports.DNS)), "replica.db.example.com."); got != [4]byte{127, 0, 1, 1} {
		t.Errorf("replica.db.example.com answered %v", got)
	}
}

func tagged(t *testing.T, address, tag string) net.Listener {
	t.Helper()
	ln, err := net.Listen("tcp", address)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_, _ = c.Write([]byte(tag + "\n"))
			_ = c.Close()
		}
	}()
	return ln
}

func dnsA(t *testing.T, server, name string) [4]byte {
	t.Helper()
	msg := dnsmessage.Message{Header: dnsmessage.Header{ID: 3, RecursionDesired: true},
		Questions: []dnsmessage.Question{{Name: dnsmessage.MustNewName(name), Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET}}}
	b, _ := msg.Pack()
	c, err := net.Dial("udp", server)
	must(t, err)
	defer func() { _ = c.Close() }()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	_, _ = c.Write(b)
	buf := make([]byte, 1500)
	n, err := c.Read(buf)
	must(t, err)
	var out dnsmessage.Message
	must(t, out.Unpack(buf[:n]))
	if len(out.Answers) != 1 {
		t.Fatalf("%s: %d answers", name, len(out.Answers))
	}
	return out.Answers[0].Body.(*dnsmessage.AResource).A
}

// A published port goes to the agent's address, which is where the lifeline came from.
func TestSidecar_PublishedPortGoesToTheAgent(t *testing.T) {
	agent := tagged(t, "127.0.0.9:0", "agent-here")
	port := agent.Addr().(*net.TCPAddr).Port
	s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}, published: []int{port}, outside: "127.0.0.3"})
	s.mustLoad()
	pub := s.p.Addr("publish:" + strconv.Itoa(port)).String()
	if !strings.HasPrefix(pub, "127.0.0.3:") {
		t.Errorf("the published port is on %s, not the outside address", pub)
	}
	// Before the lifeline there is no agent address, so nothing is passed on.
	c, err := net.Dial("tcp", pub)
	must(t, err)
	_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
	if b, _ := io.ReadAll(c); len(b) != 0 {
		t.Errorf("a connection before the lifeline got %q", b)
	}
	_ = c.Close()
	// The lifeline comes from 127.0.0.9, where the agent's server is.
	s.holdLifeline("127.0.0.9")
	c, err = net.Dial("tcp", pub)
	must(t, err)
	_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
	b, _ := io.ReadAll(c)
	_ = c.Close()
	if strings.TrimSpace(string(b)) != "agent-here" {
		t.Errorf("the published port reached %q", b)
	}
	// It is not listening on the inside address.
	if c, err := net.DialTimeout("tcp", net.JoinHostPort(insideIP, strconv.Itoa(port)), time.Second); err == nil {
		_ = c.Close()
		t.Error("the published port is also open on the inside address")
	}
}

func TestSidecar_LoadRefusals(t *testing.T) {
	cases := map[string]func(*sidecarOpts){
		"a published port that the proxy uses": func(o *sidecarOpts) {
			o.load = func(s *sidecar, r *proxywire.LoadRequest) { r.Ports = []int{s.ports.HTTPS} }
		},
		"a published port of 0":      func(o *sidecarOpts) { o.published = []int{0} },
		"a published port twice":     func(o *sidecarOpts) { o.published = []int{20001, 20001} },
		"a name in allow and in tcp": func(o *sidecarOpts) { o.allow, o.tcp = []string{"db.example.com"}, []string{"db.example.com:5432"} },
		"a version that is not ours": func(o *sidecarOpts) { o.load = func(_ *sidecar, r *proxywire.LoadRequest) { r.Version = 9 } },
		"a reload document as the first": func(o *sidecarOpts) {
			o.load = func(_ *sidecar, r *proxywire.LoadRequest) { r.Kind = proxywire.KindReload }
		},
		"an inside address that is not IPv4": func(o *sidecarOpts) { o.load = func(_ *sidecar, r *proxywire.LoadRequest) { r.InsideIP = "::1" } },
		"a CA with no key":                   func(o *sidecarOpts) { o.load = func(_ *sidecar, r *proxywire.LoadRequest) { r.CAKey = "" } },
		"a CA key that does not match": func(o *sidecarOpts) {
			o.load = func(_ *sidecar, r *proxywire.LoadRequest) {
				other, _ := mustTLSCA(t)
				r.CAKey = string(other.KeyPEM)
			}
		},
		"a policy that is not one": func(o *sidecarOpts) {
			o.load = func(_ *sidecar, r *proxywire.LoadRequest) { r.Policy = []byte(`{"version":9}`) }
		},
	}
	for name, mod := range cases {
		t.Run(name, func(t *testing.T) {
			o := sidecarOpts{allow: []string{"up.test"}, noIron: true}
			mod(&o)
			s := startSidecar(t, o)
			if s.loadEr == nil {
				t.Fatal("the load was accepted")
			}
			// A refused load stops the sidecar, and nothing of the key is in what it said.
			select {
			case <-s.p.Done():
			case <-time.After(5 * time.Second):
				t.Error("a refused load left the sidecar running")
			}
			for _, secret := range []string{"PRIVATE KEY", strings.TrimSpace(strings.Split(s.ca[1], "\n")[1])} {
				if strings.Contains(s.loadEr.Error(), secret) || strings.Contains(s.log.String(), secret) {
					t.Errorf("the error or the log holds part of the key")
				}
			}
			t.Logf("refused: %v", s.loadEr)
		})
	}
}

// Nothing secret is in argv, in the environment, in a file that is left, or in the
// config. The key is in iron-proxy's memory.
func TestSidecar_NoSecretLeftBehind(t *testing.T) {
	s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
	s.mustLoad()
	key := strings.TrimSpace(strings.Split(s.ca[1], "\n")[1])
	pid := s.p.cmd.Process.Pid
	cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	environ, _ := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if len(cmdline) == 0 {
		t.Skip("/proc is not available")
	}
	if strings.Contains(string(cmdline), key) || strings.Contains(string(environ), key) {
		t.Error("the key is in argv or the environment of iron-proxy")
	}
	if got := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00"); len(got) != 3 || got[1] != "-config" {
		t.Errorf("iron-proxy was run with %q", got)
	}
	if env := strings.Split(strings.TrimRight(string(environ), "\x00"), "\x00"); len(env) != 1 || !strings.HasPrefix(env[0], "SSL_CERT_FILE=") {
		t.Errorf("iron-proxy has the environment %q", env)
	}
	if string(s.readConfig()) == "" || strings.Contains(string(s.readConfig()), key) {
		t.Error("the config holds the key")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "run", "ca.key")); err == nil {
		t.Error("the CA key is still in a file after iron-proxy started")
	}
	entries, _ := os.ReadDir(filepath.Join(s.dir, "run"))
	for _, e := range entries {
		b, _ := os.ReadFile(filepath.Join(s.dir, "run", e.Name()))
		if strings.Contains(string(b), key) {
			t.Errorf("%s holds the key", e.Name())
		}
		fi, _ := e.Info()
		if fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", e.Name(), fi.Mode().Perm())
		}
	}
	if fi, _ := os.Stat(filepath.Join(s.dir, "run")); fi.Mode().Perm() != 0o700 {
		t.Errorf("the run directory has mode %v", fi.Mode().Perm())
	}
	// The listeners: ours on the inside address, iron-proxy's on loopback, and
	// nothing on every address.
	for _, l := range listenersOf(t, os.Getpid()) {
		if strings.Contains(l, "0.0.0.0:") || strings.Contains(l, "[00000000000000000000000000000000]") {
			// The test's own other listeners (the DNS stub, the upstream) are not
			// the sidecar's, so only the sidecar's ports are checked.
			for _, port := range []int{s.ports.HTTP, s.ports.HTTPS, s.ports.Lifeline, s.ports.RawTCP, s.ports.DNS, s.ports.Metrics, s.ports.InternalHTTP, s.ports.InternalHTTPS} {
				if strings.HasSuffix(l, ":"+strconv.Itoa(port)) {
					t.Errorf("%s listens on every address", l)
				}
			}
		}
	}
}

// A reload swaps the policy, and a change that needs a new listener is refused.
func TestSidecar_Reload(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"private.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	if resp, _, err := get(t, c, "https://other.test:"+p+"/", "before"); err != nil || resp.StatusCode != 403 {
		t.Fatalf("%v %v", err, resp)
	}
	// Allow another name with the same port, and deny the first.
	next := newPolicy(t, sidecarOpts{allow: []string{"private.test:" + p, "other.test:" + p}, deny: []string{"private.test"}})
	if _, err := s.reload(next); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if resp, _, err := get(t, c, "https://other.test:"+p+"/", "after"); err != nil || resp.StatusCode != 200 {
		t.Errorf("after the reload other.test was not allowed: %v %v", err, resp)
	}
	if resp, _, _ := get(t, c, "https://private.test:"+p+"/", "denied"); resp == nil || resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "denied" {
		t.Errorf("the denied host got %v", resp)
	}
	// What it may not do.
	for name, pol := range map[string]sidecarOpts{
		"a change to tcp":             {allow: []string{"private.test:" + p}, tcp: []string{"10.1.1.1:5432"}},
		"a port that has no listener": {allow: []string{"private.test:" + p, "x.example.com:9999"}},
	} {
		if _, err := s.reload(newPolicy(t, pol)); err == nil {
			t.Errorf("%s was accepted by a reload", name)
		} else {
			t.Logf("%s: %v", name, err)
		}
	}
	// A failed reload keeps the policy that was there.
	if resp, _, err := get(t, c, "https://other.test:"+p+"/", "kept"); err != nil || resp.StatusCode != 200 {
		t.Errorf("the policy was lost after a refused reload: %v %v", err, resp)
	}
	select {
	case <-s.p.Done():
		t.Fatal("a refused reload stopped the proxy")
	default:
	}
}

// The sidecar stops when the lifeline closes, when none arrives, when
// iron-proxy stops, and when settings never come.
func TestSidecar_Stops(t *testing.T) {
	t.Run("the lifeline closes", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		c := s.holdLifeline("")
		time.Sleep(100 * time.Millisecond)
		select {
		case <-s.p.Done():
			t.Fatal("stopped with the lifeline held")
		default:
		}
		_ = c.Close()
		select {
		case <-s.p.Done():
			if s.p.Err() != nil {
				t.Errorf("a closed lifeline is a clean stop, got %v", s.p.Err())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("did not stop when the lifeline closed")
		}
	})
	t.Run("no lifeline arrives", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}, opts: func(o *Options) { o.LifelineWait = 300 * time.Millisecond }})
		s.mustLoad()
		select {
		case <-s.p.Done():
			if s.p.Err() == nil || !strings.Contains(s.p.Err().Error(), "no lifeline") {
				t.Errorf("err %v", s.p.Err())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("did not stop")
		}
	})
	t.Run("iron-proxy stops", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		_ = s.p.cmd.Process.Kill()
		select {
		case <-s.p.Done():
			if s.p.Err() == nil || !strings.Contains(s.p.Err().Error(), "iron-proxy stopped") {
				t.Errorf("err %v", s.p.Err())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("the sidecar kept running without iron-proxy")
		}
		// And its listeners are gone.
		if c, err := net.DialTimeout("tcp", s.p.Addr("https").String(), time.Second); err == nil {
			_ = c.Close()
			t.Error("the HTTPS listener still accepts")
		}
	})
	t.Run("no settings arrive", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{noLoad: true, opts: func(o *Options) { o.LoadWait = 300 * time.Millisecond }})
		select {
		case <-s.p.Done():
			if s.p.Err() == nil || !strings.Contains(s.p.Err().Error(), "no settings") {
				t.Errorf("err %v", s.p.Err())
			}
		case <-time.After(5 * time.Second):
			t.Fatal("did not stop")
		}
	})
	t.Run("a second load", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		// A document of the load kind after the first goes to reload, which refuses it by kind.
		if _, err := s.send(proxywire.LoadRequest{Kind: proxywire.KindLoad, Version: proxywire.Version}); err == nil {
			t.Error("a second load was accepted")
		}
	})
}

// The watchdog: a request that must be refused goes through iron-proxy every
// WatchEvery, and three failures stop the sidecar.
func TestSidecar_Watchdog(t *testing.T) {
	t.Run("a healthy path keeps running", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		time.Sleep(1500 * time.Millisecond) // seven probes
		select {
		case <-s.p.Done():
			t.Fatalf("stopped on a healthy path: %v\n%s", s.p.Err(), s.log.String())
		default:
		}
		// The probes were refused as they must be, and none is in the log: as
		// refusals they would bury the agent's in net status and the dashboard.
		if n := s.p.probed.Load(); n < 3 {
			t.Errorf("only %d probes were refused", n)
		}
		s.p.log.Close()
		for _, raw := range strings.Split(s.log.String(), "\n") {
			if l, ok := logline.Parse([]byte(raw)); ok && l.Host == ProbeHost {
				t.Errorf("a probe of the watchdog is in the log: %s", raw)
			}
		}
	})
	t.Run("the service dies", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		start := time.Now()
		s.p.srv.Stop() // the service is killed: its connections close, and nothing listens
		waitStop(t, s, start, "the decision path failed")
	})
	t.Run("the service hangs", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		sock := filepath.Join(s.dir, "run", "decision.sock")
		s.p.srv.Stop()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		hang := &fakeService{decide: func(*transformv1.TransformRequestRequest) (*transformv1.TransformRequestResponse, error) {
			<-release
			return nil, io.EOF
		}}
		_ = os.Remove(sock)
		ln, err := net.Listen("unix", sock)
		must(t, err)
		g := grpc.NewServer(grpc.MaxRecvMsgSize(decisiond.MaxReceiveMessageBytes))
		transformv1.RegisterTransformServiceServer(g, hang)
		go func() { _ = g.Serve(ln) }()
		t.Cleanup(g.Stop)
		start := time.Now()
		waitStop(t, s, start, "the decision path failed")
		if len(hang.all()) == 0 {
			t.Error("the probe never reached the service that hung")
		}
	})
	t.Run("a service that allows everything is caught too", func(t *testing.T) {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(freeTCPPort(t))}})
		s.mustLoad()
		s.holdLifeline("")
		sock := filepath.Join(s.dir, "run", "decision.sock")
		s.p.srv.Stop()
		_ = os.Remove(sock)
		ln, err := net.Listen("unix", sock)
		must(t, err)
		g := grpc.NewServer()
		transformv1.RegisterTransformServiceServer(g, &fakeService{decide: allowAll})
		go func() { _ = g.Serve(ln) }()
		t.Cleanup(g.Stop)
		waitStop(t, s, time.Now(), "the decision path failed")
	})
}

func waitStop(t *testing.T, s *sidecar, start time.Time, msg string) {
	t.Helper()
	select {
	case <-s.p.Done():
		if s.p.Err() == nil || !strings.Contains(s.p.Err().Error(), msg) {
			t.Errorf("stopped with %v, want %q", s.p.Err(), msg)
		}
		t.Logf("stopped after %s: %v", time.Since(start).Round(100*time.Millisecond), s.p.Err())
	case <-time.After(10 * time.Second):
		t.Fatalf("the sidecar kept running with a broken decision path\n%s", s.log.String())
	}
}

// A body of 8 MiB or more to an unknown host is refused as too large to check. To an
// allowed host, it is refused too while the pinned iron-proxy would cut it in
// silence, and passes whole once ironpin.ForwardsBodyRemainder is true.
func TestSidecar_UploadOverTheLimit(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"private.test:" + strconv.Itoa(port)}}
	}, func(w http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		_, _ = fmt.Fprintf(w, "%d", n)
	})
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	post := func(host string, size int, id string) (*http.Response, string) {
		req, _ := http.NewRequest(http.MethodPost, "https://"+host+":"+p+"/up", io.LimitReader(zeroReader{}, int64(size)))
		req.ContentLength = int64(size)
		req.Header.Set("X-Test-Id", id)
		resp, err := c.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp, string(b)
	}
	// A small upload to the allowed host works, so the host can be reached.
	if resp, body := post("private.test", 1<<20, "small"); resp.StatusCode != 200 || body != strconv.Itoa(1<<20) {
		t.Fatalf("small upload: %v %q", resp.Status, body)
	}
	// 9 MiB to an unknown host.
	resp, body := post("up.test", 9<<20, "unknown")
	if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "body_cut" {
		t.Errorf("unknown host: %v %q", resp.Status, body)
	}
	if _, ok := up.byID("unknown"); ok {
		t.Error("the server saw the upload to the unknown host")
	}
	// 9 MiB to the allowed host.
	resp, body = post("private.test", 9<<20, "allowed")
	if ironpin.ForwardsBodyRemainder {
		if resp.StatusCode != 200 || body != strconv.Itoa(9<<20) {
			t.Errorf("allowed host: %v %q", resp.Status, body)
		}
	} else if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "body_too_large" {
		t.Errorf("allowed host: %v %q", resp.Status, body)
	}
	if _, ok := up.byID("allowed"); ok && !ironpin.ForwardsBodyRemainder {
		t.Error("the server saw an upload that would have been cut")
	}
}

// A name with a port in allow that resolves to cloud metadata reaches nothing,
// and the load reply says why.
func TestSidecar_MetadataNameWithAPortReachesNothing(t *testing.T) {
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"meta.test:" + strconv.Itoa(port)}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	if len(s.reply.PrivateHosts) != 0 || len(s.reply.Warnings) != 1 || !strings.Contains(s.reply.Warnings[0], "meta.test") {
		t.Fatalf("reply %+v", s.reply)
	}
	if !strings.Contains(string(s.readConfig()), `"169.254.0.0/16"`) {
		t.Error("the link local range was cut")
	}
	c := s.client("https:"+strconv.Itoa(up.port), false)
	c.Timeout = 8 * time.Second
	resp, _, err := get(t, c, "https://meta.test:"+strconv.Itoa(up.port)+"/", "meta")
	if err == nil && resp.StatusCode == 200 {
		t.Error("the metadata name was reached")
	}
	if up.count() != 0 {
		t.Error("the server saw a request")
	}
}

// A failure of DNS during a reload does not cut off a listed private host whose
// policy did not change.
func TestSidecar_ReloadKeepsAPrivateHostWhenDNSFails(t *testing.T) {
	var up *upstream
	var s *sidecar
	var dnsDown atomic.Bool
	s = startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"private.test:" + strconv.Itoa(port)}, opts: func(o *Options) {
			o.Lookup = func(ctx context.Context, h string) ([]netipAddr, error) {
				if dnsDown.Load() {
					return nil, fmt.Errorf("servfail")
				}
				return lookupTestNames(ctx, h)
			}
		}}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	if resp, _, err := get(t, c, "https://private.test:"+p+"/", "before"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%v %v", err, resp)
	}
	dnsDown.Store(true)
	rr, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"private.test:" + p}}))
	if err != nil {
		t.Fatalf("a reload with DNS down was refused: %v", err)
	}
	if len(rr.Warnings) == 0 {
		t.Error("no warning that the lookup failed")
	}
	if resp, _, err := get(t, c, "https://private.test:"+p+"/", "during"); err != nil || resp.StatusCode != 200 {
		t.Errorf("the private host was cut off by a failure of DNS: %v %v", err, resp)
	}
}

// Only the refusal of this process's own probe is left out of the log. A
// request of the agent for the same name does not have the random path, and a
// probe that was allowed is a failure, so both are logged.
func TestOwnProbeIsOnlyTheWatchdogsRefusedRequest(t *testing.T) {
	p := New(Options{})
	if len(p.probePath) != 33 || p.probePath == New(Options{}).probePath {
		t.Fatalf("probePath = %q", p.probePath)
	}
	obs := func(host, method, target string, allow bool) decisiond.Observation {
		return decisiond.Observation{Decision: netpolicy.Decision{Host: host, Allow: allow}, Method: method, Target: target}
	}
	for name, c := range map[string]struct {
		o    decisiond.Observation
		want bool
	}{
		"the probe, as a path":        {obs(ProbeHost, "POST", p.probePath, false), true},
		"the probe, as a URL":         {obs(ProbeHost, "POST", "http://"+ProbeHost+p.probePath, false), true},
		"the proof of the agent":      {obs(ProbeHost, "GET", "/", false), false},
		"the agent, another path":     {obs(ProbeHost, "POST", "/", false), false},
		"the agent, a guessed prefix": {obs(ProbeHost, "POST", "/x"+p.probePath[1:], false), false},
		"another host":                {obs("example.com", "POST", p.probePath, false), false},
		"a probe that was allowed":    {obs(ProbeHost, "POST", p.probePath, true), false},
	} {
		if got := p.ownProbe(c.o); got != c.want {
			t.Errorf("%s: ownProbe = %v", name, got)
		}
	}
	p.probePath = ""
	if p.ownProbe(obs(ProbeHost, "POST", "", false)) || p.probeURLPath() != "/" {
		t.Error("with no random path, every probe is logged and goes to /")
	}
}
