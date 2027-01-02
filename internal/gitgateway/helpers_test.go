package gitgateway

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/gitwire"
)

func pemEncode(b *pem.Block) []byte { return pem.EncodeToMemory(b) }

// TestMain lets the test binary stand in for ssh: git runs it as
// GIT_SSH_COMMAND, and it dials the gateway the way the agent's ProxyCommand
// and ssh do.
// helperDir holds the built ccodolo-ssh-sign. Only the Linux tests build it, and
// TestMain removes it.
var helperDir string

func TestMain(m *testing.M) {
	if os.Getenv("CCODOLO_TEST_SSH_HELPER") == "1" {
		os.Exit(sshHelper(os.Args[1:]))
	}
	code := m.Run()
	if helperDir != "" {
		_ = os.RemoveAll(helperDir)
	}
	os.Exit(code)
}

// sshHelper reads the arguments git gives ssh: options, [user@]host, command.
func sshHelper(args []string) int {
	var user, host, command string
	port := "22"
	i := 0
	for ; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o" || a == "-i" || a == "-F" || a == "-l":
			i++
		case a == "-p":
			i++
			port = args[i]
		case strings.HasPrefix(a, "-"):
		default:
			host = a
			if u, h, ok := strings.Cut(a, "@"); ok {
				user, host = u, h
			}
			command = strings.Join(args[i+1:], " ")
			i = len(args)
		}
	}
	conn, err := net.Dial("tcp", os.Getenv("CCODOLO_TEST_GW"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper:", err)
		return 255
	}
	defer func() { _ = conn.Close() }()
	if _, err := fmt.Fprintf(conn, "%s %s %s\n", os.Getenv("CCODOLO_TEST_TOKEN"), host, port); err != nil {
		return 255
	}
	hk, _, _, _, err := ssh.ParseAuthorizedKey([]byte(os.Getenv("CCODOLO_TEST_HOSTKEY")))
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: host key")
		return 255
	}
	cfg := &ssh.ClientConfig{User: user, HostKeyCallback: ssh.FixedHostKey(hk)}
	if os.Getenv("CCODOLO_TEST_OFFER_KEY") == "1" {
		_, pemText, _ := genKey()
		s, _ := ssh.ParsePrivateKey([]byte(pemText))
		cfg.Auth = []ssh.AuthMethod{ssh.PublicKeys(s)}
	}
	cc, chans, reqs, err := ssh.NewClientConn(conn, host, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "helper: handshake failed")
		return 255
	}
	client := ssh.NewClient(cc, chans, reqs)
	return runSession(client, command, os.Getenv("GIT_PROTOCOL"), os.Stdin, os.Stdout, os.Stderr)
}

func runSession(client *ssh.Client, command, proto string, in io.Reader, out, errw io.Writer) int {
	sess, err := client.NewSession()
	if err != nil {
		return 255
	}
	if proto != "" {
		_ = sess.Setenv("GIT_PROTOCOL", proto)
	}
	stdin, _ := sess.StdinPipe()
	stdout, _ := sess.StdoutPipe()
	stderr, _ := sess.StderrPipe()
	if err := sess.Start(command); err != nil {
		return 255
	}
	go func() { _, _ = io.Copy(stdin, in); _ = stdin.Close() }()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(out, stdout); done <- struct{}{} }()
	go func() { _, _ = io.Copy(errw, stderr); done <- struct{}{} }()
	werr := sess.Wait()
	<-done
	<-done
	if werr == nil {
		return 0
	}
	if ee, ok := werr.(*ssh.ExitError); ok {
		return ee.ExitStatus()
	}
	return 255
}

// rig is a gateway loaded with settings, a forge behind it, and what a test
// needs to run git through it.
type rig struct {
	t       *testing.T
	gw      *Gateway
	forge   *forge
	token   string
	hostPub string
	logs    *syncBuffer
	reply   gitwire.LoadReply
	userKey string // PEM of the key the gateway holds
	gwAddr  string
	sock    string
	runErr  chan error
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

type rigOptions struct {
	hosts     func(forge *forge) []gitwire.Host
	opts      func(*Options)
	forgeFold bool
	edit      func(*gitwire.LoadRequest)
}

func newToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

func startRig(t *testing.T, ro rigOptions) *rig {
	t.Helper()
	userSigner, userPEM := newKey(t)
	f := newForge(t, userSigner.PublicKey())
	f.fold = ro.forgeFold
	r := &rig{t: t, forge: f, token: newToken(), logs: &syncBuffer{}, userKey: userPEM}

	o := Options{
		SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0",
		Log: r.logs,
		Dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, f.ln.Addr().String())
		},
	}
	if ro.opts != nil {
		ro.opts(&o)
	}
	r.gw = New(o)
	dir, err := os.MkdirTemp("", "gw")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	r.sock = filepath.Join(dir, "c.sock")
	ln, err := ctlsock.Listen(r.sock)
	if err != nil {
		t.Fatal(err)
	}
	r.runErr = make(chan error, 1)
	go func() { r.runErr <- r.gw.Run(context.Background(), ln) }()
	t.Cleanup(r.gw.Close)

	req := gitwire.LoadRequest{Version: gitwire.Version, Token: r.token, PrivateKey: userPEM, Hosts: ro.hosts(f)}
	if ro.edit != nil {
		ro.edit(&req)
	}
	r.reply = r.load(req)
	r.hostPub = r.reply.HostKey
	r.gwAddr = r.gw.SSHAddr().String()
	return r
}

func (r *rig) load(req gitwire.LoadRequest) gitwire.LoadReply {
	r.t.Helper()
	var out bytes.Buffer
	if err := ctlsock.Send(context.Background(), r.sock, strings.NewReader(mustJSON(req)), &out); err != nil {
		r.t.Fatalf("load: %v", err)
	}
	var rep gitwire.LoadReply
	if err := jsonUnmarshal(out.Bytes(), &rep); err != nil {
		r.t.Fatal(err)
	}
	return rep
}

// lifeline opens the connection the agent container would hold.
func (r *rig) lifeline() net.Conn {
	r.t.Helper()
	c, err := net.Dial("tcp", r.gw.LifelineAddr().String())
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = c.Close() })
	return c
}

// dial opens an agent connection past the token line and handshake.
func (r *rig) dial(host string, port int) (*ssh.Client, error) {
	return r.dialToken(r.token, host, port)
}

func (r *rig) dialToken(token, host string, port int) (*ssh.Client, error) {
	conn, err := net.Dial("tcp", r.gwAddr)
	if err != nil {
		return nil, err
	}
	if _, err := fmt.Fprintf(conn, "%s %s %d\n", token, host, port); err != nil {
		return nil, err
	}
	hk, _, _, _, _ := ssh.ParseAuthorizedKey([]byte(r.hostPub))
	cc, chans, reqs, err := ssh.NewClientConn(conn, host, &ssh.ClientConfig{User: "git", HostKeyCallback: ssh.FixedHostKey(hk), Timeout: 5 * time.Second})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	c := ssh.NewClient(cc, chans, reqs)
	r.t.Cleanup(func() { _ = c.Close() })
	return c, nil
}

// exec runs one command string through the gateway as a raw SSH client.
func (r *rig) exec(host string, command string) (stdout, stderr string, status int) {
	r.t.Helper()
	c, err := r.dial(host, 22)
	if err != nil {
		r.t.Fatal(err)
	}
	var o, e bytes.Buffer
	status = runSession(c, command, "", strings.NewReader(""), &o, &e)
	return o.String(), e.String(), status
}

// git runs git with the test binary as its ssh.
func (r *rig) git(dir string, extraEnv []string, args ...string) (string, error) {
	r.t.Helper()
	return r.gitToken(r.token, dir, extraEnv, args...)
}

func (r *rig) gitToken(token, dir string, extraEnv []string, args ...string) (string, error) {
	r.t.Helper()
	self, err := os.Executable()
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(plainGitEnv(r.t),
		"GIT_SSH_COMMAND="+self, "GIT_SSH_VARIANT=ssh",
		"CCODOLO_TEST_SSH_HELPER=1", "CCODOLO_TEST_GW="+r.gwAddr,
		"CCODOLO_TEST_TOKEN="+token, "CCODOLO_TEST_HOSTKEY="+r.hostPub)
	cmd.Env = append(cmd.Env, extraEnv...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func plainGitEnv(t testing.TB) []string {
	return []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
}

func runGit(t testing.TB, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = plainGitEnv(t)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// seedRepo makes a bare repository on the forge, with one commit on main
// holding the files given (name to content).
func (f *forge) seedRepo(t testing.TB, name string, files map[string]string) {
	t.Helper()
	bare := filepath.Join(f.root, filepath.FromSlash(name)+".git")
	if err := os.MkdirAll(bare, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, bare, "init", "--bare", "-b", "main")
	work := t.TempDir()
	runGit(t, work, "init", "-b", "main")
	for n, c := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, n)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, n), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit(t, work, "add", ".")
	runGit(t, work, "commit", "-m", "seed")
	runGit(t, work, "push", bare, "main")
}

func mustJSON(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(b)
}

func jsonUnmarshal(b []byte, v any) error { return json.Unmarshal(b, v) }

func lookPath(p string) (string, error) { return exec.LookPath(p) }

func ctlListen(path string) (net.Listener, error) { return ctlsock.Listen(path) }

func ctlSend(sock, doc string, out io.Writer) error {
	return ctlsock.Send(context.Background(), sock, strings.NewReader(doc), out)
}

// shipped returns a shipped host key line for host, "type base64".
func shippedLine(t *testing.T, host string) string {
	t.Helper()
	keys, err := ShippedHostKeys()
	if err != nil {
		t.Fatal(err)
	}
	return authorizedLine(keys[host][0])
}

func execGit(t testing.TB, dir string, args ...string) *exec.Cmd {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = plainGitEnv(t)
	return cmd
}
