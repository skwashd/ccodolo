//go:build linux

package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/skwashd/ccodolo/internal/gitwire"
)

// signName is the name the program is called by when git runs it as
// gpg.ssh.program. The image links it to ccodolo-agent.
const signName = "ccodolo-ssh-sign"

// signTimeout is how long ssh has to answer, and signWaitDelay how long the
// helper waits after killing it for a child that still holds its pipes (a
// ProxyCommand). Both are variables so a test can shorten them.
var (
	signTimeout   = 60 * time.Second
	signWaitDelay = 3 * time.Second
)

const (
	// maxSignReply is the most of a reply that is read. A signature is a
	// few hundred bytes.
	maxSignReply = 64 << 10
	maxSignError = 4 << 10
	armorBegin   = "-----BEGIN SSH SIGNATURE-----"
	armorEnd     = "-----END SSH SIGNATURE-----"
)

// sessionVars are the variables the ProxyCommand reads. A program that an
// agent starts can run without some of them: Codex can drop variables whose
// names hold KEY, SECRET or TOKEN from the commands it runs, and these names
// avoid those words for that reason. When one is still missing, PID 1 has it:
// session.sh was started with them, and /proc/1/environ belongs to the same
// user.
var sessionVars = []string{"CCODOLO_GIT_GATEWAY", "CCODOLO_GIT_SESSION", "CCODOLO_GIT_HOST"}

// isSessionVar reports whether name is one of sessionVars.
func isSessionVar(name string) bool { return slices.Contains(sessionVars, name) }

// withSessionVars returns env with each missing session variable added from
// pid1, the content of /proc/1/environ. A variable counts as present only when
// its value is not empty: an agent can blank a variable instead of removing
// it, and the empty entry is then replaced by PID 1's value. A variable that
// env has with a value is left alone, and one that pid1 does not have stays as
// it was. Nothing is returned in an error and nothing is printed: the values
// include the token.
func withSessionVars(env []string, pid1 []byte) []string {
	have := make(map[string]bool)
	for _, e := range env {
		if k, v, ok := strings.Cut(e, "="); ok && v != "" {
			have[k] = true
		}
	}
	from := make(map[string]string)
	for _, e := range strings.Split(string(pid1), "\x00") {
		if k, v, ok := strings.Cut(e, "="); ok && v != "" && isSessionVar(k) && !have[k] {
			from[k] = e
		}
	}
	out := make([]string, 0, len(env)+len(from))
	for _, e := range env {
		// Drop an empty session variable that PID 1 can fill in.
		if k, v, ok := strings.Cut(e, "="); ok && v == "" && from[k] != "" {
			continue
		}
		out = append(out, e)
	}
	for _, name := range sessionVars {
		if e, ok := from[name]; ok {
			out = append(out, e)
		}
	}
	return out
}

// sessionEnv is the environment of this process, with the session variables
// that it lacks or has empty taken from /proc/1/environ when they can be read.
func sessionEnv() []string {
	env := os.Environ()
	need := false
	for _, name := range sessionVars {
		if os.Getenv(name) == "" {
			need = true
		}
	}
	if !need {
		return env
	}
	b, err := os.ReadFile("/proc/1/environ")
	if err != nil {
		return env
	}
	return withSessionVars(env, b)
}

// runSign is the program when it is called as ccodolo-ssh-sign.
func runSign(args []string, stderr io.Writer) int {
	mode, buffer, err := parseSign(args)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: %v\n", signName, err)
		return 2
	}
	if mode == modeOther {
		return keygen(args, stderr)
	}
	if err := signFile(sshProgram(), buffer, sessionEnv(), stderr); err != nil {
		_ = os.Remove(buffer + ".sig")
		return 1
	}
	return 0
}

// keygen replaces this process with ssh-keygen and the same arguments, for
// "-Y verify" and every other call that is not signing.
func keygen(args []string, stderr io.Writer) int {
	path, err := exec.LookPath("ssh-keygen")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: ssh-keygen is not installed in this container, so signatures cannot be checked here\n", signName)
		return 1
	}
	err = syscall.Exec(path, append([]string{"ssh-keygen"}, args...), os.Environ())
	_, _ = fmt.Fprintf(stderr, "%s: could not start ssh-keygen: %v\n", signName, err)
	return 1
}

// signFile sends the buffer file to the gateway with ssh and writes the
// signature it returns to buffer + ".sig". On a refusal it prints what the
// gateway said and returns an error, and writes no file.
func signFile(sshPath, buffer string, env []string, stderr io.Writer) error {
	_ = os.Remove(buffer + ".sig")
	in, err := os.Open(buffer)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s: cannot read the file to sign\n", signName)
		return err
	}
	defer func() { _ = in.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), signTimeout)
	defer cancel()
	// -l git: the gateway does not use the name. No terminal, no prompts.
	cmd := exec.CommandContext(ctx, sshPath, "-T", "-o", "BatchMode=yes", "-l", "git", gitwire.SignHost, "ccodolo-sign")
	cmd.Stdin = in
	cmd.Env = env
	// Without this, Run waits for every holder of the output pipes after the
	// kill, and a hung ProxyCommand would keep git waiting for ever.
	cmd.WaitDelay = signWaitDelay
	var out, errOut limitedBuffer
	out.max, errOut.max = maxSignReply, maxSignError
	cmd.Stdout, cmd.Stderr = &out, &errOut
	runErr := cmd.Run()
	reply := out.buf.String()
	if runErr == nil && !out.over && strings.HasPrefix(reply, armorBegin+"\n") && strings.HasSuffix(reply, armorEnd+"\n") {
		return os.WriteFile(buffer+".sig", out.buf.Bytes(), 0o600)
	}
	msg := printable(errOut.buf.String())
	var execErr *exec.Error
	if errors.As(runErr, &execErr) || errors.Is(runErr, fs.ErrNotExist) || errors.Is(runErr, fs.ErrPermission) {
		// ssh never started: the gateway was not asked.
		msg = fmt.Sprintf("%s: cannot run %s, so the text cannot be sent to the git gateway. This image may have no SSH client installed.", signName, sshPath)
	} else if ctx.Err() != nil {
		msg = fmt.Sprintf("%s: the git gateway did not answer in %s", signName, signTimeout)
	}
	if strings.TrimSpace(msg) == "" {
		msg = signName + ": could not get a signature from the git gateway. Is the session's gateway still running?"
	}
	_, _ = fmt.Fprintln(stderr, strings.TrimRight(msg, "\n"))
	if runErr == nil {
		runErr = errors.New("the reply was not a signature")
	}
	return runErr
}

// limitedBuffer keeps at most max bytes and notes that more came, so a
// reply cannot grow without bound.
type limitedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	room := l.max - l.buf.Len()
	if len(p) > room {
		l.over = true
		p = p[:max(room, 0)]
	}
	l.buf.Write(p)
	return n, nil
}

// printable keeps what is safe to show: no control characters except tab and
// line feed.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, s)
}
