package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// LookupTimeout bounds one lookup run, which may start a cold container and
// ask the agent's service over the network.
const LookupTimeout = 2 * time.Minute

// lookupCancelDelay is how long a lookup process gets to end after the
// interrupt that a timeout or Ctrl+C sends, before it is killed.
const lookupCancelDelay = 10 * time.Second

// LookupSpec is what one lookup asks the agent. The image's entrypoint runs
// the agent with its usual first arguments, and Args come after them.
type LookupSpec struct {
	// Args are appended after the image name.
	Args []string
	// Stdin is written to the container's standard input. It stays open
	// until Answered reports true, then it is closed: some programs end at
	// end of input before they have answered. Empty means no input, and the
	// container reads end of file at once.
	Stdin string
	// Answered reports whether the standard output so far holds the whole
	// answer. Nil means the run ends when the process does.
	Answered func(output string) bool
	// More returns further input for the output so far, or "": the next
	// request of an answer that comes in pages. It is asked before Answered,
	// and a text it returns again is written once. Nil means Stdin is all
	// the input there is.
	More func(output string) string
}

// lookupContainerName names a lookup container. It starts with the prefix of
// every ccodolo container and ends in -lookup and a timestamp, and it fits
// the apple runtime's length limit.
func lookupContainerName(project string, t time.Time) string {
	suffix := "-lookup-" + t.Format(containerTimestamp)
	name := containerNamePrefix + project
	if limit := maxContainerNameLen - len(suffix); len(name) > limit {
		name = name[:limit]
	}
	return name + suffix
}

// lookupArgs assembles the argv after the binary name for a lookup run: the
// project's image, once, not interactively (no -t), with only the agent's own
// state from the project mounted. There is no repository mount, none of the
// config's volumes, no session labels (the dashboard lists a container by
// them), no secrets and no launch arguments from ccodolo: the lookup must
// see the account as the agent itself does. Both runtimes take the same keys.
func lookupArgs(rt Runtime, cfg *config.Config, meta agent.Meta, projectPath, containerName, imageTag string, cpus int, extraArgs []string) ([]string, error) {
	args := []string{"run", "--rm", "-i"}
	args = append(args, memoryArgs(rt, cfg)...)
	args = append(args, cpuArgs(cpus)...)
	args = append(args, hardeningArgs(rt)...)
	args = append(args, "--name", containerName, "-w", "/tmp")
	for _, m := range agentMounts(projectPath, meta) {
		pair, err := mountArg(rt, m.src, m.dst, m.readOnly)
		if err != nil {
			return nil, err
		}
		args = append(args, pair...)
	}
	args = append(args, environmentArgs(cfg)...)
	// After [environment], so this one wins: the agent runs directly, not
	// inside a tmux session.
	args = append(args, "-e", "CCODOLO_TMUX=0")
	args = append(args, passthroughArgs(cfg)...)
	args = append(args, imageTag)
	return append(args, extraArgs...), nil
}

// Lookup runs the project's image once with spec and returns what it wrote to
// standard output. Standard error goes to stderr. It fails when the process
// cannot start, ends with a non-zero status, or does not end before ctx does.
// cfg is the merged config the image was built from. cpus comes from
// CPULimit, which the caller asks before its screen opens: that call can take
// seconds and can print a warning, and Lookup runs while the screen is drawn.
func Lookup(ctx context.Context, rt Runtime, cfg *config.Config, project, projectPath, imageTag string, cpus int, spec LookupSpec, stderr io.Writer) (string, error) {
	a, err := agent.Parse(cfg.Agent)
	if err != nil {
		return "", err
	}
	meta, err := agent.Get(a)
	if err != nil {
		return "", err
	}
	args, err := lookupArgs(rt, cfg, meta, filepath.Clean(projectPath), lookupContainerName(project, time.Now()), imageTag, cpus, spec.Args)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, LookupTimeout)
	defer cancel()
	out, err := runLookup(ctx, Command(ctx, rt, args), spec, stderr)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", fmt.Errorf("the lookup did not finish within %s", LookupTimeout)
	}
	return out, err
}

// answerWriter collects standard output, sends the input that the output so
// far asks for, and closes the input of the process once the output holds the
// whole answer. It looks at the output only when a line ends: an answer is
// read again from its start each time, and a long one comes in many pieces.
type answerWriter struct {
	buf      bytes.Buffer
	more     func(string) string
	answered func(string) bool
	send     func(string)
	closeIn  func()
	sent     string
	done     bool
}

func (w *answerWriter) Write(p []byte) (int, error) {
	w.buf.Write(p)
	if w.done || bytes.IndexByte(p, '\n') < 0 {
		return len(p), nil
	}
	out := w.buf.String()
	if w.more != nil {
		if s := w.more(out); s != "" && s != w.sent {
			w.sent = s
			w.send(s)
		}
	}
	if w.answered != nil && w.answered(out) {
		w.done = true
		w.closeIn()
	}
	return len(p), nil
}

// runLookup starts cmd, feeds it spec.Stdin and returns its standard output.
//
// Output and input cannot deadlock: exec copies standard output on its own
// goroutine, which is where the input is closed and where more input is
// handed over, and the input is written on another goroutine that ends when
// the pipe closes (Wait closes it too, so a process that ends without
// answering leaves nothing behind). Handing over never blocks for long: the
// writer takes each text, or the input is closed. A timeout or cancel
// interrupts the process and kills it after lookupCancelDelay.
func runLookup(ctx context.Context, cmd *exec.Cmd, spec LookupSpec, stderr io.Writer) (string, error) {
	var (
		in      io.WriteCloser
		closeIn = func() {}
		closed  = make(chan struct{})
		more    = make(chan string)
	)
	if spec.Stdin != "" {
		var err error
		if in, err = cmd.StdinPipe(); err != nil {
			return "", err
		}
		var once sync.Once
		closeIn = func() {
			once.Do(func() {
				close(closed)
				_ = in.Close()
			})
		}
	}
	send := func(s string) {
		select {
		case more <- s:
		case <-closed:
		}
	}
	out := &answerWriter{more: spec.More, answered: spec.Answered, send: send, closeIn: closeIn}
	if in == nil {
		out.more = nil // no input to add to
	}
	cmd.Stdout = out
	cmd.Stderr = stderr
	if cmd.Cancel != nil { // cmd was made with a context
		cmd.Cancel = func() error {
			if err := cmd.Process.Signal(os.Interrupt); err != nil {
				return cmd.Process.Kill() // Windows has no interrupt to send
			}
			return nil
		}
		cmd.WaitDelay = lookupCancelDelay
	}

	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("starting %s: %w", cmd.Path, err)
	}
	written := make(chan struct{})
	go func() {
		defer close(written)
		if in == nil {
			return
		}
		// An error means the process ended or the input was closed.
		if _, err := io.WriteString(in, spec.Stdin); err != nil {
			closeIn()
			return
		}
		for {
			select {
			case s := <-more:
				if _, err := io.WriteString(in, s); err != nil {
					closeIn()
					return
				}
			case <-closed:
				return
			}
		}
	}()
	err := cmd.Wait()
	closeIn()
	<-written
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", fmt.Errorf("the lookup container failed: %w", err)
	}
	return out.buf.String(), nil
}
