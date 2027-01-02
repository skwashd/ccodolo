package gitgateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/gitwire"
)

func requireGit(t *testing.T) {
	t.Helper()
	for _, p := range []string{"git", "git-upload-pack", "git-receive-pack"} {
		if _, err := lookPath(p); err != nil {
			t.Skipf("NOT RUN: %s is not installed", p)
		}
	}
}

// forgeHosts lists forge.test with the given repositories.
func forgeHosts(push, fetch []string, public bool) func(*forge) []gitwire.Host {
	return func(f *forge) []gitwire.Host {
		return []gitwire.Host{{Host: "forge.test", HostKey: f.hostKeyLine(), Push: push, Fetch: fetch, Public: public}}
	}
}

func seedStandard(f *forge, t *testing.T) {
	f.seedRepo(t, "owner/app", map[string]string{"README": "app\n"})
	f.seedRepo(t, "owner/lib", map[string]string{"README": "lib\n"})
	f.seedRepo(t, "owner/secret", map[string]string{"README": "secret\n"})
}

func TestCloneFetchPushThroughGateway(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, []string{"owner/lib"}, false)})
	seedStandard(r.forge, t)
	r.lifeline()

	work := t.TempDir()
	if out, err := r.git(work, nil, "clone", "git@forge.test:owner/app.git", "app"); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	app := filepath.Join(work, "app")
	if b, _ := os.ReadFile(filepath.Join(app, "README")); string(b) != "app\n" {
		t.Fatalf("README = %q", b)
	}
	if err := os.WriteFile(filepath.Join(app, "new.txt"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitEnv(t, app, r, "add", ".")
	runGitEnv(t, app, r, "commit", "-m", "new")
	if out, err := r.git(app, nil, "push", "origin", "main"); err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	bare := filepath.Join(r.forge.root, "owner", "app.git")
	if got := runGit(t, bare, "log", "--format=%s", "-1", "main"); got != "new" {
		t.Fatalf("forge main = %q, want the pushed commit", got)
	}

	// A second clone fetches it, and a fetch-only repository clones.
	second := filepath.Join(work, "second")
	if out, err := r.git(work, nil, "clone", "git@forge.test:owner/app.git", "second"); err != nil {
		t.Fatalf("second clone: %v\n%s", err, out)
	}
	runGit(t, bare, "update-ref", "refs/heads/main", "main")
	if out, err := r.git(second, nil, "fetch", "origin"); err != nil {
		t.Fatalf("fetch: %v\n%s", err, out)
	}
	if out, err := r.git(work, nil, "clone", "git@forge.test:owner/lib.git", "lib"); err != nil {
		t.Fatalf("clone fetch-only repository: %v\n%s", err, out)
	}

	// The forge saw commands the gateway built, the gateway's key, and the
	// protocol version the client asked for.
	cmds, users, keys, protos := r.forge.snapshot()
	for _, c := range cmds {
		if !strings.HasPrefix(c, "git-upload-pack '") && !strings.HasPrefix(c, "git-receive-pack '") {
			t.Errorf("forge was sent %q", c)
		}
	}
	if len(cmds) < 3 {
		t.Errorf("forge saw %d commands, want at least 3", len(cmds))
	}
	for _, u := range users {
		if u != "git" {
			t.Errorf("forge saw user %q, want the name the client gave", u)
		}
	}
	want := ssh.FingerprintSHA256(mustPublic(t, r.userKey))
	for _, k := range keys {
		if k != want {
			t.Errorf("forge saw key %s, want only the user's", k)
		}
	}
	if len(protos) == 0 {
		t.Error("GIT_PROTOCOL did not reach the forge")
	}
	if !strings.Contains(r.logs.String(), `"decision":"allowed"`) {
		t.Errorf("no allowed line in the log:\n%s", r.logs.String())
	}
	assertNoSecrets(t, r)
}

func runGitEnv(t *testing.T, dir string, r *rig, args ...string) {
	t.Helper()
	if out, err := r.git(dir, nil, args...); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func mustPublic(t *testing.T, pemText string) ssh.PublicKey {
	t.Helper()
	s, err := ssh.ParsePrivateKey([]byte(pemText))
	if err != nil {
		t.Fatal(err)
	}
	return s.PublicKey()
}

// assertNoSecrets checks the log never holds the token, the key or a command.
func assertNoSecrets(t *testing.T, r *rig) {
	t.Helper()
	log := r.logs.String()
	for name, secret := range map[string]string{"token": r.token, "private key": "PRIVATE KEY", "command": "git-upload-pack"} {
		if strings.Contains(log, secret) {
			t.Errorf("the log holds the %s:\n%s", name, log)
		}
	}
}

func TestSubmoduleOnTheSameHost(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, []string{"owner/lib"}, false)})
	seedStandard(r.forge, t)
	r.lifeline()

	work := t.TempDir()
	app := filepath.Join(work, "app")
	if out, err := r.git(work, nil, "clone", "git@forge.test:owner/app.git", "app"); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	if out, err := r.git(app, nil, "submodule", "add", "git@forge.test:owner/lib.git", "lib"); err != nil {
		t.Fatalf("submodule add: %v\n%s", err, out)
	}
	runGitEnv(t, app, r, "commit", "-m", "add submodule")
	// A fresh clone gets the listed submodule.
	fresh := filepath.Join(work, "fresh")
	runGitEnv(t, app, r, "push", "origin", "main")
	if out, err := r.git(work, nil, "clone", "--recurse-submodules", "git@forge.test:owner/app.git", "fresh"); err != nil {
		t.Fatalf("clone with submodules: %v\n%s", err, out)
	}
	if b, _ := os.ReadFile(filepath.Join(fresh, "lib", "README")); string(b) != "lib\n" {
		t.Fatalf("submodule README = %q", b)
	}
}

func TestRefusedRepositoriesAndHosts(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, []string{"owner/lib"}, false)})
	seedStandard(r.forge, t)
	r.lifeline()
	work := t.TempDir()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{"push to a repository only in fetch", []string{"push", "git@forge.test:owner/lib.git", "main"}, "pushing to owner/lib is not allowed"},
		{"fetch of an unlisted repository the key can read", []string{"ls-remote", "git@forge.test:owner/secret.git"}, "fetching from owner/secret is not allowed"},
		{"another host", []string{"ls-remote", "git@other.test:owner/app.git"}, "host other.test is not allowed"},
	}
	// A repository to push from.
	src := filepath.Join(work, "src")
	runGit(t, work, "init", "-b", "main", src)
	runGit(t, src, "commit", "--allow-empty", "-m", "x")
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before, _, _, _ := r.forge.snapshot()
			out, err := r.git(src, nil, tt.args...)
			if err == nil {
				t.Fatalf("git succeeded:\n%s", out)
			}
			if !strings.Contains(out, tt.want) {
				t.Fatalf("output lacks %q:\n%s", tt.want, out)
			}
			if after, _, _, _ := r.forge.snapshot(); len(after) != len(before) {
				t.Errorf("the forge was contacted for a refused request: %v", after[len(before):])
			}
		})
	}

	t.Run("messages tell the agent not to try another route", func(t *testing.T) {
		out, _ := r.git(src, nil, "push", "git@forge.test:owner/lib.git", "main")
		if !strings.Contains(out, "Do not try another route. Ask the user to add it to push in [[git.hosts]].") {
			t.Fatalf("push message:\n%s", out)
		}
		out, _ = r.git(src, nil, "ls-remote", "git@forge.test:owner/secret.git")
		if !strings.Contains(out, "add it to fetch in [[git.hosts]]") {
			t.Fatalf("fetch message:\n%s", out)
		}
	})
}

func TestRefusedCommands(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()

	for _, tt := range []struct{ name, cmd, want string }{
		{"a shell command after the path", `git-upload-pack 'owner/app.git'; id`, "only git fetch and push"},
		{"a chained command", `git-upload-pack 'owner/app.git' && id`, "only git fetch and push"},
		{"dot dot", `git-upload-pack 'owner/../app.git'`, "only git fetch and push"},
		{"a home directory", `git-upload-pack '~/app.git'`, "only git fetch and push"},
		{"another program", `ls /`, "only git fetch and push"},
		{"an option as the path", `git-upload-pack '--help'`, "only git fetch and push"},
		{"a path with a quote", `git-upload-pack 'owner/app'\''x.git'`, "not a repository name"},
		{"git lfs authenticate", `git-lfs-authenticate 'owner/app.git' download`, "Git LFS over SSH is not allowed"},
		{"git lfs transfer", `git-lfs-transfer 'owner/app.git' download`, "Git LFS over SSH is not allowed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, errOut, status := r.exec("forge.test", tt.cmd)
			if status != 1 || out != "" || !strings.Contains(errOut, tt.want) {
				t.Fatalf("status %d, stdout %q, stderr %q; want status 1 and %q", status, out, errOut, tt.want)
			}
			if strings.Contains(errOut, "id") && strings.Contains(errOut, tt.cmd) {
				t.Errorf("the message echoes the command: %q", errOut)
			}
		})
	}
	if cmds, _, _, _ := r.forge.snapshot(); len(cmds) != 0 {
		t.Errorf("the forge was sent %v", cmds)
	}
	assertNoSecrets(t, r)
}

func TestShellPTYForwardingAndSubsystemAreRefused(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.lifeline()
	c, err := r.dial("forge.test", 22)
	if err != nil {
		t.Fatal(err)
	}

	sess, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Shell(); err == nil {
		t.Error("a shell was allowed")
	}
	sess, _ = c.NewSession()
	if err := sess.RequestPty("xterm", 24, 80, ssh.TerminalModes{}); err == nil {
		t.Error("a pty was allowed")
	}
	sess, _ = c.NewSession()
	if err := sess.RequestSubsystem("sftp"); err == nil {
		t.Error("sftp was allowed")
	}
	sess, _ = c.NewSession()
	ok, _ := sess.SendRequest("auth-agent-req@openssh.com", true, nil)
	if ok {
		t.Error("agent forwarding was allowed")
	}
	if _, err := c.Dial("tcp", "10.0.0.1:80"); err == nil {
		t.Error("direct-tcpip was allowed")
	}
	if _, _, err := c.SendRequest("tcpip-forward", true, ssh.Marshal(struct {
		Addr string
		Port uint32
	}{"127.0.0.1", 9999})); err != nil {
		t.Logf("tcpip-forward: %v", err)
	}
	if ln, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		_ = ln.Close()
		t.Error("remote port forwarding was allowed")
	}
	if cmds, _, _, _ := r.forge.snapshot(); len(cmds) != 0 {
		t.Errorf("the forge was sent %v", cmds)
	}
}

func TestBadTokenClosesAtOnce(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()

	// A raw connection is closed, in both directions, with nothing sent.
	conn, err := net.Dial("tcp", r.gwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte(strings.Repeat("x", 40) + " forge.test 22\n"))
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	n, err := conn.Read(make([]byte, 64))
	if n != 0 || err == nil {
		t.Fatalf("read %d bytes and %v after a bad token, want a close", n, err)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the connection stayed open after a bad token")
	}

	// A real client stops in under a second.
	start := time.Now()
	out, err := r.gitToken("not-the-token-not-the-token-not-the-token", t.TempDir(), nil, "ls-remote", "git@forge.test:owner/app.git")
	if err == nil {
		t.Fatalf("ls-remote worked with a bad token:\n%s", out)
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("the client took %s to stop", d)
	}
	if !strings.Contains(r.logs.String(), `"reason":"bad token"`) {
		t.Errorf("the log has no bad token line:\n%s", r.logs.String())
	}
	assertNoSecrets(t, r)
}

func TestTokenLineMustArriveInTime(t *testing.T) {
	r := startRig(t, rigOptions{
		hosts: forgeHosts(nil, nil, false),
		opts:  func(o *Options) { o.TokenTimeout = 50 * time.Millisecond },
	})
	r.lifeline()
	conn, err := net.Dial("tcp", r.gwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte(r.token[:5])) // never finishes the line
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	start := time.Now()
	if _, err := conn.Read(make([]byte, 8)); err == nil {
		t.Fatal("data came back")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the gateway did not close a connection with no token line")
	}
	if time.Since(start) > time.Second {
		t.Error("the close took too long")
	}
}

func TestOverlongTokenLineIsRefused(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts(nil, nil, false)})
	r.lifeline()
	conn, err := net.Dial("tcp", r.gwAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_, _ = conn.Write([]byte(strings.Repeat("a", 2000)))
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := conn.Read(make([]byte, 8)); err == nil {
		t.Fatal("data came back")
	} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatal("the connection stayed open")
	}
}

func TestAgentOfferingItsOwnKeyChangesNothing(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()
	out, err := r.git(t.TempDir(), []string{"CCODOLO_TEST_OFFER_KEY=1"}, "ls-remote", "git@forge.test:owner/app.git")
	if err != nil {
		t.Fatalf("ls-remote: %v\n%s", err, out)
	}
	_, _, keys, _ := r.forge.snapshot()
	want := ssh.FingerprintSHA256(mustPublic(t, r.userKey))
	if len(keys) == 0 {
		t.Fatal("the forge saw no key")
	}
	for _, k := range keys {
		if k != want {
			t.Errorf("forge saw %s: the agent's key reached the forge", k)
		}
	}
}

func TestWrongUpstreamHostKeyIsRefused(t *testing.T) {
	requireGit(t)
	other, _ := newKey(t)
	r := startRig(t, rigOptions{hosts: func(f *forge) []gitwire.Host {
		return []gitwire.Host{{Host: "forge.test", HostKey: authorizedLine(other.PublicKey()), Push: []string{"owner/app"}}}
	}})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()
	out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:owner/app.git")
	if err == nil {
		t.Fatalf("ls-remote worked against a host with the wrong key:\n%s", out)
	}
	if !strings.Contains(out, "host key of forge.test is not the pinned key") {
		t.Fatalf("message:\n%s", out)
	}
	if _, _, keys, _ := r.forge.snapshot(); len(keys) != 0 {
		t.Error("the gateway signed in to a host whose key does not match")
	}
}

func TestSigningHostRunsNothingButSigning(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts(nil, nil, false)})
	r.lifeline()
	_, errOut, status := r.exec(gitwire.SignHost, "ssh-keygen -Y sign")
	if status != 1 || !strings.Contains(errOut, "only signing can run here") {
		t.Fatalf("status %d, stderr %q", status, errOut)
	}
}

func TestKnownForgeNormalisesTheName(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{
		forgeFold: true,
		hosts: func(f *forge) []gitwire.Host {
			return []gitwire.Host{{Host: "github.com", HostKey: f.hostKeyLine(), Push: []string{"Owner/App"}}}
		},
	})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()
	// ssh:// puts a leading slash on the path, and the name differs in case.
	out, err := r.git(t.TempDir(), nil, "ls-remote", "ssh://git@github.com/OWNER/app.git")
	if err != nil {
		t.Fatalf("ls-remote: %v\n%s", err, out)
	}
	cmds, _, _, _ := r.forge.snapshot()
	if len(cmds) != 1 || cmds[0] != "git-upload-pack '/OWNER/app.git'" {
		t.Fatalf("forge was sent %q", cmds)
	}
	out, _ = r.git(t.TempDir(), nil, "ls-remote", "ssh://git@github.com/owner/other.git")
	if !strings.Contains(out, "fetching from owner/other is not allowed") {
		t.Fatalf("message:\n%s", out)
	}
}

func TestOtherHostsDoNotDropTheLeadingSlash(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()
	out, err := r.git(t.TempDir(), nil, "ls-remote", "ssh://git@forge.test/owner/app.git")
	if err == nil {
		t.Fatalf("an absolute path matched a relative one on a host that is not a known forge:\n%s", out)
	}
	if out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:owner/app.git"); err != nil {
		t.Fatalf("ls-remote: %v\n%s", err, out)
	}
	if out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:Owner/app.git"); err == nil {
		t.Fatalf("the case of a name was ignored on a host that is not a known forge:\n%s", out)
	}
}

// publicForge serves the info/refs of a public repository and refuses a
// private one, as GitHub does.
func publicForge(t *testing.T, sawAuth *atomic.Bool) (*httptest.Server, *http.Client) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			sawAuth.Store(true)
		}
		switch req.URL.Path {
		case "/owner/pub.git/info/refs":
			if req.URL.Query().Get("service") != "git-upload-pack" {
				http.Error(w, "bad", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = w.Write([]byte("001e# service=git-upload-pack\n0000"))
		case "/owner/html.git/info/refs":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<html>"))
		case "/owner/moved.git/info/refs":
			http.Redirect(w, req, "https://elsewhere.test/owner/pub.git/info/refs", http.StatusMovedPermanently)
		case "/owner/renamed.git/info/refs":
			http.Redirect(w, req, "/owner/pub.git/info/refs?service=git-upload-pack", http.StatusMovedPermanently)
		default:
			w.Header().Set("WWW-Authenticate", "Basic")
			http.Error(w, "no", http.StatusUnauthorized)
		}
	}))
	t.Cleanup(srv.Close)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, srv.Listener.Addr().String())
	}
	tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // the test server's certificate
	return srv, &http.Client{Transport: tr}
}

func TestPublicChecker(t *testing.T) {
	var sawAuth atomic.Bool
	_, client := publicForge(t, &sawAuth)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := &HTTPPublicChecker{Client: client, Now: func() time.Time { return now }}
	ctx := context.Background()

	for _, tt := range []struct {
		repo string
		want bool
	}{
		{"owner/pub", true},
		{"owner/private", false},
		{"owner/html", false},   // not the git content type
		{"owner/moved", false},  // a redirect to another host is not followed
		{"owner/renamed", true}, // a redirect on the same host is
		{"owner/missing", false},
	} {
		if got := c.IsPublic(ctx, "example.com", tt.repo); got != tt.want {
			t.Errorf("IsPublic(%s) = %v, want %v", tt.repo, got, tt.want)
		}
	}
	if sawAuth.Load() {
		t.Error("the check sent a credential")
	}

	// A yes is remembered for ten minutes, a no for one.
	var calls atomic.Int32
	counting := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		return client.Transport.RoundTrip(r)
	})}
	c = &HTTPPublicChecker{Client: counting, Now: func() time.Time { return now }}
	c.IsPublic(ctx, "example.com", "owner/pub")
	c.IsPublic(ctx, "example.com", "owner/private")
	if calls.Load() != 2 {
		t.Fatalf("calls = %d, want 2", calls.Load())
	}
	now = now.Add(30 * time.Second)
	c.IsPublic(ctx, "example.com", "owner/pub")
	c.IsPublic(ctx, "example.com", "owner/private")
	if calls.Load() != 2 {
		t.Errorf("calls = %d inside the cache time, want 2", calls.Load())
	}
	now = now.Add(31 * time.Second) // a no expires after one minute
	c.IsPublic(ctx, "example.com", "owner/pub")
	c.IsPublic(ctx, "example.com", "owner/private")
	if calls.Load() != 3 {
		t.Errorf("calls = %d after a minute, want 3", calls.Load())
	}
	now = now.Add(10 * time.Minute) // a yes expires after ten
	c.IsPublic(ctx, "example.com", "owner/pub")
	if calls.Load() != 4 {
		t.Errorf("calls = %d after ten minutes, want 4", calls.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublicCheckerFailsClosed(t *testing.T) {
	// Nothing listens, so every request fails.
	c := &HTTPPublicChecker{Client: &http.Client{Transport: &http.Transport{
		DialContext: func(context.Context, string, string) (net.Conn, error) { return nil, net.ErrClosed },
	}}}
	if c.IsPublic(context.Background(), "example.com", "owner/pub") {
		t.Error("a failed check said yes")
	}
}

type fakePublic map[string]bool

func (f fakePublic) IsPublic(_ context.Context, host, repo string) bool { return f[host+"/"+repo] }

func TestPublicHostThroughGateway(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{
		hosts: forgeHosts([]string{"owner/app"}, nil, true),
		opts:  func(o *Options) { o.Public = fakePublic{"forge.test/owner/lib": true} },
	})
	seedStandard(r.forge, t)
	r.lifeline()
	// owner/lib is public, owner/secret is private but the key can read it.
	if out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:owner/lib.git"); err != nil {
		t.Fatalf("a public repository was refused: %v\n%s", err, out)
	}
	out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:owner/secret.git")
	if err == nil || !strings.Contains(out, "fetching from owner/secret is not allowed") {
		t.Fatalf("a private repository the key can read was allowed:\n%s", out)
	}
	// A public repository can be fetched and never pushed.
	src := t.TempDir()
	runGit(t, src, "init", "-b", "main")
	runGit(t, src, "commit", "--allow-empty", "-m", "x")
	if out, err := r.git(src, nil, "push", "git@forge.test:owner/lib.git", "main"); err == nil {
		t.Fatalf("a push to a public repository worked:\n%s", out)
	}
}

func TestPublicHostWhenTheCheckCannotBeMade(t *testing.T) {
	requireGit(t)
	for name, p := range map[string]PublicChecker{
		"no checker":       nil,
		"a failing client": &HTTPPublicChecker{Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, net.ErrClosed })}},
	} {
		t.Run(name, func(t *testing.T) {
			r := startRig(t, rigOptions{
				hosts: forgeHosts(nil, nil, true),
				opts:  func(o *Options) { o.Public = p },
			})
			seedStandard(r.forge, t)
			r.lifeline()
			if out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:owner/lib.git"); err == nil {
				t.Fatalf("a fetch worked when the public check could not be made:\n%s", out)
			}
		})
	}
}

func TestPushOf200MegabytesStreams(t *testing.T) {
	requireGit(t)
	if testing.Short() {
		t.Skip("NOT RUN: -short skips the 200 MB push")
	}
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, nil, false)})
	r.forge.seedRepo(t, "owner/app", map[string]string{"a": "a"})
	r.lifeline()

	work := t.TempDir()
	if out, err := r.git(work, nil, "clone", "git@forge.test:owner/app.git", "app"); err != nil {
		t.Fatalf("clone: %v\n%s", err, out)
	}
	app := filepath.Join(work, "app")
	writeRandom(t, filepath.Join(app, "big.bin"), 200<<20)
	runGitEnv(t, app, r, "-c", "core.compression=0", "add", "big.bin")
	runGitEnv(t, app, r, "commit", "-m", "big")

	runtime.GC()
	var peak atomic.Uint64
	stop := make(chan struct{})
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		var ms runtime.MemStats
		for {
			runtime.ReadMemStats(&ms)
			if ms.HeapInuse > peak.Load() {
				peak.Store(ms.HeapInuse)
			}
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	start := time.Now()
	out, err := r.git(app, nil, "-c", "pack.compression=0", "-c", "core.compression=0", "push", "origin", "main")
	close(stop)
	<-finished
	if err != nil {
		t.Fatalf("push: %v\n%s", err, out)
	}
	t.Logf("pushed 200 MB in %s, peak heap in use %d MB", time.Since(start).Round(10*time.Millisecond), peak.Load()>>20)
	bare := filepath.Join(r.forge.root, "owner", "app.git")
	if got := runGit(t, bare, "log", "--format=%s", "-1", "main"); got != "big" {
		t.Fatalf("forge main = %q", got)
	}
	// The pack went through the gateway and the forge stand in, in this
	// process. Held whole it would be over 200 MB.
	if mb := peak.Load() >> 20; mb > 100 {
		t.Errorf("peak heap in use was %d MB for a 200 MB push: the streams are being held", mb)
	}
}

func writeRandom(t *testing.T, path string, n int) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	// A cheap generator: git does not compress it with compression off, and
	// it is not repeating, so no pack deduplicates it.
	var x uint64 = 0x9E3779B97F4A7C15
	buf := make([]byte, 1<<20)
	for written := 0; written < n; written += len(buf) {
		for i := 0; i+8 <= len(buf); i += 8 {
			x ^= x << 13
			x ^= x >> 7
			x ^= x << 17
			for j := 0; j < 8; j++ {
				buf[i+j] = byte(x >> (8 * j))
			}
		}
		if _, err := f.Write(buf); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLifeline(t *testing.T) {
	t.Run("the gateway exits when the lifeline closes", func(t *testing.T) {
		r := startRig(t, rigOptions{hosts: forgeHosts(nil, nil, false)})
		c := r.lifeline()
		select {
		case <-r.gw.Done():
			t.Fatal("stopped with the lifeline open")
		case <-time.After(50 * time.Millisecond):
		}
		_ = c.Close()
		select {
		case err := <-r.runErr:
			if err != nil {
				t.Errorf("Run = %v, want nil for a closed lifeline", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("still running after the lifeline closed")
		}
		if _, err := net.DialTimeout("tcp", r.gwAddr, 200*time.Millisecond); err == nil {
			t.Error("still listening for SSH")
		}
	})

	t.Run("the gateway exits when no lifeline arrives", func(t *testing.T) {
		r := startRig(t, rigOptions{
			hosts: forgeHosts(nil, nil, false),
			opts:  func(o *Options) { o.LifelineWait = 100 * time.Millisecond },
		})
		select {
		case err := <-r.runErr:
			if err == nil || !strings.Contains(err.Error(), "no lifeline") {
				t.Errorf("Run = %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("still running with no lifeline")
		}
	})

	t.Run("a second lifeline connection is refused", func(t *testing.T) {
		r := startRig(t, rigOptions{hosts: forgeHosts(nil, nil, false)})
		first := r.lifeline()
		second := r.lifeline()
		_ = second.SetReadDeadline(time.Now().Add(time.Second))
		if _, err := second.Read(make([]byte, 1)); err == nil {
			t.Fatal("data on the second lifeline")
		} else if ne, ok := err.(net.Error); ok && ne.Timeout() {
			t.Fatal("the second lifeline stayed open")
		}
		select {
		case <-r.gw.Done():
			t.Fatal("the refused second connection stopped the gateway")
		case <-time.After(100 * time.Millisecond):
		}
		// The first still holds it.
		_ = first.Close()
		select {
		case <-r.gw.Done():
		case <-time.After(2 * time.Second):
			t.Fatal("the first lifeline closing did not stop the gateway")
		}
	})

	t.Run("no settings in time", func(t *testing.T) {
		g := New(Options{LoadWait: 50 * time.Millisecond})
		dir, _ := os.MkdirTemp("", "gw")
		defer func() { _ = os.RemoveAll(dir) }()
		ln, err := ctlListen(filepath.Join(dir, "c.sock"))
		if err != nil {
			t.Fatal(err)
		}
		err = g.Run(context.Background(), ln)
		if err == nil || !strings.Contains(err.Error(), "no settings") {
			t.Errorf("Run = %v", err)
		}
	})
}

func TestSecondLoadIsRefused(t *testing.T) {
	r := startRig(t, rigOptions{hosts: forgeHosts(nil, nil, false)})
	r.lifeline()
	var out bytes.Buffer
	req := gitwire.LoadRequest{Version: gitwire.Version, Token: newToken(), PrivateKey: r.userKey}
	err := ctlSend(r.sock, mustJSON(req), &out)
	if err == nil || !strings.Contains(err.Error(), "already loaded") {
		t.Fatalf("second load: %v", err)
	}
	// The first token still works and the second never did.
	if _, err := r.dial("forge.test", 22); err != nil {
		t.Errorf("the first settings stopped working: %v", err)
	}
}

func TestLoadRefusesBadSettingsWithoutEchoingThem(t *testing.T) {
	_, pemText := newKey(t)
	good := func() gitwire.LoadRequest {
		return gitwire.LoadRequest{Version: gitwire.Version, Token: newToken(), PrivateKey: pemText,
			Hosts: []gitwire.Host{{Host: "github.com", Push: []string{"owner/app"}}}}
	}
	for name, edit := range map[string]func(*gitwire.LoadRequest){
		"wrong version":          func(r *gitwire.LoadRequest) { r.Version = 2 },
		"short token":            func(r *gitwire.LoadRequest) { r.Token = "short" },
		"token with a space":     func(r *gitwire.LoadRequest) { r.Token = strings.Repeat("a", 20) + " " + strings.Repeat("b", 20) },
		"no key":                 func(r *gitwire.LoadRequest) { r.PrivateKey = "" },
		"a key that is garbage":  func(r *gitwire.LoadRequest) { r.PrivateKey = "SECRET-NOT-A-KEY" },
		"a bad signing key":      func(r *gitwire.LoadRequest) { r.SigningKey = "SECRET-NOT-A-KEY" },
		"a host with no key":     func(r *gitwire.LoadRequest) { r.Hosts = []gitwire.Host{{Host: "git.example.com"}} },
		"a known forge on 2222":  func(r *gitwire.LoadRequest) { r.Hosts[0].Port = 2222 },
		"a bad host key":         func(r *gitwire.LoadRequest) { r.Hosts[0].HostKey = "ssh-ed25519 nope" },
		"a host key with option": func(r *gitwire.LoadRequest) { r.Hosts[0].HostKey = `command="id" ` + shippedLine(t, "github.com") },
		"a bad repository":       func(r *gitwire.LoadRequest) { r.Hosts[0].Push = []string{"../x"} },
		"a repeated host":        func(r *gitwire.LoadRequest) { r.Hosts = append(r.Hosts, r.Hosts[0]) },
		"a bad host name":        func(r *gitwire.LoadRequest) { r.Hosts[0].Host = "a b" },
	} {
		t.Run(name, func(t *testing.T) {
			req := good()
			edit(&req)
			g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0"})
			_, err := g.Load([]byte(mustJSON(req)))
			if err == nil {
				g.Close()
				t.Fatal("the settings were accepted")
			}
			for _, secret := range []string{"SECRET-NOT-A-KEY", req.Token, "PRIVATE KEY"} {
				if secret != "" && strings.Contains(err.Error(), secret) {
					t.Errorf("the error holds a secret: %v", err)
				}
			}
		})
	}
	t.Run("the good settings load", func(t *testing.T) {
		g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0"})
		defer g.Close()
		rep, err := g.Load([]byte(mustJSON(good())))
		if err != nil {
			t.Fatal(err)
		}
		lr := rep.(gitwire.LoadReply)
		if lr.Version != gitwire.Version || !strings.HasPrefix(lr.HostKey, "ssh-ed25519 ") || lr.SigningKey != "" {
			t.Errorf("reply = %+v", lr)
		}
	})
	t.Run("unknown fields are refused", func(t *testing.T) {
		g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0"})
		if _, err := g.Load([]byte(`{"version":1,"surprise":true}`)); err == nil {
			t.Fatal("accepted")
		}
	})
	t.Run("sign gives the signing public key", func(t *testing.T) {
		g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0"})
		defer g.Close()
		req := good()
		req.Sign, req.Email = true, "dave@example.com"
		rep, err := g.Load([]byte(mustJSON(req)))
		if err != nil {
			t.Fatal(err)
		}
		if got := rep.(gitwire.LoadReply).SigningKey; got != authorizedLine(mustPublic(t, pemText)) {
			t.Errorf("signing key = %q", got)
		}
	})
}
