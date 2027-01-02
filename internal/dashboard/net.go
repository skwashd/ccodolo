package dashboard

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The network view of a session that has [network] on: how many requests its
// proxy refused, the last few, and a key to allow the selected host. It is part
// of the details under the table, and has no screen or mode of its own.
//
// The log is read for the selected session only, and not on every tick: when
// the selection changes, after an action, and every netRefreshEvery ticks while
// it stays selected. The file is read from where the last read stopped.

// netShow is how many refusals the details show, and netKeep how many are kept
// to choose from.
const (
	netShow = 5
	netKeep = 8
)

// netReadLimit is the most that one refresh reads of a log. The writer stops at
// 50 MB, so a log that has more to read than this is read over several refreshes
// and a file that someone filled cannot make one refresh take long.
const netReadLimit = 8 << 20

// netRefreshEvery is how many ticks (seconds) pass between reads of the selected
// session's log and its proxy's state.
const netRefreshEvery = 5

var leakStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("1"))

// netSnapshot is what the view shows about one session.
type netSnapshot struct {
	// Present is true when the session's proxy has a log file, so the session
	// has [network] on.
	Present bool
	Summary logline.Summary
	// Unreadable is true when the file is not a regular file or could not be read.
	// LongLines counts the lines that were too long and were dropped.
	Unreadable bool
	LongLines  int
	// Proxy is "running", "stopped" or "" when it is not known yet.
	Proxy string
	// Sel counts back from the newest refusal in Summary.Last: 0 is the newest. A reread keeps
	// the line and not the number (keepRefusal).
	Sel int
}

type netMsg struct {
	key  string
	snap netSnapshot
}

// netTail reads one session's log as it grows. The commands that read it run
// one after another or at the same time, so it has a lock.
type netTail struct {
	mu   sync.Mutex
	path string
	f    *logline.Follower
	sum  logline.Summarizer
}

func (t *netTail) read() netSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines, rerr := t.f.Next()
	for _, l := range lines {
		t.sum.Add(l)
	}
	s := t.sum.S
	s.Last = slices.Clone(s.Last)
	// Only a regular file is a log. A link or a FIFO in its place is not read,
	// and says so.
	fi, err := os.Lstat(t.path)
	snap := netSnapshot{Present: err == nil, Summary: s, LongLines: t.f.LongLines}
	if err == nil && (!fi.Mode().IsRegular() || rerr != nil) {
		snap.Unreadable = true
	}
	return snap
}

// netAllowFunc allows a host the way `ccodolo net allow` does, and returns what
// it printed. The dashboard runs that command itself, so a key and the command
// can never differ.
type netAllowFunc func(ctx context.Context, project, entry string) (string, error)

func allowWithCommand(ctx context.Context, project, entry string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	out, err := exec.CommandContext(ctx, self, "net", "allow", "--project", project, entry).CombinedOutput()
	return string(out), err
}

// logsDirOf is where a project's sessions' logs are.
func logsDirOf(project string) (string, error) {
	p, err := config.ProjectPath(project)
	if err != nil {
		return "", err
	}
	return filepath.Join(docker.SidecarDir(p), "logs"), nil
}

// netTailFor returns the tail of the row's session log. It is made on the first
// look, in Update, and kept.
func (m model) netTailFor(key string, r *row) *netTail {
	if t, ok := m.tails[key]; ok {
		return t
	}
	dir, err := m.logsDir(r.Project)
	if err != nil {
		return nil
	}
	path := filepath.Join(dir, r.SidecarSession, logline.ProxyFile)
	t := &netTail{path: path, f: logline.NewFollower(path, r.SidecarSession)}
	t.sum.Keep = netKeep
	t.f.Limit = netReadLimit
	m.tails[key] = t
	return t
}

// loadNet reads the selected session's log and asks for its proxy's state. It is
// nil for a session with no sidecar session, and for one that has stopped.
func (m model) loadNet() tea.Cmd {
	r := m.current()
	if r == nil || !r.Running || r.SidecarSession == "" {
		return nil
	}
	key := rowKey(r.Runtime, r.ID)
	tail := m.netTailFor(key, r)
	if tail == nil {
		return nil
	}
	rt, id, run := r.Runtime, r.SidecarSession, m.run
	return func() tea.Msg {
		snap := tail.read()
		if snap.Present {
			ctx, cancel := context.WithTimeout(context.Background(), actionTimeout)
			defer cancel()
			b := docker.Backend{Runtime: rt, Run: func(ctx context.Context, inv docker.Invocation) ([]byte, error) {
				return run(ctx, rt, inv.Args)
			}}
			switch up, err := b.SidecarRunning(ctx, docker.RoleProxy, id); {
			case err != nil:
				snap.Proxy = "stopped"
			case up:
				snap.Proxy = "running"
			default:
				snap.Proxy = "stopped"
			}
		}
		return netMsg{key: key, snap: snap}
	}
}

// loadSelection reads what the selected session shows: its tmux windows and its
// network view.
func (m model) loadSelection() tea.Cmd {
	return tea.Batch(m.loadWindows(), m.loadNet())
}

// pollNet re-reads the selected session's network view every few seconds.
func (m model) pollNet() tea.Cmd {
	if m.ticks%netRefreshEvery != 0 {
		return nil
	}
	return m.loadNet()
}

// currentNet is the snapshot of the selected row, if the row has one to show.
func (m model) currentNet() (netSnapshot, bool) {
	r := m.current()
	if r == nil || !r.Running {
		return netSnapshot{}, false
	}
	s, ok := m.nets[rowKey(r.Runtime, r.ID)]
	return s, ok && s.Present
}

// keepRefusal is Sel for a snapshot that was read again. Sel counts from the newest line, and new
// refusals arrive while a person looks, so keeping the number would move the mark to another
// line, and A would offer that line's host. A choice of an older line stays on that line, found
// again by its time and what it refused. With no choice made, or when the line has gone, the mark
// is on the newest.
func keepRefusal(old, next netSnapshot) int {
	chosen, ok := old.selectedRefusal()
	if !ok || old.Sel == 0 {
		return 0
	}
	last := next.Summary.Last
	for i := len(last) - 1; i >= 0; i-- {
		l := last[i]
		if l.Time == chosen.Time && l.Kind == chosen.Kind && l.Host == chosen.Host && l.Port == chosen.Port &&
			l.Code == chosen.Code && l.Method == chosen.Method && l.Repeat == chosen.Repeat {
			return len(last) - 1 - i
		}
	}
	return 0
}

// selectedRefusal is the refusal that [ and ] chose, or false when there is none.
func (s netSnapshot) selectedRefusal() (logline.Line, bool) {
	n := len(s.Summary.Last)
	if n == 0 {
		return logline.Line{}, false
	}
	return s.Summary.Last[n-1-min(s.Sel, n-1)], true
}

// viewNet is the network view under the details. It is empty when the session
// has no proxy log.
func (m model) viewNet() string {
	s, ok := m.currentNet()
	if !ok {
		return ""
	}
	var b strings.Builder
	head := "Network: nothing refused"
	if n := s.Summary.Refusals; n > 0 {
		head = fmt.Sprintf("Network: %d refused", n)
		if l := s.Summary.Leaks; l > 0 {
			head += fmt.Sprintf(", %d likely %s", l, map[bool]string{true: "leak", false: "leaks"}[l == 1])
		}
	}
	switch s.Proxy {
	case "stopped":
		head += "   " + errorStyle.Render("the proxy has stopped: this session has no web access. Start a new session")
	case "running":
		head += "   " + faintStyle.Render("proxy running")
	}
	if s.Unreadable {
		head += "   " + errorStyle.Render("the log file is not a regular file or cannot be read, so it is not shown")
	}
	if s.LongLines > 0 {
		head += "   " + faintStyle.Render("a line of the log was too long and was dropped")
	}
	if s.Summary.Full {
		head += "   " + faintStyle.Render("log full (50 MB): later requests are not in it")
	}
	b.WriteString(head + "\n")
	last := s.Summary.Last
	from := max(len(last)-netShow, 0)
	// Keep the selected refusal on the screen.
	sel := len(last) - 1 - min(s.Sel, max(len(last)-1, 0))
	if sel >= 0 && sel < from {
		from = sel
	}
	now := m.now()
	for i := from; i < len(last) && i < from+netShow; i++ {
		mark, row := "  ", last[i].Row(now, false)
		if i == sel {
			mark = "> "
		}
		line := mark + row
		if last[i].Leak() {
			line = leakStyle.Render(line)
		}
		b.WriteString(line + "\n")
	}
	if len(last) > 0 {
		b.WriteString(faintStyle.Render("  [ ] choose a refusal · A allow its host (a likely leak has no key that allows it)") + "\n")
	}
	return b.String()
}

// allowableCodes are the refusals that adding the host to allow would let
// through, the ones whose message names `ccodolo net allow`.
var allowableCodes = []string{string(netpolicy.CodeNotAllowed), string(netpolicy.CodeJudgeUnavailable), string(netpolicy.CodeJudgeRefused), string(netpolicy.CodeJudgeFailed), string(netpolicy.CodeJudgeTooLong), string(netpolicy.CodeBudget), string(netpolicy.CodeStream), string(netpolicy.CodeHeaders)}

// netEntry is the entry of allow for a refusal: the host, with its port when it
// is not a web port. It is "" when the refusal has no host that can be allowed.
func netEntry(l logline.Line) string {
	if l.Host == "" {
		return ""
	}
	entry := l.Host
	if l.Port != 0 && l.Port != 443 && l.Port != 80 {
		entry = fmt.Sprintf("%s:%d", l.Host, l.Port)
	}
	if _, err := netpolicy.ParseAllow(entry); err != nil {
		return ""
	}
	return entry
}

// allowSelected handles the A key: it asks, and then runs `ccodolo net allow` for
// the selected refusal's host. A likely leak is never offered.
func (m model) allowSelected() (tea.Model, tea.Cmd) {
	r := m.current()
	s, ok := m.currentNet()
	if r == nil || !ok {
		return m, nil
	}
	l, found := s.selectedRefusal()
	if !found {
		m.setStatus("Nothing has been refused in this session")
		return m, nil
	}
	if l.Leak() {
		m.setStatus("A likely leak of a secret has no key that allows it: it is a secret sent where it does not belong")
		return m, nil
	}
	entry := netEntry(l)
	if entry == "" || !slices.Contains(allowableCodes, l.Code) {
		m.setStatus("Allowing it would not help: it was refused as " + orDash(l.Code) + ", and the allow list is not what refused it")
		return m, nil
	}
	if s.Proxy == "stopped" {
		m.setStatus("The proxy of this session has stopped, so there is nothing to reload. Start a new session")
		return m, nil
	}
	project, key := r.Project, rowKey(r.Runtime, r.ID)
	allow := m.allow
	m.confirm(fmt.Sprintf("Allow %s for project %s, in its ccodolo.toml and in every running session of it? [y/N]", entry, project),
		func() tea.Msg {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			out, err := allow(ctx, project, entry)
			return netAllowedMsg{key: key, entry: entry, out: out, err: err}
		})
	return m, nil
}

type netAllowedMsg struct {
	key, entry, out string
	err             error
}

// netAllowStatus is the line the footer shows after the command ran: its first
// line when it worked, and its message when it did not.
func netAllowStatus(msg netAllowedMsg) string {
	lines := strings.Split(strings.TrimSpace(logline.Clean(strings.ReplaceAll(msg.out, "\n", " | "), 600)), " | ")
	if msg.err != nil {
		reason := msg.err.Error()
		if len(lines) > 0 && lines[len(lines)-1] != "" {
			reason = lines[len(lines)-1]
		}
		return "Not allowed: " + logline.Clean(reason, 300)
	}
	return "Allowed " + logline.Clean(msg.entry, 300) + ": " + strings.Join(lines[:min(len(lines), 2)], " ")
}
