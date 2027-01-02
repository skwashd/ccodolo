package proxysidecar

import (
	"context"
	"crypto/tls"
	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/proxymem"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestMeasure_NpmInstall runs a real `npm install` through the sidecar and
// reports what the limits would have to be: the most connections open at once,
// the requests inspected, and the bytes. npm is pointed at a local server that
// passes everything to the public registry, because the sidecar's listeners are
// on high ports here and the registry is only on 443.
//
// It needs npm and the network, so it runs only when CCODOLO_TEST_NPM is set.
func TestMeasure_NpmInstall(t *testing.T) {
	if os.Getenv("CCODOLO_TEST_NPM") == "" {
		t.Skip("NOT RUN: set CCODOLO_TEST_NPM=1 (and the iron-proxy variable) to run a real npm install through the sidecar")
	}
	npm, err := exec.LookPath("npm")
	if err != nil {
		t.Skip("NOT RUN: npm is not installed")
	}
	reg := &url.URL{Scheme: "https", Host: "registry.npmjs.org"}
	rp := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
		pr.SetURL(reg)
		pr.Out.Host = reg.Host
	}}
	// The packuments name tarballs at registry.npmjs.org, and npm replaces that
	// host with the configured registry, so they come back through here too.
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"registry.local.test:" + strconv.Itoa(port)}}
	}, rp.ServeHTTP)
	s.mustLoad()
	s.holdLifeline("")
	port := strconv.Itoa(up.port)

	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "package.json"), []byte(`{"name":"m","version":"1.0.0","private":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// npm reaches the proxy's front, so it connects to the inside address on the
	// port, with the name of the registry resolved there.
	cmd := exec.Command(npm, "install", "--no-audit", "--no-fund", "--loglevel=error", "--cache", filepath.Join(work, "cache"),
		"--registry", "https://registry.local.test:"+port+"/", "express@4", "eslint@8", "typescript@5")
	cmd.Dir = work
	caFile := filepath.Join(work, "ca.pem")
	_ = os.WriteFile(caFile, []byte(s.ca[0]), 0o644)
	cmd.Env = append(os.Environ(), "NODE_EXTRA_CA_CERTS="+caFile, "HOME="+work)
	// Make the name resolve to the sidecar's front: node reads /etc/hosts, which
	// a test cannot change, so a local DNS-free route is used instead: the proxy
	// is reached with --proxy-less dialing through an env hook.
	front := s.p.Addr("https:" + port).String()
	cmd.Env = append(cmd.Env, "NODE_OPTIONS=--require="+writeDialHook(t, work, front, "registry.local.test"))
	start := time.Now()
	out, err := cmd.CombinedOutput()
	took := time.Since(start)
	if err != nil {
		t.Fatalf("npm install failed after %s: %v\n%s", took, err, out)
	}
	pk := strings.Count(string(out), "")
	_ = pk
	entries, _ := os.ReadDir(filepath.Join(work, "node_modules"))
	st := s.p.Stats()
	t.Logf("npm install of express, eslint and typescript took %s and made %d packages.", took.Round(time.Second), len(entries))
	t.Logf("through the sidecar: %d connections accepted, at most %d open at once, %d refused for want of a slot", st.Accepted, st.PeakConns, st.Refused)
	t.Logf("bytes: %d from npm (requests), %d to npm (replies)", st.BytesIn, st.BytesOut)
	decisions := strings.Count(s.log.String(), `"kind":"decision"`)
	t.Logf("%d requests were inspected by the decision service", decisions)
	if st.Refused != 0 {
		t.Errorf("%d connections were refused at a limit of %d", st.Refused, MaxConns)
	}
}

// writeDialHook writes a Node module that sends every connection that names the
// host to the address of the sidecar's front, so a test needs no DNS or hosts
// file for it.
func writeDialHook(t *testing.T, dir, front, host string) string {
	t.Helper()
	h, p, _ := strings.Cut(front, ":")
	_ = p
	js := `const net = require('net');
const orig = net.Socket.prototype.connect;
net.Socket.prototype.connect = function (...args) {
  let o = args[0];
  if (o && typeof o === 'object' && o.host === '` + host + `') { o = Object.assign({}, o, { host: '` + h + `' }); args[0] = o; }
  return orig.apply(this, args);
};
`
	path := filepath.Join(dir, "dialhook.js")
	if err := os.WriteFile(path, []byte(js), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestMeasure_BodyMemory sends uploads of exactly the body limit through the
// whole sidecar (the decision service in this process, a real iron-proxy as its
// child) and samples the resident memory of both from /proc, to find what one
// body in flight costs. It is what the proxy's memory limit is sized from: see
// proxymem.BodyMiB and proxymem.BodyCopies.
//
// It holds up to about 4 GiB at 32 uploads, skips a round that would need more
// than half of the available memory, and what it reads depends on the machine and the
// collector, so it runs only when CCODOLO_TEST_MEMORY is set (scripts/verify.sh
// proxy with CCODOLO_VERIFY_MEMORY=1). It prints the measurement. It fails only
// when a body costs clearly more (1.5 times) than the figure that the default is
// built on, never when it costs less.
func TestMeasure_BodyMemory(t *testing.T) {
	if os.Getenv("CCODOLO_TEST_MEMORY") == "" {
		t.Skip("NOT RUN: set CCODOLO_TEST_MEMORY=1 (and the iron-proxy variable) to measure the memory of a body in flight")
	}
	if _, err := os.Stat("/proc/self/status"); err != nil {
		t.Skip("NOT RUN: needs /proc")
	}
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{allow: []string{"up.test:" + strconv.Itoa(port)}, credentials: map[string][]string{"GH_TOKEN": {"up.test"}}, secrets: realSecrets()}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	port := strconv.Itoa(up.port)
	ironPid := s.p.cmd.Process.Pid
	rss := func(pid string) int64 {
		b, err := os.ReadFile("/proc/" + pid + "/status")
		if err != nil {
			return 0
		}
		for _, l := range strings.Split(string(b), "\n") {
			if f, ok := strings.CutPrefix(l, "VmRSS:"); ok {
				kb, _ := strconv.ParseInt(strings.Fields(f)[0], 10, 64)
				return kb << 10
			}
		}
		return 0
	}
	both := func() (int64, int64) { return rss("self"), rss(strconv.Itoa(ironPid)) }
	const mib = 1 << 20
	size := int64(decisiond.MaxRequestBodyBytes) - 1

	round := func(n int) (self, iron int64, ok int) {
		debug.FreeOSMemory()
		time.Sleep(300 * time.Millisecond)
		var peakSelf, peakIron atomic.Int64
		stop := make(chan struct{})
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				a, b := both()
				if a > peakSelf.Load() {
					peakSelf.Store(a)
				}
				if b > peakIron.Load() {
					peakIron.Store(b)
				}
				select {
				case <-stop:
					return
				case <-time.After(2 * time.Millisecond):
				}
			}
		}()
		tr := &http.Transport{MaxConnsPerHost: n, DisableKeepAlives: true, TLSClientConfig: &tls.Config{RootCAs: s.pool, ServerName: "up.test"},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", s.p.Addr("https:"+port).String())
			}}
		var wg sync.WaitGroup
		var good atomic.Int64
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				req, _ := http.NewRequest(http.MethodPost, "https://up.test:"+port+"/up", io.LimitReader(patternReader{}, size))
				req.ContentLength = size
				resp, err := (&http.Client{Transport: tr, Timeout: time.Minute}).Do(req)
				if err != nil {
					t.Logf("upload error: %v", err)
				}
				if err == nil {
					_ = resp.Body.Close()
					if resp.StatusCode == 200 {
						good.Add(1)
					}
				}
			}()
		}
		wg.Wait()
		close(stop)
		<-done
		return peakSelf.Load(), peakIron.Load(), int(good.Load())
	}

	debug.FreeOSMemory()
	time.Sleep(300 * time.Millisecond)
	restSelf, restIron := both()
	t.Logf("at rest: this process (the proxy program, the test and the upstream) %.1f MiB, iron-proxy %.1f MiB", float64(restSelf)/mib, float64(restIron)/mib)
	prev := int64(0)
	prevN := 0
	avail := memAvailable()
	for _, n := range []int{1, 4, 8, 16, 32} {
		// A round that would need more than half of the available memory is
		// skipped, so that a small machine measures what it can and does not swap.
		if need := int64(n) * proxymem.BodyMiB() << 20; avail > 0 && need > avail/2 {
			t.Logf("%2d uploads of %d MiB at once: skipped, it would need about %d MiB and %d MiB are available", n, (size+1)/mib, need/mib, avail/mib)
			continue
		}
		a, b, good := round(n)
		total := (a - restSelf) + (b - restIron)
		t.Logf("%2d uploads of %d MiB at once (%d answered 200): proxy program +%.1f MiB, iron-proxy +%.1f MiB, together +%.1f MiB, %.1f MiB for each", n, (size+1)/mib, good,
			float64(a-restSelf)/mib, float64(b-restIron)/mib, float64(total)/mib, float64(total)/mib/float64(n))
		if good != n {
			t.Errorf("%d uploads: only %d were answered 200", n, good)
		}
		if each := float64(total) / mib / float64(n); n >= 8 && each > 1.5*float64(proxymem.BodyMiB()) {
			t.Errorf("%d uploads at once cost %.1f MiB for each, and the default is built on %d MiB, so the proxy's default memory is too small. Raise proxymem.BodyCopies, then update the figures in docs/network.md and docs/development/network-controls.md", n, each, proxymem.BodyMiB())
		}
		if prevN > 0 {
			t.Logf("   slope from %d to %d: %.1f MiB for each body", prevN, n, float64(total-prev)/mib/float64(n-prevN))
		}
		prev, prevN = total, n
	}
}

// memAvailable is MemAvailable from /proc/meminfo in bytes, or 0 when it cannot
// be read.
func memAvailable() int64 {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return 0
	}
	for _, l := range strings.Split(string(b), "\n") {
		if f, ok := strings.CutPrefix(l, "MemAvailable:"); ok {
			kb, _ := strconv.ParseInt(strings.Fields(f)[0], 10, 64)
			return kb << 10
		}
	}
	return 0
}

type patternReader struct{}

func (patternReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = byte(i*7 + 13)
	}
	return len(p), nil
}
