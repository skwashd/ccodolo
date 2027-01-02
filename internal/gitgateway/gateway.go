// Package gitgateway is the program that holds the user's SSH key for the
// agent. The agent's SSH connection ends here: the gateway reads the git
// command, checks the repository against the rules, and only then opens its
// own connection to the forge with the real key.
//
// It is a security boundary. It parses strictly, refuses by default, and
// never passes the client's command on: it builds a new one from the parsed
// parts. A token, a key or the raw command never reaches a log or an error.
package gitgateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/lifeline"
	"github.com/skwashd/ccodolo/internal/logline"
)

// Options are the parts of a Gateway that tests change. The zero value is the
// production setting, except Log and Public, which production sets.
type Options struct {
	// SSHAddr and LifelineAddr are listen addresses. Empty means ":2222"
	// and ":7000".
	SSHAddr      string
	LifelineAddr string
	// LifelineWait is how long a loaded gateway waits for the lifeline, and
	// LoadWait how long a new one waits for its settings. Zero means two
	// minutes each.
	LifelineWait time.Duration
	LoadWait     time.Duration
	// TokenTimeout is how long a new connection has to send its token line.
	// Zero means five seconds.
	TokenTimeout time.Duration
	// HandshakeTimeout limits the SSH handshake, in both directions. Zero
	// means ten seconds.
	HandshakeTimeout time.Duration
	// Dial opens the connection to a forge. Nil dials TCP with a fifteen
	// second timeout.
	Dial func(ctx context.Context, network, address string) (net.Conn, error)
	// Public checks a repository for a host with public = true. Nil
	// means every check says no.
	Public PublicChecker
	// Log receives one JSON line per decision. Nil logs nothing.
	Log io.Writer
	// Now is the clock for log lines. Nil means time.Now.
	Now func() time.Time
	// Session is the session id that each line of the log carries. LogSize is
	// how many bytes the log file already holds.
	Session string
	LogSize int64
	// CacheDir is where the copy of the bad site and repository lists is, read only. Empty
	// means a load that names lists is refused.
	CacheDir string
}

const (
	maxConns        = 64
	maxSessions     = 16
	maxUserLength   = 64
	maxGitProtocol  = 64
	defaultWait     = 2 * time.Minute
	defaultTokenTTL = 5 * time.Second
	defaultShake    = 10 * time.Second
)

// Gateway is one session's gateway. Make it with New, then give it its
// settings with Load, which starts it.
type Gateway struct {
	o   Options
	log *logger

	mu      sync.Mutex
	loaded  bool
	set     *Settings
	srvCfg  *ssh.ServerConfig
	sshLn   net.Listener
	lifeLn  net.Listener
	life    *lifeline.Holder
	conns   map[net.Conn]struct{}
	slots   chan struct{}
	timer   *time.Timer
	doneErr error

	done     chan struct{}
	doneOnce sync.Once
}

// New returns a gateway that listens on nothing until Load.
func New(o Options) *Gateway {
	if o.SSHAddr == "" {
		o.SSHAddr = ":" + strconv.Itoa(gitwire.SSHPort)
	}
	if o.LifelineAddr == "" {
		o.LifelineAddr = ":" + strconv.Itoa(gitwire.LifelinePort)
	}
	if o.LifelineWait == 0 {
		o.LifelineWait = defaultWait
	}
	if o.LoadWait == 0 {
		o.LoadWait = defaultWait
	}
	if o.TokenTimeout == 0 {
		o.TokenTimeout = defaultTokenTTL
	}
	if o.HandshakeTimeout == 0 {
		o.HandshakeTimeout = defaultShake
	}
	if o.Dial == nil {
		d := &net.Dialer{Timeout: 15 * time.Second}
		o.Dial = d.DialContext
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Gateway{
		o:     o,
		log:   newLogger(o.Log, logline.Options{Session: o.Session, Now: o.Now, Size: o.LogSize}),
		life:  lifeline.New(),
		conns: make(map[net.Conn]struct{}),
		slots: make(chan struct{}, maxConns),
		done:  make(chan struct{}),
	}
}

// finish ends the gateway, once. err is why, nil for a lifeline that closed.
func (g *Gateway) finish(err error) {
	g.doneOnce.Do(func() {
		g.mu.Lock()
		g.doneErr = err
		for _, ln := range []net.Listener{g.sshLn, g.lifeLn} {
			if ln != nil {
				_ = ln.Close()
			}
		}
		for c := range g.conns {
			_ = c.Close()
		}
		g.life.Close()
		if g.timer != nil {
			g.timer.Stop()
		}
		close(g.done)
		g.mu.Unlock()
		g.log.close()
	})
}

// Close stops the gateway and closes every connection.
func (g *Gateway) Close() { g.finish(nil) }

// Done is closed when the gateway has stopped.
func (g *Gateway) Done() <-chan struct{} { return g.done }

// Err is why the gateway stopped, nil when the lifeline closed. It is only
// meaningful after Done.
func (g *Gateway) Err() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.doneErr
}

// SSHAddr is where the agent's connections arrive, once loaded.
func (g *Gateway) SSHAddr() net.Addr {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.sshLn == nil {
		return nil
	}
	return g.sshLn.Addr()
}

// LifelineAddr is where the lifeline connects, once loaded.
func (g *Gateway) LifelineAddr() net.Addr {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.lifeLn == nil {
		return nil
	}
	return g.lifeLn.Addr()
}

// Run serves the control socket on ln until the gateway stops. It returns nil
// when the lifeline closed, and an error when the settings never came or were
// refused, when the lifeline never came, or when ctx ended.
func (g *Gateway) Run(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	loadTimer := time.AfterFunc(g.o.LoadWait, func() {
		g.mu.Lock()
		loaded := g.loaded
		g.mu.Unlock()
		if !loaded {
			g.finish(fmt.Errorf("no settings arrived in %s", g.o.LoadWait))
		}
	})
	defer loadTimer.Stop()
	if g.log != nil && g.log.w != nil {
		go g.log.w.Run(ctx)
	}
	ctlErr := make(chan error, 1)
	go func() { ctlErr <- ctlsock.Serve(ctx, ln, g.Load) }()
	select {
	case err := <-ctlErr:
		// Any error ends the gateway, the context's included: Run would
		// otherwise wait for a done that nothing closes.
		if err != nil {
			g.finish(err)
		}
	case <-g.done:
	case <-ctx.Done():
		g.finish(ctx.Err())
	}
	<-g.done
	return g.Err()
}

// Load is the ctlsock.Handler: it checks the document, starts the listeners
// and the lifeline timer, and returns the reply. A second call is refused.
func (g *Gateway) Load(doc []byte) (any, error) {
	g.mu.Lock()
	if g.loaded {
		g.mu.Unlock()
		return nil, errors.New("the settings are already loaded")
	}
	g.loaded = true
	g.mu.Unlock()

	var req gitwire.LoadRequest
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	// The library's messages can quote the document, which holds a key.
	if err := dec.Decode(&req); err != nil || dec.More() {
		return nil, errors.New("the settings are not a document of the form this gateway reads")
	}
	set, err := NewSettings(&req)
	if err != nil {
		return nil, err
	}
	if req.Lists != nil {
		names := make([]string, len(req.Hosts))
		for i, h := range req.Hosts {
			names[i] = h.Host
		}
		// The gateway uses only the repositories, so it keeps only those: its memory is small and
		// does not grow with the hosts of the lists. The version is that of the whole copy.
		lists, err := req.Lists.LoadRepositories(g.o.CacheDir, names)
		if err != nil {
			return nil, fmt.Errorf("the lists were refused: %w", err)
		}
		set.lists = lists
	}
	sshLn, err := net.Listen("tcp", g.o.SSHAddr)
	if err != nil {
		return nil, errors.New("could not listen for SSH")
	}
	lifeLn, err := net.Listen("tcp", g.o.LifelineAddr)
	if err != nil {
		_ = sshLn.Close()
		return nil, errors.New("could not listen for the lifeline")
	}
	cfg := &ssh.ServerConfig{NoClientAuth: true, ServerVersion: "SSH-2.0-ccodolo-gateway"}
	cfg.AddHostKey(set.hostKey)

	g.mu.Lock()
	select {
	case <-g.done:
		// Stopped while the settings were checked: start nothing.
		g.mu.Unlock()
		_ = sshLn.Close()
		_ = lifeLn.Close()
		return nil, errors.New("the gateway has stopped")
	default:
	}
	g.set, g.srvCfg, g.sshLn, g.lifeLn = set, cfg, sshLn, lifeLn
	g.timer = time.AfterFunc(g.o.LifelineWait, func() {
		if !g.life.Held() {
			g.finish(fmt.Errorf("no lifeline connection arrived in %s", g.o.LifelineWait))
		}
	})
	g.mu.Unlock()
	go g.acceptSSH(sshLn)
	for _, line := range set.lists.LogLines("loaded") {
		g.log.event(line)
	}
	go func() {
		// The gateway stops when the held connection ends. See
		// internal/lifeline for why the port has no token.
		g.life.Serve(lifeLn)
	}()
	go func() {
		<-g.life.Done()
		g.finish(nil)
	}()
	return gitwire.LoadReply{Version: gitwire.Version, HostKey: set.hostPub, SigningKey: set.signPub}, nil
}

func (g *Gateway) acceptSSH(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		select {
		case g.slots <- struct{}{}:
		default:
			_ = c.Close()
			continue
		}
		g.mu.Lock()
		g.conns[c] = struct{}{}
		g.mu.Unlock()
		go func() {
			defer func() {
				<-g.slots
				g.mu.Lock()
				delete(g.conns, c)
				g.mu.Unlock()
			}()
			g.handle(c)
		}()
	}
}

// target is what the token line asked for.
type target struct {
	host string // as the agent wrote it, checked
	port int
	sign bool
}

func (t target) address() string {
	if t.port == 22 {
		return t.host
	}
	return net.JoinHostPort(t.host, strconv.Itoa(t.port))
}

// readTokenLine reads "<token> <host> <port>\n" one byte at a time, so no byte
// of the SSH handshake that follows is taken from the connection.
func (g *Gateway) readTokenLine(c net.Conn) (string, bool) {
	_ = c.SetReadDeadline(time.Now().Add(g.o.TokenTimeout))
	defer func() { _ = c.SetReadDeadline(time.Time{}) }()
	buf := make([]byte, 0, 128)
	one := make([]byte, 1)
	for len(buf) <= gitwire.MaxTokenLine {
		if _, err := io.ReadFull(c, one); err != nil {
			return "", false
		}
		if one[0] == '\n' {
			return string(buf), true
		}
		buf = append(buf, one[0])
	}
	return "", false
}

func (g *Gateway) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	line, ok := g.readTokenLine(conn)
	if !ok {
		g.log.write(Entry{Action: "connect", Result: ResultRefused, Reason: "no token line"})
		return
	}
	parts := strings.Split(line, " ")
	if len(parts) != 3 || !g.set.checkToken(parts[0]) {
		// Closing at once ends both directions, so the client stops
		// instead of waiting for a handshake.
		g.log.write(Entry{Action: "connect", Result: ResultRefused, Reason: "bad token"})
		return
	}
	port, perr := strconv.Atoi(parts[2])
	if !validHostName(parts[1]) || perr != nil || port < 1 || port > 65535 || strconv.Itoa(port) != parts[2] {
		g.log.write(Entry{Action: "connect", Result: ResultRefused, Reason: "bad host or port"})
		return
	}
	t := target{host: parts[1], port: port}
	if strings.EqualFold(t.host, gitwire.SignHost) {
		t.sign = true
	}

	_ = conn.SetDeadline(time.Now().Add(g.o.HandshakeTimeout))
	sconn, chans, reqs, err := ssh.NewServerConn(conn, g.srvCfg)
	if err != nil {
		g.log.write(Entry{Action: "connect", Result: ResultRefused, Reason: "handshake failed"})
		return
	}
	_ = conn.SetDeadline(time.Time{})
	defer func() { _ = sconn.Close() }()
	go ssh.DiscardRequests(reqs)

	var sessions sync.WaitGroup
	var open int
	var openMu sync.Mutex
	for nc := range chans {
		if nc.ChannelType() != "session" {
			g.log.write(Entry{Action: "channel", Result: ResultRefused, Reason: "only session channels are allowed"})
			_ = nc.Reject(ssh.UnknownChannelType, "only git over a session is allowed")
			continue
		}
		openMu.Lock()
		full := open >= maxSessions
		if !full {
			open++
		}
		openMu.Unlock()
		if full {
			_ = nc.Reject(ssh.ResourceShortage, "too many sessions")
			continue
		}
		sessions.Add(1)
		go func() {
			defer sessions.Done()
			defer func() { openMu.Lock(); open--; openMu.Unlock() }()
			g.session(nc, sconn, t)
		}()
	}
	sessions.Wait()
}

func validProtocol(v string) bool {
	if v == "" || len(v) > maxGitProtocol {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if !alnum(c) && !strings.ContainsRune("=:_.-", rune(c)) {
			return false
		}
	}
	return true
}

func alnum(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func reply(r *ssh.Request, ok bool) {
	if r.WantReply {
		_ = r.Reply(ok, nil)
	}
}

// session serves one session channel. It runs at most one exec.
func (g *Gateway) session(nc ssh.NewChannel, sconn *ssh.ServerConn, t target) {
	ch, reqs, err := nc.Accept()
	if err != nil {
		return
	}
	defer func() { _ = ch.Close() }()
	var proto string
	for r := range reqs {
		switch r.Type {
		case "env":
			var p struct{ Name, Value string }
			ok := ssh.Unmarshal(r.Payload, &p) == nil && p.Name == "GIT_PROTOCOL" && validProtocol(p.Value)
			if ok {
				proto = p.Value
			}
			reply(r, ok)
		case "exec":
			var p struct{ Command string }
			if ssh.Unmarshal(r.Payload, &p) != nil {
				reply(r, false)
				continue
			}
			reply(r, true)
			go func() {
				for r := range reqs {
					reply(r, false)
				}
			}()
			gone := make(chan struct{})
			go func() { _ = sconn.Wait(); close(gone) }()
			g.runExec(ch, sconn.User(), t, p.Command, proto, gone)
			return
		case "shell", "subsystem", "pty-req", "x11-req", "auth-agent-req@openssh.com":
			g.log.write(Entry{Action: "session", Result: ResultRefused, Reason: "only git fetch and push are allowed"})
			reply(r, false)
		default:
			reply(r, false)
		}
	}
}

func sendExit(ch ssh.Channel, status int) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{uint32(status)}))
}
