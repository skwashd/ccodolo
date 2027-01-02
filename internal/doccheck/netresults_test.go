package doccheck

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
)

// The status table of docs/agent-support.md says what the record of
// internal/agent/netresults.go holds, and where the agent's hosts came from.
// The docs repeat no version or date: they stay in the code.
func TestDocsNetworkResultsTable(t *testing.T) {
	rows := docTable(t, "docs/agent-support.md", "| Agent | Login | Task | Search | Refresh | Hosts |")
	got := map[string][]string{}
	for _, r := range rows {
		if len(r) != 6 {
			t.Fatalf("row %q has %d cells, want 6", r, len(r))
		}
		got[strings.Trim(r[0], "`")] = r[1:]
	}
	if len(got) != len(agent.All()) {
		t.Errorf("the docs list %d agents, there are %d", len(got), len(agent.All()))
	}
	for _, a := range agent.All() {
		cells, ok := got[string(a)]
		if !ok {
			t.Errorf("the docs have no row for %s", a)
			continue
		}
		for i, s := range agent.Steps() {
			if want := stepCell(a, s); cells[i] != want {
				t.Errorf("%s, %s: the docs say %q, the record says %q", a, s, cells[i], want)
			}
		}
		m, err := agent.Get(a)
		if err != nil {
			t.Fatal(err)
		}
		want := "None"
		switch {
		case m.Network.Observed && m.Network.Spike:
			want = "From the spike"
		case m.Network.Observed:
			want = "Recorded"
		}
		if cells[4] != want {
			t.Errorf("%s, hosts: the docs say %q, the code says %q", a, cells[4], want)
		}
	}
}

// stepCell is Passed when every result of the step passed, Failed when any
// failed, and Not run when every one was not run.
func stepCell(a agent.Agent, s agent.Step) string {
	var passed, failed, notRun int
	for _, r := range agent.Results(a) {
		if r.Step != s {
			continue
		}
		switch r.Status {
		case agent.Passed:
			passed++
		case agent.Failed:
			failed++
		default:
			notRun++
		}
	}
	switch {
	case failed > 0:
		return "Failed"
	case notRun == 0:
		return "Passed"
	case passed == 0:
		return "Not run"
	}
	return "Partly"
}
