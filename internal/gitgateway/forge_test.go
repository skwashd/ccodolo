package gitgateway

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/crypto/ssh"
)

// forge is an SSH server that stands in for GitHub: it takes one authorised
// key and runs the real git-upload-pack and git-receive-pack against bare
// repositories under root. It records what it was asked, so a test can check
// that the gateway sent a command it built and not the client's.
type forge struct {
	ln      net.Listener
	root    string
	signer  ssh.Signer
	allowed ssh.PublicKey
	fold    bool         // lower case the path, as the large forges do
	active  atomic.Int32 // connections now open

	mu       sync.Mutex
	commands []string
	users    []string
	keys     []string // fingerprints that tried to sign in
	protos   []string
}

func genKey() (ssh.Signer, string, error) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, "", err
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		return nil, "", err
	}
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, "", err
	}
	return signer, string(pemEncode(blk)), nil
}

func newKey(t testing.TB) (ssh.Signer, string) {
	t.Helper()
	s, p, err := genKey()
	if err != nil {
		t.Fatal(err)
	}
	return s, p
}

func newForge(t testing.TB, allowed ssh.PublicKey) *forge {
	t.Helper()
	hk, _ := newKey(t)
	f := &forge{root: t.TempDir(), signer: hk, allowed: allowed}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f.ln = ln
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go f.handle(c)
		}
	}()
	return f
}

func (f *forge) hostKeyLine() string { return authorizedLine(f.signer.PublicKey()) }

func (f *forge) record(field *[]string, v string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*field = append(*field, v)
}

func (f *forge) snapshot() (commands, users, keys, protos []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.commands...), append([]string(nil), f.users...),
		append([]string(nil), f.keys...), append([]string(nil), f.protos...)
}

var forgeCommand = regexp.MustCompile(`^(git-upload-pack|git-receive-pack) '(/?[A-Za-z0-9._/-]+)'$`)

func (f *forge) handle(c net.Conn) {
	f.active.Add(1)
	defer f.active.Add(-1)
	defer func() { _ = c.Close() }()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(m ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			f.record(&f.keys, ssh.FingerprintSHA256(k))
			f.record(&f.users, m.User())
			if bytes.Equal(k.Marshal(), f.allowed.Marshal()) {
				return nil, nil
			}
			return nil, io.ErrUnexpectedEOF
		},
	}
	cfg.AddHostKey(f.signer)
	sc, chans, reqs, err := ssh.NewServerConn(c, cfg)
	if err != nil {
		return
	}
	defer func() { _ = sc.Close() }()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "no")
			continue
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			continue
		}
		go f.session(ch, creqs)
	}
}

func (f *forge) session(ch ssh.Channel, reqs <-chan *ssh.Request) {
	defer func() { _ = ch.Close() }()
	proto := ""
	for r := range reqs {
		switch r.Type {
		case "env":
			var p struct{ Name, Value string }
			_ = ssh.Unmarshal(r.Payload, &p)
			if p.Name == "GIT_PROTOCOL" {
				proto = p.Value
				f.record(&f.protos, p.Value)
			}
			reply(r, p.Name == "GIT_PROTOCOL")
		case "exec":
			var p struct{ Command string }
			_ = ssh.Unmarshal(r.Payload, &p)
			f.record(&f.commands, p.Command)
			m := forgeCommand.FindStringSubmatch(p.Command)
			if m == nil {
				reply(r, true)
				_, _ = io.WriteString(ch.Stderr(), "forge: bad command\n")
				sendExit(ch, 127)
				return
			}
			reply(r, true)
			sendExit(ch, f.run(ch, m[1], m[2], proto))
			return
		default:
			reply(r, false)
		}
	}
}

func (f *forge) run(ch ssh.Channel, prog, path, proto string) int {
	if f.fold {
		path = strings.ToLower(path)
	}
	dir := filepath.Join(f.root, filepath.Clean("/"+path))
	cmd := exec.Command("git", strings.TrimPrefix(prog, "git-"), dir)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + f.root, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if proto != "" {
		cmd.Env = append(cmd.Env, "GIT_PROTOCOL="+proto)
	}
	cmd.Stdout = ch
	cmd.Stderr = ch.Stderr()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return 1
	}
	go func() {
		_, _ = io.Copy(stdin, ch)
		_ = stdin.Close()
	}()
	if err := cmd.Run(); err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return ee.ExitCode()
		}
		return 1
	}
	return 0
}
