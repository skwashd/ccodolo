package gitkey

import (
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
func TerminalPrompt(in *os.File, out io.Writer, label string) Prompt {
	return func() ([]byte, error) {
		if in == nil || !term.IsTerminal(in.Fd()) {
			return nil, ErrNoTerminal
		}
		_, _ = fmt.Fprintf(out, "Passphrase for %s: ", label)
		pass, err := term.ReadPassword(in.Fd())
		// The person's Enter was not echoed, so end the line for them.
		_, _ = fmt.Fprintln(out)
		return pass, err
	}
}
