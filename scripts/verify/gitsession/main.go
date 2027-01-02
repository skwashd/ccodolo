// Command gitsession starts the git gateway of a session the way a launch
// does, for scripts/verify.sh container, and leaves it running. It uses the
// real argv builders of internal/docker, so the container checks exercise what
// a launch runs. It never starts an agent: the script does that with the
// output.
//
//	gitsession keygen <dir>
//	    writes <dir>/key (an OpenSSH private key, mode 0600) and <dir>/key.pub.
//	gitsession start <flags>
//	    -runtime docker  -image IMAGE  -dir DIR  -key KEYFILE  -email ADDRESS
//	    -host NAME -hostkey "ssh-ed25519 AAAA..."  -push REPO,REPO  -fetch REPO,REPO
//	    starts the network and the gateway, and writes DIR/session.sh, which
//	    the script sources (NETWORK, GATEWAY), and DIR/agent.env, which is a
//	    docker --env-file for the agent container: the lifeline, the gateway,
//	    its host key, the session token and git's settings. The token is in a
//	    file here because this is a test: ccodolo itself never writes it down.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/pem"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/gitkey"
	"github.com/skwashd/ccodolo/internal/gitwire"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: gitsession keygen <dir> | start <flags>")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		if len(os.Args) != 3 {
			err = fmt.Errorf("usage: gitsession keygen <dir>")
		} else {
			err = keygen(os.Args[2])
		}
	case "start":
		err = start(os.Args[2:])
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "gitsession:", err)
		os.Exit(1)
	}
}

func keygen(dir string) error {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	block, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return err
	}
	sp, err := ssh.NewPublicKey(pub)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "key"), pem.EncodeToMemory(block), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "key.pub"), ssh.MarshalAuthorizedKey(sp), 0o644)
}

func split(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

func start(args []string) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	runtime := fs.String("runtime", "docker", "docker or apple")
	image := fs.String("image", "", "gateway image")
	dir := fs.String("dir", "", "output directory")
	keyFile := fs.String("key", "", "private key file")
	email := fs.String("email", "dave@example.com", "commit address")
	host := fs.String("host", "forge", "forge host name")
	hostKey := fs.String("hostkey", "", "forge host key")
	push := fs.String("push", "", "repositories to push to")
	fetch := fs.String("fetch", "", "repositories to fetch")
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, err := docker.ParseRuntime(*runtime)
	if err != nil {
		return err
	}
	ctx := context.Background()
	key, err := gitkey.Load(ctx, *keyFile, nil)
	if err != nil {
		return err
	}
	defer key.Zero()

	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return err
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	id, err := docker.NewSessionID(nil)
	if err != nil {
		return err
	}
	logDir := filepath.Join(*dir, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(logDir, 0o777); err != nil { //nolint:gosec // a test directory the gateway's user must write
		return err
	}
	doc, err := gitwire.EncodeLoad(gitwire.LoadRequest{
		Version: gitwire.Version, Token: token, Sign: true, Email: *email,
		Hosts: []gitwire.Host{{Host: *host, HostKey: *hostKey, Push: split(*push), Fetch: split(*fetch)}},
	}, key.PrivatePEM(), nil)
	if err != nil {
		return err
	}
	defer clear(doc)

	s, err := docker.NewBackend(rt).StartGit(ctx, docker.GitSessionSpec{ID: id, Image: *image, LogDir: logDir, Doc: doc})
	if err != nil {
		return err
	}
	extras := s.RunExtras(token)
	env, err := gitenv.Env(nil, nil, &gitenv.Settings{Name: "Dave Example", Email: *email, Sign: true, PublicKey: s.Reply.SigningKey})
	if err != nil {
		return err
	}
	var lines []string
	lines = append(lines, extras.Env...)
	for _, v := range extras.Secrets {
		lines = append(lines, v.Name+"="+v.Value)
	}
	for k, v := range env {
		lines = append(lines, k+"="+v)
	}
	sort.Strings(lines)
	if err := os.WriteFile(filepath.Join(*dir, "agent.env"), []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return err
	}
	session := fmt.Sprintf("NETWORK=%s\nGATEWAY=%s\nTOKEN=%s\n", s.Network, s.Gateway, token)
	return os.WriteFile(filepath.Join(*dir, "session.sh"), []byte(session), 0o600)
}
