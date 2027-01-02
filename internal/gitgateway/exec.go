package gitgateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/gitrules"
)

var userRegexp = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// runExec decides one command and, if it is allowed, runs it at the forge.
// It tells the client what happened and sends the exit status.
func (g *Gateway) runExec(ch ssh.Channel, user string, t target, command, proto string) {
	refuse := func(e Entry, msg string) {
		e.Result, e.Reason = ResultRefused, firstNonEmpty(e.Reason, "not allowed")
		g.log.write(e)
		_, _ = io.WriteString(ch.Stderr(), msg)
		sendExit(ch, 1)
	}

	if t.sign {
		refuse(Entry{Action: "sign", Reason: "signing is not available yet"},
			"ccodolo: signing is not available yet.\n")
		return
	}
	cmd, err := ParseCommand(command)
	switch {
	case errors.Is(err, ErrLFS):
		refuse(Entry{Action: "lfs", Host: t.address(), Reason: "git lfs over ssh"},
			"ccodolo: Git LFS over SSH is not allowed, because it hands out a token that skips the repository rules.\n"+
				"Do not try another route. Use an HTTPS LFS URL, if the project allows it.\n")
		return
	case err != nil:
		refuse(Entry{Action: "command", Host: t.address(), Reason: "not a git fetch or push"},
			"ccodolo: only git fetch and push of an allowed repository can run here.\n")
		return
	}
	action := cmd.Service.Action()
	entry := Entry{Action: action, Host: t.address()}

	rule := g.set.rules.Lookup(t.address())
	if rule == nil {
		entry.Reason = "host is not listed"
		refuse(entry, fmt.Sprintf("ccodolo: the host %s is not allowed for this project.\n"+
			"Do not try another route. Ask the user to add it to [[git.hosts]].\n", t.address()))
		return
	}
	known := gitrules.KnownForge(rule.Address())
	repo := gitrules.NormalizeRepository(known, cmd.Path)
	if gitrules.CheckRepository(repo) != "" {
		entry.Reason = "not a valid repository name"
		refuse(entry, "ccodolo: that is not a repository name that can be allowed.\n")
		return
	}
	entry.Repository = repo

	read, write, viaPublic := g.set.rules.Access(t.address(), cmd.Path)
	allowed, reason := false, "not listed"
	switch cmd.Service {
	case ReceivePack:
		allowed = write
		if read && !write {
			reason = "listed for fetch only"
		}
	case UploadPack:
		allowed, reason = read, "not listed"
		if viaPublic {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			public := g.o.Public != nil && g.o.Public.IsPublic(ctx, rule.Name, repo)
			cancel()
			allowed = public
			reason = "not a public repository"
		}
	}
	if !allowed {
		entry.Reason = reason
		if cmd.Service == ReceivePack {
			refuse(entry, fmt.Sprintf("ccodolo: pushing to %s is not allowed for this project.\n"+
				"Do not try another route. Ask the user to add it to push in [[git.hosts]].\n", repo))
			return
		}
		refuse(entry, fmt.Sprintf("ccodolo: fetching from %s is not allowed for this project.\n"+
			"Do not try another route. Ask the user to add it to fetch in [[git.hosts]].\n", repo))
		return
	}
	if len(user) > maxUserLength || !userRegexp.MatchString(user) {
		entry.Reason = "bad user name"
		refuse(entry, "ccodolo: that user name is not allowed.\n")
		return
	}
	upstream, err := UpstreamCommand(Command{Service: cmd.Service, Path: cmd.Path})
	if err != nil {
		entry.Reason = "path cannot be sent"
		refuse(entry, "ccodolo: that is not a repository name that can be allowed.\n")
		return
	}

	pins := g.set.pins[lower(rule.Address())]
	var mismatch bool
	client, err := g.dialUpstream(rule, user, pins, &mismatch)
	if err != nil {
		entry.Reason = "could not connect to the forge"
		msg := fmt.Sprintf("ccodolo: could not connect to %s.\n", rule.Address())
		if mismatch {
			entry.Reason = "host key is not the pinned key"
			msg = fmt.Sprintf("ccodolo: the host key of %s is not the pinned key, so the connection was refused.\n", rule.Address())
		}
		refuse(entry, msg)
		return
	}
	defer func() { _ = client.Close() }()

	entry.Result = ResultAllowed
	g.log.write(entry)
	status := relay(ch, client, upstream, proto)
	sendExit(ch, status)
}

func lower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// dialUpstream connects to the forge with the real key. The host key must be
// one of the pinned ones: there is no trust on first use, and the algorithms
// offered are the pinned types only.
func (g *Gateway) dialUpstream(rule *gitrules.Host, user string, pins []ssh.PublicKey, mismatch *bool) (*ssh.Client, error) {
	if len(pins) == 0 {
		return nil, errors.New("no pinned host key")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	addr := net.JoinHostPort(rule.Name, strconv.Itoa(rule.EffectivePort()))
	conn, err := g.o.Dial(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	cfg := &ssh.ClientConfig{
		User:              user,
		Auth:              []ssh.AuthMethod{ssh.PublicKeys(g.set.signer)},
		HostKeyCallback:   hostKeyCallback(pins, mismatch),
		HostKeyAlgorithms: hostKeyAlgorithms(pins),
		ClientVersion:     "SSH-2.0-ccodolo-gateway",
	}
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	cc, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return ssh.NewClient(cc, chans, reqs), nil
}

// relay runs command at the forge and joins the two sides: standard input
// goes up, standard output and standard error come back, and a half close
// goes both ways. Nothing is held in memory beyond one copy buffer, so a
// large push or clone streams. It returns the exit status to give the client.
func relay(ch ssh.Channel, client *ssh.Client, command, proto string) int {
	sess, err := client.NewSession()
	if err != nil {
		_, _ = io.WriteString(ch.Stderr(), "ccodolo: could not start the command at the forge.\n")
		return 1
	}
	defer func() { _ = sess.Close() }()
	if proto != "" {
		// A forge that does not take it still serves protocol version 0.
		_ = sess.Setenv("GIT_PROTOCOL", proto)
	}
	stdin, err1 := sess.StdinPipe()
	stdout, err2 := sess.StdoutPipe()
	stderr, err3 := sess.StderrPipe()
	if err1 != nil || err2 != nil || err3 != nil {
		return 1
	}
	if err := sess.Start(command); err != nil {
		_, _ = io.WriteString(ch.Stderr(), "ccodolo: could not start the command at the forge.\n")
		return 1
	}
	// Up: when the client has no more to send, say so to the forge.
	go func() {
		_, _ = io.Copy(stdin, ch)
		_ = stdin.Close()
	}()
	var out sync.WaitGroup
	out.Add(2)
	go func() { defer out.Done(); _, _ = io.Copy(ch, stdout) }()
	go func() { defer out.Done(); _, _ = io.Copy(ch.Stderr(), stderr) }()

	werr := sess.Wait()
	out.Wait()
	var exit *ssh.ExitError
	switch {
	case werr == nil:
		return 0
	case errors.As(werr, &exit):
		return exit.ExitStatus()
	default:
		return 1
	}
}
