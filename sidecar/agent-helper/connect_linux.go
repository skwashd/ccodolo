//go:build linux

package main

import (
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"

	"github.com/skwashd/ccodolo/internal/gitwire"
)

// hostKeyAlias is the name that the system SSH config gives every host, and
// that known-hosts answers for. See the file the image installs at
// /etc/ssh/ssh_config.d/00-ccodolo.conf.
const hostKeyAlias = "ccodolo-gateway"

// noOtherRoute ends every message that says the gateway cannot be reached. It
// is the honest part: nothing falls back to a direct connection.
const noOtherRoute = "There is no other route for git over SSH or signing in this session, and ccodolo never falls back to one. Start a new session to get a new gateway."

// envValue returns the value of name in env, "" when it has none.
func envValue(env []string, name string) string {
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && k == name {
			return v
		}
	}
	return ""
}

// runConnect is "ccodolo-agent connect <host> <port>", the ProxyCommand of the
// image's SSH config. It sends the token line, then joins standard input and
// output with the gateway until either side ends. Nothing it prints holds the
// token.
func runConnect(args []string, env []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) != 2 || !validHostArg(args[0]) {
		_, _ = fmt.Fprintln(stderr, "usage: ccodolo-agent connect <host> <port>")
		return 2
	}
	port, err := strconv.Atoi(args[1])
	if err != nil || port < 1 || port > 65535 {
		_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %q is not a port\n", args[1])
		return 2
	}
	addr, token := envValue(env, "CCODOLO_GIT_GATEWAY"), envValue(env, "CCODOLO_GIT_SESSION")
	if addr == "" || token == "" {
		_, _ = fmt.Fprintln(stderr, "ccodolo-agent: this container was not started with a git gateway (CCODOLO_GIT_GATEWAY or CCODOLO_GIT_SESSION is not set). Add a [git] section and start a new session.")
		return 1
	}
	if !validTokenArg(token) {
		_, _ = fmt.Fprintln(stderr, "ccodolo-agent: the session token is not usable")
		return 1
	}
	if err := connect(addr, token, args[0], args[1], stdin, stdout); err != nil {
		// err never holds the token: it is built from the address and the
		// network error only.
		_, _ = fmt.Fprintf(stderr, "ccodolo-agent: %v\n", err)
		return 1
	}
	return 0
}

// validHostArg accepts what ssh gives as %h: no space or control character,
// because the host is one word of the token line.
func validHostArg(s string) bool {
	return s != "" && len(s) <= 255 && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

// validTokenArg is the shape that the gateway accepts.
func validTokenArg(s string) bool {
	if len(s) < gitwire.MinTokenLength || len(s) > 256 {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// connect dials the gateway at addr, writes the token line and joins in and
// out with the connection. It returns when the gateway's side ends: the other
// side, standard input, only closes the write half, so the last reply is not
// cut off.
func connect(addr, token, host, port string, in io.Reader, out io.Writer) error {
	c, err := dialHeld(addr, 0)
	if err != nil {
		return fmt.Errorf("the git gateway at %s cannot be reached, so it has probably stopped. %s", addr, noOtherRoute)
	}
	defer func() { _ = c.Close() }()
	if _, err := io.WriteString(c, token+" "+host+" "+port+"\n"); err != nil {
		return fmt.Errorf("the git gateway at %s closed the connection, so it has probably stopped. %s", addr, noOtherRoute)
	}
	go func() {
		_, _ = io.Copy(c, in)
		_ = c.CloseWrite()
	}()
	n, _ := io.Copy(out, c)
	if n == 0 {
		return fmt.Errorf("the git gateway closed the connection without an answer. It has stopped, or it refused this session. %s", noOtherRoute)
	}
	// A reset after some bytes is reported by ssh, which sees the broken stream.
	return nil
}

// runKnownHosts is "ccodolo-agent known-hosts", the KnownHostsCommand of the
// image's SSH config. It prints the gateway's host key for this session under
// the alias that the config gives every host.
func runKnownHosts(env []string, stdout, stderr io.Writer) int {
	fields := strings.Fields(envValue(env, "CCODOLO_GIT_HOST"))
	if len(fields) < 2 {
		_, _ = fmt.Fprintln(stderr, "ccodolo-agent: this container was not started with a git gateway (CCODOLO_GIT_HOST is not set).")
		return 1
	}
	// Two fields: the type and the key. A comment is dropped.
	_, _ = fmt.Fprintf(stdout, "%s %s %s\n", hostKeyAlias, fields[0], fields[1])
	return 0
}
