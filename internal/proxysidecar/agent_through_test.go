package proxysidecar

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// agentBinEnv names the directory that holds the pinned agents' programs
// (node_modules/.bin). scripts/verify.sh agents sets it. Without it the test is
// NOT RUN, so `quick` stays fast and claims nothing.
const agentBinEnv = "CCODOLO_TEST_AGENT_BIN"

const agentPrompt = "ccodolo-verify-prompt-through-proxy"

// What this test shows, and what it does not.
//
// It shows that a real, pinned agent, with the proxy's CA in the variables that
// netca.CertEnv names, and its web traffic sent through a stand in for the
// network namespace, starts, trusts the proxy's certificate, completes one
// request to a fake model endpoint through the real iron-proxy, and that every
// other host it tried is refused by a policy whose allow holds only the fake
// endpoint. The agent has no login and no real model: nothing here is a login, a
// session or a token refresh, and the hosts it tried are not a recording of one.
//
// The stand in is connectForwarder: an HTTP proxy that accepts the CONNECT of
// HTTPS_PROXY and hands the connection to the proxy's front for that port, so
// the front sees the TLS handshake and its server name, as it does after the
// agent container's DNS has sent the connection there. A program that ignores
// HTTPS_PROXY goes direct, where this test cannot see it: the container's
// network does that part, and only scripts/verify.sh container can test it.
func TestAgentsThroughProxy(t *testing.T) {
	binDir := os.Getenv(agentBinEnv)
	if binDir == "" {
		t.Skipf("NOT RUN: set %s to the directory of the pinned agents (scripts/verify.sh agents does)", agentBinEnv)
	}
	_ = ironBinary(t)
	for _, name := range []string{"claude", "codex", "copilot", "opencode"} {
		t.Run(name, func(t *testing.T) { runAgentThroughProxy(t, binDir, name) })
	}
}

type modelBodies struct {
	mu sync.Mutex
	n  []string
}

func (m *modelBodies) add(b string) { m.mu.Lock(); m.n = append(m.n, b); m.mu.Unlock() }
func (m *modelBodies) seen(s string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, b := range m.n {
		if strings.Contains(b, s) {
			return true
		}
	}
	return false
}

func runAgentThroughProxy(t *testing.T, binDir, name string) {
	bin := filepath.Join(binDir, name)
	if _, err := os.Stat(bin); err != nil {
		t.Skipf("NOT RUN: %s is not installed in %s", name, binDir)
	}
	var up *upstream
	bodies := &modelBodies{}
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{
			unknown: "deny", allow: []string{"up.test:" + strconv.Itoa(port)},
			load: func(_ *sidecar, req *proxywire.LoadRequest) {
				// The policy of an agent with no hosts of its own, so that allow holds
				// the fake endpoint and nothing else. Claude Code's own list would
				// allow api.anthropic.com, which is a real provider.
				pol, err := netpolicy.Build(netpolicy.Input{Agent: "codex", Unknown: "deny", Allow: []string{"up.test:" + strconv.Itoa(port)}})
				must(t, err)
				req.Policy, err = pol.Marshal()
				must(t, err)
			},
		}
	}, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		bodies.add(string(b))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"message":"fake","type":"invalid_request_error"}}`)
	})
	s.mustLoad()
	s.holdLifeline("")
	modelURL := fmt.Sprintf("https://up.test:%d", up.port)

	fwd := startConnectForwarder(t, s)

	// A bundle that holds the proxy's CA only: a direct connection to anything
	// else cannot be trusted, which is what the agent container's bundle does
	// for a connection that bypasses the proxy and gets an answer.
	dir := shortDir(t)
	home := filepath.Join(dir, "home")
	repo := filepath.Join(dir, "repo")
	must(t, os.MkdirAll(home, 0o755))
	must(t, os.MkdirAll(repo, 0o755))
	caFile := filepath.Join(dir, "proxy-ca.pem")
	must(t, os.WriteFile(caFile, []byte(s.ca[0]), 0o600))

	args, extra := agentCommand(t, name, home, repo, modelURL)
	env := []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TERM=xterm", "NO_COLOR=1"}
	env = append(env, extra...)

	if name == "opencode" {
		// On its first start OpenCode installs its plugin package from the npm
		// registry, which is not what is tested. Start it once with no proxy and
		// no model.
		runCmd(t, bin, args, env, repo, 5*time.Minute)
	}

	proxyURL := "http://" + fwd.addr
	for _, v := range []string{"HTTPS_PROXY", "HTTP_PROXY", "https_proxy", "http_proxy", "ALL_PROXY", "all_proxy"} {
		env = append(env, v+"="+proxyURL)
	}
	env = append(env, "NO_PROXY=", "no_proxy=", "NODE_USE_ENV_PROXY=1")
	for _, v := range netca.Vars() {
		env = append(env, v+"="+caFile)
	}
	out := runCmd(t, bin, args, env, repo, 90*time.Second)

	hits := up.all()
	refused := refusedHosts(s.log.String())
	for _, h := range fwd.unreached() {
		refused[h] = true
	}
	var names []string
	for h := range refused {
		names = append(names, h)
	}
	sort.Strings(names)
	t.Logf("%s: the fake model got %d requests; hosts tried and refused: %s", name, len(hits), strings.Join(names, ", "))

	if len(hits) == 0 || !bodies.seen(agentPrompt) {
		t.Fatalf("%s did not complete a request to the fake model through the proxy (%d requests, prompt seen: %v). Its output:\n%s\nproxy log:\n%s",
			name, len(hits), bodies.seen(agentPrompt), tail(out, 1500), tail(s.log.String(), 1500))
	}
	for _, h := range hits {
		if h.host != "up.test:"+strconv.Itoa(up.port) {
			t.Errorf("a request for %q reached the upstream", h.host)
		}
	}
	// Nothing but the fake endpoint was allowed.
	for _, l := range logLines(s.log.String()) {
		if (l.Kind == logline.KindDecision || l.Kind == logline.KindTCP) && !l.Refused() && l.Host != "up.test" {
			t.Errorf("the proxy allowed %s:%d", l.Host, l.Port)
		}
	}
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func logLines(text string) []logline.Line {
	var out []logline.Line
	for _, raw := range strings.Split(text, "\n") {
		if l, ok := logline.Parse([]byte(raw)); ok {
			out = append(out, l)
		}
	}
	return out
}

// refusedHosts are host:port of the requests that the proxy refused, names only.
func refusedHosts(text string) map[string]bool {
	out := map[string]bool{}
	for _, l := range logLines(text) {
		// The proxy's own watchdog sends a request to ProbeHost that must be refused.
		if (l.Kind == logline.KindDecision || l.Kind == logline.KindTCP) && l.Refused() && l.Host != "" && l.Host != ProbeHost {
			out[fmt.Sprintf("%s:%d", l.Host, l.Port)] = true
		}
	}
	return out
}

func runCmd(t *testing.T, bin string, args, env []string, dir string, limit time.Duration) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	c := exec.CommandContext(ctx, bin, args...)
	c.Dir, c.Env = dir, env
	b, _ := c.CombinedOutput()
	return string(b)
}

// agentCommand writes the agent's own config, with the fake model as its
// provider, and returns its arguments and the variables it needs. It is the
// same setup as scripts/verify/agents.js, with a model URL that names the proxy's
// front.
func agentCommand(t *testing.T, name, home, repo, modelURL string) ([]string, []string) {
	t.Helper()
	write := func(p, text string) {
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(text), 0o600))
	}
	switch name {
	case "claude":
		return []string{"--dangerously-skip-permissions", "-p", agentPrompt},
			[]string{"ANTHROPIC_API_KEY=x", "ANTHROPIC_BASE_URL=" + modelURL, "CLAUDE_CODE_MAX_RETRIES=0"}
	case "codex":
		write(filepath.Join(home, ".codex", "config.toml"), strings.Join([]string{
			`model_provider = "fake"`, `[model_providers.fake]`, `name = "fake"`, `base_url = "` + modelURL + `/v1"`,
			`request_max_retries = 0`, `stream_max_retries = 0`, ``,
		}, "\n"))
		return []string{"--dangerously-bypass-approvals-and-sandbox", "exec", "--skip-git-repo-check", agentPrompt},
			[]string{"OPENAI_API_KEY=x"}
	case "copilot":
		trusted := `{"trusted_folders":["` + repo + `"],"trustedFolders":["` + repo + `"]}`
		write(filepath.Join(home, ".copilot", "settings.json"), trusted)
		write(filepath.Join(home, ".copilot", "config.json"), trusted)
		return []string{"--allow-all", "-p", agentPrompt},
			[]string{"COPILOT_AUTO_UPDATE=false", "COPILOT_PROVIDER_BASE_URL=" + modelURL + "/v1", "COPILOT_MODEL=x", "COPILOT_PROVIDER_API_KEY=x"}
	case "opencode":
		write(filepath.Join(home, ".opencode", "opencode.json"),
			`{"provider":{"fake":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"`+modelURL+`/v1","apiKey":"x"},"models":{"x":{}}}}}`)
		return []string{"run", "-m", "fake/x", agentPrompt}, nil
	}
	t.Fatalf("unknown agent %s", name)
	return nil, nil
}

// connectForwarder is an HTTP proxy for HTTPS_PROXY. It hands a CONNECT to the
// proxy's front for the port, which terminates the TLS and decides by the
// server name, and forwards a plain HTTP request to the front for port 80. A
// port that has no front is refused here and recorded: in the container nothing
// listens there either.
type connectForwarder struct {
	addr string
	s    *sidecar
	mu   sync.Mutex
	miss map[string]bool
}

func (f *connectForwarder) unreached() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for h := range f.miss {
		out = append(out, h)
	}
	return out
}

func (f *connectForwarder) note(h string) { f.mu.Lock(); f.miss[h] = true; f.mu.Unlock() }

func startConnectForwarder(t *testing.T, s *sidecar) *connectForwarder {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	f := &connectForwarder{addr: ln.Addr().String(), s: s, miss: map[string]bool{}}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *connectForwarder) front(port string) net.Addr {
	if port == "443" {
		return f.s.p.Addr("https")
	}
	return f.s.p.Addr("https:" + port)
}

func (f *connectForwarder) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(30 * time.Second))
	br := bufio.NewReader(c)
	req, err := http.ReadRequest(br)
	if err != nil {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if req.Method == http.MethodConnect {
		host, port, err := net.SplitHostPort(req.Host)
		if err != nil {
			host, port = req.Host, "443"
		}
		front := f.front(port)
		if front == nil {
			f.note(host + ":" + port)
			_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
			return
		}
		up, err := net.Dial("tcp", front.String())
		if err != nil {
			_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
			return
		}
		defer func() { _ = up.Close() }()
		_, _ = io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
		splice(c, br, up)
		return
	}
	// A plain request in absolute form, for the front for port 80.
	u, err := url.Parse(req.RequestURI)
	front := f.s.p.Addr("http")
	if err != nil || front == nil {
		_, _ = io.WriteString(c, "HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\n\r\n")
		return
	}
	req.RequestURI = ""
	req.URL = &url.URL{Path: u.Path, RawQuery: u.RawQuery}
	if req.Host == "" {
		req.Host = u.Host
	}
	req.Close = true
	up, err := net.Dial("tcp", front.String())
	if err != nil {
		return
	}
	defer func() { _ = up.Close() }()
	if req.Write(up) != nil {
		return
	}
	_, _ = io.Copy(c, up)
}

func splice(client net.Conn, br *bufio.Reader, up net.Conn) {
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(up, br); _ = up.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
	go func() { _, _ = io.Copy(client, up); _ = client.(*net.TCPConn).CloseWrite(); done <- struct{}{} }()
	<-done
	<-done
}
