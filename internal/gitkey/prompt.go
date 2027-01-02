package gitkey

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/charmbracelet/x/term"
)

// TerminalPrompt returns a Prompt that asks on the terminal in, writing the
// question to out, with no echo. label names the key in the question, for
// example the path.
//
// When in is not a terminal it returns ErrNoTerminal without asking, so a
// launch from a script or a pipe stops with a clear message and does not hang.
// Load tries at most three times, so this does not count them.
//
// When ctx ends while the person is typing (Ctrl+C), the prompt gives the
// terminal back with echo as it was, and returns the context's error. The read
// goroutine stays blocked until the next key press, and then ends, which is
// harmless because ccodolo is about to exit.
func TerminalPrompt(ctx context.Context, in *os.File, out io.Writer, label string) Prompt {
	return func() ([]byte, error) {
		if in == nil || !term.IsTerminal(in.Fd()) {
			return nil, ErrNoTerminal
		}
		fd := in.Fd()
		state, _ := term.GetState(fd)

		_, _ = fmt.Fprintf(out, "Passphrase for %s: ", label)
		type result struct {
			pass []byte
			err  error
		}
		done := make(chan result, 1)
		go func() {
			p, err := term.ReadPassword(fd)
			done <- result{p, err}
		}()
		select {
		case r := <-done:
			// The person's Enter was not echoed, so end the line for them.
			_, _ = fmt.Fprintln(out)
			return r.pass, r.err
		case <-ctx.Done():
			if state != nil {
				_ = term.Restore(fd, state)
			}
			_, _ = fmt.Fprintln(out)
			go func() {
				r := <-done
				zero(r.pass)
			}()
			return nil, ctx.Err()
		}
	}
}
