package docker

import (
	"io"
	"os"
	"runtime"
	"strings"

	"github.com/charmbracelet/x/term"
)

// setTerminalTitle names the terminal window and tab "ccodolo - <project>"
// before execCLI hands the terminal over. It is written once, from the
// host: execve leaves nothing behind to restore the old title on exit,
// and tmux in the container keeps set-titles off, so the agent's own
// title changes stay inside tmux and do not replace this one.
//
// Nothing is written when stdout is not a terminal, or on Windows, where
// the legacy console prints the escape sequence as text.
func setTerminalTitle(project string) {
	if runtime.GOOS == "windows" || !term.IsTerminal(os.Stdout.Fd()) {
		return
	}
	writeTitle(os.Stdout, project)
}

func writeTitle(w io.Writer, project string) {
	_, _ = io.WriteString(w, titleSequence("ccodolo - "+project))
}

// titleSequence returns OSC 0 (set window and tab title) for title, with
// control characters removed so the text cannot end the sequence early
// or start another one.
func titleSequence(title string) string {
	clean := strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return -1
		}
		return r
	}, title)
	return "\x1b]0;" + clean + "\x07"
}
