// Command netagentlog turns one session's log into the table of hosts that
// scripts/verify.sh network-agents prints. It is the part of the recording kit
// that runs without Docker.
//
//	netagentlog -agent NAME [-pass record|deny] -logs DIR
//
// DIR is a session's directory of log files, or a project's logs directory, in
// which case the newest session is read. The output has host names, ports and
// counts only: the log holds no token, no query value and no path for a host
// that is not in allow, and this program prints none of those fields anyway.
//
// "record" is the first pass, with unknown = "allow": every host the agent
// contacted, and a snippet to paste. "deny" is the second pass, with every
// undecided host refused: the hosts that were refused, which a person checks
// against what stopped working. Nothing here decides that a host is needed.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/logline"
)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "netagentlog:", err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("netagentlog", flag.ContinueOnError)
	name := fs.String("agent", "", "the agent that ran")
	pass := fs.String("pass", "record", `"record" (unknown = "allow") or "deny" (unknown = "deny")`)
	dir := fs.String("logs", "", "a session's log directory, or a logs directory")
	now := fs.String("date", "", "the date for the snippet, YYYY-MM-DD (default today)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	a, err := agent.Parse(*name)
	if err != nil {
		return err
	}
	if *pass != "record" && *pass != "deny" {
		return fmt.Errorf("-pass is record or deny, not %q", *pass)
	}
	if *dir == "" {
		return fmt.Errorf("-logs is required")
	}
	sess, err := findSession(*dir)
	if err != nil {
		return err
	}
	lines, err := logline.ReadSession(sess)
	if err != nil {
		return fmt.Errorf("read the log: %w", err)
	}
	meta, err := agent.Get(a)
	if err != nil {
		return err
	}
	date := *now
	if date == "" {
		date = time.Now().Format("2006-01-02")
	}
	rows := Summarize(lines, meta.Network)
	pf(out, "Session %s, agent %s, pass %s\n\n", sess.ID, a, *pass)
	if *pass == "deny" {
		RenderDeny(out, rows)
		return nil
	}
	RenderRecord(out, a, rows, date)
	return nil
}

func findSession(dir string) (logline.Session, error) {
	base := filepath.Base(filepath.Clean(dir))
	if logline.ValidSession(base) {
		return logline.Session{ID: base, Dir: dir}, nil
	}
	ss, err := logline.Sessions(dir)
	if err != nil {
		return logline.Session{}, err
	}
	if len(ss) == 0 {
		return logline.Session{}, fmt.Errorf("no session has a log in %s", dir)
	}
	return ss[0], nil
}

// Row is one host and port.
type Row struct {
	Host     string
	Port     int
	Requests int
	Refused  int
	Codes    []string
	// Class is the list of the agent's hosts that already holds the host:
	// "always", "connectors", "undecided" or "never". Empty is a host that no
	// list has.
	Class string
	// TCP is a raw connection of the user's tcp list, not an agent host.
	TCP bool
}

// Summarize groups the requests of a log by host and port. A joined line counts
// for all the requests it stands for. A line of the budget, and every line that
// is not a request, is left out.
func Summarize(lines []logline.Line, hosts agent.NetworkHosts) []Row {
	type key struct {
		host string
		port int
	}
	rows := map[key]*Row{}
	codes := map[key]map[string]bool{}
	for _, l := range lines {
		if l.Kind != logline.KindDecision && l.Kind != logline.KindTCP {
			continue
		}
		host := safe(strings.ToLower(l.Host))
		if host == "" {
			continue
		}
		k := key{host, l.Port}
		r := rows[k]
		if r == nil {
			r = &Row{Host: host, Port: l.Port, Class: classOf(hosts, host), TCP: l.Kind == logline.KindTCP}
			rows[k] = r
			codes[k] = map[string]bool{}
		}
		n := l.Times()
		r.Requests += n
		if l.Refused() {
			r.Refused += n
		}
		if c := safe(l.Code); c != "" {
			codes[k][c] = true
		}
	}
	out := make([]Row, 0, len(rows))
	for k, r := range rows {
		for c := range codes[k] {
			r.Codes = append(r.Codes, c)
		}
		sort.Strings(r.Codes)
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Port < out[j].Port
	})
	return out
}

// safe keeps the characters that a host name or a reason code can hold, and
// turns every other into "?". The reader of the log has already removed control
// characters and terminal escape sequences, and this is the second line.
func safe(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune(".-_*:[]", r):
			b.WriteRune(r)
		default:
			b.WriteByte('?')
		}
	}
	return b.String()
}

func classOf(h agent.NetworkHosts, host string) string {
	for _, c := range []struct {
		name  string
		hosts []string
	}{{"always", h.Always}, {"connectors", h.Connectors}, {"undecided", h.Undecided}, {"never", h.Never}} {
		if slices.Contains(c.hosts, host) {
			return c.name
		}
	}
	return ""
}

func table(out io.Writer, rows []Row) {
	pf(out, "%-44s %5s %9s %8s  %-24s %s\n", "HOST", "PORT", "REQUESTS", "REFUSED", "CODES", "IN A LIST")
	for _, r := range rows {
		port := "-"
		if r.Port != 0 {
			port = strconv.Itoa(r.Port)
		}
		codes := strings.Join(r.Codes, ",")
		if codes == "" {
			codes = "-"
		}
		class := r.Class
		if class == "" {
			class = "-"
		}
		pf(out, "%-44s %5s %9d %8d  %-24s %s\n", r.Host, port, r.Requests, r.Refused, codes, class)
	}
}

// RenderRecord prints the table of the first pass and the snippet to paste.
func RenderRecord(out io.Writer, a agent.Agent, rows []Row, date string) {
	if len(rows) == 0 {
		pln(out, "The log has no request. Nothing was recorded: do not paste anything.")
		return
	}
	table(out, rows)
	// One entry for each host, with its requests on every port. A raw
	// connection of the user's tcp list is not an agent host.
	var fresh []Row
	at := map[string]int{}
	for _, r := range rows {
		if r.Class != "" || r.TCP {
			continue
		}
		if i, ok := at[r.Host]; ok {
			fresh[i].Requests += r.Requests
			continue
		}
		at[r.Host] = len(fresh)
		fresh = append(fresh, r)
	}
	sort.SliceStable(fresh, func(i, j int) bool { return fresh[i].Requests > fresh[j].Requests })
	pf(out, "\nPaste into internal/agent/agent.go, in the Network of %s, and move each host into ONE list:\n", a)
	pln(out, "Always (the model and the login), Connectors, Undecided (refused until the second pass shows it is needed) or Never.")
	pln(out, "Telemetry and update checks go in Never or Undecided, not Always. A host that is already in a list is not repeated here.")
	pln(out, "Set Observed to true only when all four steps have a result in internal/agent/netresults.go.")
	pln(out)
	if len(fresh) == 0 {
		pln(out, "    // every host seen is in a list already")
	}
	for _, r := range fresh {
		pf(out, "    %q, // %d %s\n", r.Host, r.Requests, plural(r.Requests, "request", "requests"))
	}
	pf(out, "\nPaste into the recorded table of internal/agent/netresults.go, one row for each step you ran,\n")
	pf(out, "with the runtime and the way of signing in, the version from `%s --version`, and Passed or Failed.\n", a)
	pln(out, "A search says where it ran: Where: \"container\" or \"provider\". A failure says what stopped in Note.")
	pln(out)
	for _, s := range agent.Steps() {
		extra := ""
		if s == agent.StepSearch {
			extra = ` Where: "WHERE",`
		}
		// WAY, PASSED_OR_FAILED, VERSION and WHERE are not valid: the test of the table fails until each is set.
		pf(out, "    {Agent: agent.%s, Runtime: agent.RuntimeDocker, SignIn: \"WAY\", Step: agent.Step%s, Status: \"PASSED_OR_FAILED\", Version: \"VERSION\", Date: \"%s\",%s},\n",
			constName(a), strings.ToUpper(string(s)[:1])+string(s)[1:], date, extra)
	}
}

// RenderDeny prints the table of the second pass: what was refused.
func RenderDeny(out io.Writer, rows []Row) {
	var refused []Row
	for _, r := range rows {
		if r.Refused > 0 {
			refused = append(refused, r)
		}
	}
	if len(refused) == 0 {
		pln(out, "Nothing was refused.")
		return
	}
	table(out, refused)
	pln(out, "\nThese hosts were refused. A host is needed only if something stopped working while it was refused:")
	pln(out, "a step that failed, a login that did not finish, a search with no result. If every step passed, the host stays in Undecided or Never.")
	pln(out, "If a step failed, note the host in the Note of the Failed row, move the host to Always, and run the steps again.")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func constName(a agent.Agent) string {
	if a == agent.OpenCode {
		return "OpenCode"
	}
	s := string(a)
	return strings.ToUpper(s[:1]) + s[1:]
}

// pf and pln print to the report. A failed write to a terminal is not worth stopping for.
func pf(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }
func pln(w io.Writer, a ...any)               { _, _ = fmt.Fprintln(w, a...) }
