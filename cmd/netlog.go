package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/skwashd/ccodolo/internal/logline"
)

// netLogLast is how many refusals `net log` shows without --all.
const netLogLast = 50

var (
	// netFollowEvery is how often --follow looks for new lines.
	netFollowEvery = 500 * time.Millisecond
	// netScopeEvery is how often --follow asks the runtime which sessions run.
	netScopeEvery = 5 * time.Second
	// netNow is the clock that net uses for the time of a line.
	netNow = time.Now
	// netColor says whether the output is a terminal that takes colour.
	netColor = func(w io.Writer) bool {
		f, ok := w.(*os.File)
		return ok && term.IsTerminal(f.Fd()) && os.Getenv("NO_COLOR") == ""
	}
)

// leakStyle is a likely leak, in red and bold. It is the only line that has
// a colour of its own.
func leakStyle(s string) string { return "\x1b[1;31m" + s + "\x1b[0m" }

// logScope finds the sessions whose logs `net log` reads: all of them with
// --all, else the project's running sessions, else the latest. note says
// something the person should know.
func (p *netProject) logScope(ctx context.Context, all bool) (sessions []logline.Session, running map[string]bool, note string, err error) {
	have, err := logline.Sessions(p.logsDir())
	if err != nil {
		return nil, nil, "", err
	}
	running = map[string]bool{}
	proxies, perr := p.runningProxies(ctx)
	if perr != nil {
		note = fmt.Sprintf("Could not look for running sessions (%v), so the latest session is shown.", oneLine(perr.Error()))
	}
	for _, r := range proxies {
		running[r.ID] = true
	}
	if all {
		return have, running, note, nil
	}
	for _, s := range have {
		if running[s.ID] {
			sessions = append(sessions, s)
		}
	}
	if len(sessions) == 0 && len(have) > 0 {
		sessions = have[:1]
	}
	return sessions, running, note, nil
}

// runNetLog is `net log`.
func runNetLog(ctx context.Context, w io.Writer, name string, all, follow bool) error {
	p, err := openNetProject(name)
	if err != nil {
		return err
	}
	sessions, _, note, err := p.logScope(ctx, all)
	if err != nil {
		return err
	}
	if note != "" {
		_, _ = fmt.Fprintln(w, note)
	}
	if len(sessions) == 0 && !follow {
		_, _ = fmt.Fprintf(w, "No log yet for project %s. A session with [network] on writes one to %s.\n", name, p.logsDir())
		return nil
	}
	l := &netLogger{w: w, all: all, color: netColor(w), followers: map[string]*logline.Follower{}, warned: map[string]bool{}, multi: len(sessions) > 1}
	l.add(sessions)
	first := l.read()
	l.printFirst(first)
	full := l.fullSessions(sessions)
	for _, id := range full {
		_, _ = fmt.Fprintf(w, "Session %s: the log is full (50 MB), so later requests are not in it. They were decided as before.\n", id)
	}
	if !follow {
		return nil
	}
	tick := time.NewTicker(netFollowEvery)
	defer tick.Stop()
	lastScope := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		if time.Since(lastScope) >= netScopeEvery {
			lastScope = time.Now()
			if ss, _, _, serr := p.logScope(ctx, all); serr == nil {
				l.multi = l.multi || len(ss) > 1
				l.add(ss)
			}
		}
		l.printLines(l.read())
	}
}

// netLogger reads the files of a set of sessions and prints the lines it keeps.
type netLogger struct {
	w         io.Writer
	all       bool
	color     bool
	multi     bool
	followers map[string]*logline.Follower
	// warned holds what has been said once, by file.
	warned map[string]bool
}

// add follows the files of the sessions that are not followed yet.
func (l *netLogger) add(sessions []logline.Session) {
	for _, s := range sessions {
		for _, f := range []string{logline.ProxyFile, logline.GatewayFile} {
			path := s.Dir + string(os.PathSeparator) + f
			if _, ok := l.followers[path]; !ok {
				l.followers[path] = logline.NewFollower(path, s.ID)
			}
		}
	}
}

// read returns the lines that were added to every file since the last read,
// that the command keeps, in the order of their times.
func (l *netLogger) read() []logline.Line {
	paths := make([]string, 0, len(l.followers))
	for p := range l.followers {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var out []logline.Line
	for _, p := range paths {
		ls, err := l.followers[p].Next()
		if err != nil && !l.warned[p] {
			l.warned[p] = true
			_, _ = fmt.Fprintf(l.w, "Not reading %s: %s\n", filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p), oneLine(err.Error()))
		}
		if n := l.followers[p].LongLines; n > 0 && !l.warned[p+"#long"] {
			l.warned[p+"#long"] = true
			_, _ = fmt.Fprintf(l.w, "A line in %s was too long and was dropped.\n", filepath.Base(filepath.Dir(p))+"/"+filepath.Base(p))
		}
		for _, ln := range ls {
			if l.keep(ln) {
				out = append(out, ln)
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Time < out[j].Time })
	return out
}

// keep says whether a line is shown. Without --all that is a refusal of a
// request or a connection.
func (l *netLogger) keep(ln logline.Line) bool {
	if l.all {
		return true
	}
	return ln.IsRequest() && ln.Refused()
}

func (l *netLogger) printFirst(lines []logline.Line) {
	if !l.all && len(lines) > netLogLast {
		_, _ = fmt.Fprintf(l.w, "%d earlier refusals are not shown. --all shows every line.\n", len(lines)-netLogLast)
		lines = lines[len(lines)-netLogLast:]
	}
	if len(lines) == 0 && !l.all {
		_, _ = fmt.Fprintln(l.w, "Nothing was refused.")
	}
	l.printLines(lines)
}

func (l *netLogger) printLines(lines []logline.Line) {
	now := netNow()
	for _, ln := range lines {
		row := ln.Row(now, l.multi)
		if l.color && ln.Leak() {
			row = leakStyle(row)
		}
		_, _ = fmt.Fprintln(l.w, row)
	}
}

// fullSessions are the sessions whose log says that it is full.
func (l *netLogger) fullSessions(sessions []logline.Session) []string {
	var out []string
	for _, s := range sessions {
		if lines, _ := logline.ReadSession(s); summarize(lines).Full {
			out = append(out, s.ID)
		}
	}
	return out
}

func summarize(lines []logline.Line) logline.Summary {
	s := logline.Summarizer{}
	for _, ln := range lines {
		s.Add(ln)
	}
	return s.S
}

// --- net status ---

// runNetStatus is `net status`.
func runNetStatus(ctx context.Context, w io.Writer, name string) error {
	p, err := openNetProject(name)
	if err != nil {
		return err
	}
	if err := p.requireNetwork(); err != nil {
		return err
	}
	saved, err := p.policyFor("", "")
	if err != nil {
		return fmt.Errorf("the saved rules cannot be built: %w", err)
	}
	n := p.merged.Network
	_, _ = fmt.Fprintf(w, "Project %s: saved rules %s (unknown = %q, %d in allow, %d in tcp, %d in deny)\n",
		name, saved.Digest(), n.Unknown, len(n.Allow), len(n.TCP), len(n.Deny))
	proxies, err := p.runningProxies(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(w, "Could not look for running sessions: %s\n", oneLine(err.Error()))
		return nil
	}
	if len(proxies) == 0 {
		_, _ = fmt.Fprintln(w, "No session of this project is running.")
	}
	have, _ := logline.Sessions(p.logsDir())
	for _, s := range proxies {
		st, err := proxyStatus(ctx, p.rt, s)
		if isStarting(err) {
			_, _ = fmt.Fprintf(w, "Session %s: still starting. Its proxy has not been given its settings yet.\n", s.ID)
			continue
		}
		if err != nil {
			_, _ = fmt.Fprintf(w, "Session %s: the proxy did not answer: %s\n", s.ID, oneLine(err.Error()))
			continue
		}
		want := saved.Digest()
		if (st.Agent != "" && st.Agent != p.merged.Agent) || st.SessionFocus != "" {
			if sp, perr := p.policyFor(st.Agent, st.SessionFocus); perr == nil {
				want = sp.Digest()
			}
		}
		verdict := "matches the saved rules"
		if st.Policy != want {
			verdict = "differs from the saved rules: run `ccodolo net allow` or `net deny` again to send them, or start a new session"
		}
		_, _ = fmt.Fprintf(w, "Session %s: loaded %s, %s\n", s.ID, st.Policy, verdict)
		if st.Lists != "" {
			_, _ = fmt.Fprintf(w, "  Bad site lists: version %s. A refusal by a list carries it in the log.\n", logline.Clean(st.Lists, 40))
		}
		if st.Agent != "" && st.Agent != p.merged.Agent {
			_, _ = fmt.Fprintf(w, "  It was started with --agent %s, so it is compared with the rules for that agent.\n", logline.Clean(st.Agent, 40))
		}
		if st.SessionFocus != "" {
			_, _ = fmt.Fprintf(w, "  It was started with --focus, so it keeps that focus and not the one of the file: %s\n", logline.Clean(st.SessionFocus, 200))
		}
		for _, ss := range have {
			if ss.ID != s.ID {
				continue
			}
			lines, _ := logline.ReadSession(ss)
			sum := summarize(lines)
			msg := fmt.Sprintf("  %d %s refused", sum.Refusals, plural(sum.Refusals, "request", "requests"))
			if sum.Leaks > 0 {
				msg += fmt.Sprintf(", %d of them likely %s", sum.Leaks, plural(sum.Leaks, "leak", "leaks"))
			}
			_, _ = fmt.Fprintln(w, msg+". `ccodolo net log` shows them.")
			if st.LogFull || sum.Full {
				_, _ = fmt.Fprintln(w, "  The log is full (50 MB): later requests are not in it. They are decided as before.")
			}
		}
	}
	if kept := len(have) - len(proxies); kept > 0 {
		_, _ = fmt.Fprintf(w, "%d earlier %s kept in %s. `ccodolo net log --all` shows them.\n", kept, plural(kept, "session's log is", "sessions' logs are"), strings.TrimSpace(p.logsDir()))
	}
	return nil
}
