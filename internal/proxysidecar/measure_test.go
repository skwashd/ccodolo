package proxysidecar

import (
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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
