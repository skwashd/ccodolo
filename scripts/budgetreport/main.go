// Command budgetreport reads the log of one or more sessions of the proxy
// sidecar and prints what the budget for hosts that no rule names counted: per
// registered domain, and the spread across domains. It is how the two limits in
// internal/netpolicy/budget.go are set from real sessions, because they are
// provisional until then.
//
//	go run ./scripts/budgetreport <log file or directory>...
//
// A directory is read for every file in it, which is how a session's logs are
// kept (~/.ccodolo/projects/<project>/sidecar/logs/<session>/). A line of kind
// "budget" holds the count so far, so the last one of a domain in a file is its
// total for that session. A session is a file, or a directory of files taken
// together. It prints numbers and domains. The log holds no request text, and
// this prints none.
package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// Session is what one session counted.
type Session struct {
	Name    string
	Domains map[string]logline.Line
	// Total is the last line for all unknown hosts together.
	Total logline.Line
}

// Read adds the lines of r to s. Lines that are not budget lines are skipped.
func (s *Session) Read(r io.Reader) {
	if s.Domains == nil {
		s.Domains = map[string]logline.Line{}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), logline.MaxLineBytes+1)
	for sc.Scan() {
		l, ok := logline.Parse(sc.Bytes())
		if !ok || l.Kind != logline.KindBudget {
			continue
		}
		if l.Host == "" {
			s.Total = l
			continue
		}
		s.Domains[l.Host] = l
	}
}

// percentile returns the p-th percentile (0 to 100) of a sorted list, by the
// nearest rank.
func percentile(sorted []int, p int) int {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100
	return sorted[min(max(rank, 1), len(sorted))-1]
}

func say(w io.Writer, format string, a ...any) { _, _ = fmt.Fprintf(w, format, a...) }

// Report writes what the sessions counted.
func Report(w io.Writer, sessions []*Session) {
	lim := netpolicy.DefaultBudgetLimits()
	say(w, "limits now (provisional): %d bytes for a domain, %d bytes for all unknown hosts together\n\n", lim.Domain, lim.Total)
	var perDomain, totals []int
	refused := 0
	for _, s := range sessions {
		for _, d := range s.Domains {
			perDomain = append(perDomain, d.Counted)
			refused += d.Rejected
		}
		totals = append(totals, s.Total.Counted)
		say(w, "session %s: %d domains, %d bytes counted in %d requests, %d refused\n", s.Name, len(s.Domains), s.Total.Counted, s.Total.Requests, s.Total.Rejected)
		type row struct {
			host string
			l    logline.Line
		}
		var rows []row
		for h, l := range s.Domains {
			rows = append(rows, row{h, l})
		}
		slices.SortFunc(rows, func(a, b row) int { return b.l.Counted - a.l.Counted })
		for _, r := range rows {
			mark := ""
			if r.l.Rejected > 0 {
				mark = "  REFUSED"
			}
			say(w, "  %-40s %7d bytes %5d requests%s\n", r.host, r.l.Counted, r.l.Requests, mark)
		}
	}
	slices.Sort(perDomain)
	slices.Sort(totals)
	say(w, "\nacross %d sessions and %d domain counts\n", len(sessions), len(perDomain))
	line := func(name string, v []int) {
		say(w, "  %-22s p50 %7d  p90 %7d  p99 %7d  max %7d\n", name, percentile(v, 50), percentile(v, 90), percentile(v, 99), percentile(v, 100))
	}
	line("bytes for a domain", perDomain)
	line("bytes for a session", totals)
	say(w, "  requests refused for the budget in these logs: %d\n", refused)
	say(w, "%s\n", "\nA limit that normal sessions never reach with room to spare, and that is far under what an attacker needs, is the one to set.")
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: budgetreport <log file or directory>...")
		os.Exit(2)
	}
	var sessions []*Session
	for _, arg := range os.Args[1:] {
		s := &Session{Name: filepath.Base(strings.TrimRight(arg, "/"))}
		err := filepath.WalkDir(arg, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			f, err := os.Open(path)
			if err != nil {
				return err
			}
			defer func() { _ = f.Close() }()
			s.Read(f)
			return nil
		})
		if err != nil {
			fmt.Fprintln(os.Stderr, "budgetreport:", err)
			os.Exit(1)
		}
		sessions = append(sessions, s)
	}
	Report(os.Stdout, sessions)
}
