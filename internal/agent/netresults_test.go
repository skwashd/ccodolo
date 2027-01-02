package agent

import (
	"slices"
	"testing"
	"time"
)

func TestNetworkResults(t *testing.T) {
	seen := map[[4]string]bool{}
	for _, r := range recorded {
		if _, ok := signIns[r.Agent]; !ok {
			t.Errorf("%+v: unknown agent", r)
			continue
		}
		if !slices.Contains(Runtimes(), r.Runtime) {
			t.Errorf("%+v: unknown runtime", r)
		}
		if !slices.Contains(signIns[r.Agent], r.SignIn) {
			t.Errorf("%+v: %s has no such way of signing in: see docs/authentication.md", r, r.Agent)
		}
		if !slices.Contains(Steps(), r.Step) {
			t.Errorf("%+v: unknown step", r)
		}
		key := [4]string{string(r.Agent), r.Runtime, r.SignIn, string(r.Step)}
		if seen[key] {
			t.Errorf("%+v: two rows for one step", r)
		}
		seen[key] = true
		switch r.Status {
		case NotRun:
			t.Errorf("%+v: leave a step that was not run out of the table", r)
		case Passed, Failed:
			if r.Version == "" || r.Version[0] < '0' || r.Version[0] > '9' {
				t.Errorf("%+v: a result needs the version of the agent, as its --version says", r)
			}
			if _, err := time.Parse("2006-01-02", r.Date); err != nil {
				t.Errorf("%+v: a result needs a date as YYYY-MM-DD", r)
			}
			if r.Step == StepSearch && r.Where != "container" && r.Where != "provider" {
				t.Errorf("%+v: a search result says where it ran: container or provider", r)
			}
			if r.Status == Failed && r.Note == "" {
				t.Errorf("%+v: a failure says what stopped", r)
			}
		default:
			t.Errorf("%+v: unknown status", r)
		}
	}
}

// Every agent has a result for every step, for each way and each runtime.
func TestEveryAgentHasEveryStep(t *testing.T) {
	for _, a := range All() {
		if len(SignIns(a)) == 0 {
			t.Errorf("%s has no way of signing in", a)
		}
		got := Results(a)
		if want := len(Runtimes()) * len(SignIns(a)) * len(Steps()); len(got) != want {
			t.Errorf("%s has %d results, want %d", a, len(got), want)
		}
		for _, r := range got {
			if r.Status == "" {
				t.Errorf("%+v has no status", r)
			}
		}
	}
}

// Observed is true only when the login, the task and the search have a result, or the list is
// from the spike and says so. The refresh step takes hours to wait for, so the maintainer chose
// that it does not hold a list back: the launch warns while it has no result.
func TestObservedNeedsResults(t *testing.T) {
	for _, a := range All() {
		m, err := Get(a)
		if err != nil {
			t.Fatal(err)
		}
		n := m.Network
		if n.Spike && !n.Observed {
			t.Errorf("%s: Spike without Observed", a)
		}
		if !n.Observed {
			if len(n.Always)+len(n.Connectors)+len(n.Undecided)+len(n.Never) != 0 {
				t.Errorf("%s: hosts are listed but Observed is false: a host goes in a list only when it was seen", a)
			}
			continue
		}
		if n.Spike {
			continue
		}
		for _, s := range Steps() {
			if s == StepRefresh {
				continue
			}
			ran := false
			for _, r := range Results(a) {
				ran = ran || (r.Step == s && r.Status != NotRun)
			}
			if !ran {
				t.Errorf("%s: Observed is true, but the %s step has no result", a, s)
			}
		}
	}
	// The only list that is not from a recording is Claude Code's, from the spike.
	for _, a := range All() {
		m, _ := Get(a)
		if m.Network.Spike != (a == Claude) {
			t.Errorf("%s: Spike = %v", a, m.Network.Spike)
		}
	}
}

// Today nobody has run a step with a real login.
func TestNothingRunYet(t *testing.T) {
	if len(recorded) != 0 {
		t.Skip("results have been recorded")
	}
	for _, a := range All() {
		v := VerdictFor(a, RuntimeDocker)
		if len(v.Failed) != 0 || !slices.Equal(v.NotRun, Steps()) {
			t.Errorf("%s: %+v", a, v)
		}
	}
}

func TestVerdict(t *testing.T) {
	ok := func(a Agent, rt, in string, s Step) Result {
		return Result{Agent: a, Runtime: rt, SignIn: in, Step: s, Status: Passed, Version: "1.0.0", Date: "2026-01-02"}
	}
	var all []Result
	for _, in := range signIns[Kiro] {
		for _, s := range Steps() {
			all = append(all, ok(Kiro, RuntimeDocker, in, s))
		}
	}
	t.Run("passed", func(t *testing.T) {
		v := verdictIn(all, Kiro, RuntimeDocker)
		if !v.Passed() {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("not run on the other runtime", func(t *testing.T) {
		v := verdictIn(all, Kiro, RuntimeApple)
		if v.Passed() || len(v.Failed) != 0 || !slices.Equal(v.NotRun, Steps()) {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("one way not run", func(t *testing.T) {
		v := verdictIn(all[:len(all)-1], Kiro, RuntimeDocker)
		if !slices.Equal(v.NotRun, []Step{StepRefresh}) || len(v.Failed) != 0 {
			t.Fatalf("%+v", v)
		}
	})
	t.Run("failed", func(t *testing.T) {
		bad := slices.Clone(all)
		bad[1].Status = Failed
		bad[1].Note = "api.example.com refused"
		v := verdictIn(bad, Kiro, RuntimeDocker)
		if v.Passed() || len(v.Failed) != 1 || v.Failed[0].Step != StepTask {
			t.Fatalf("%+v", v)
		}
		if got := v.Failed[0].Describe(); got != "the task step failed with api key on docker (version 1.0.0, 2026-01-02): api.example.com refused" {
			t.Fatalf("%q", got)
		}
	})
}

func TestStepNames(t *testing.T) {
	for _, tc := range []struct {
		in   []Step
		want string
	}{
		{nil, ""}, {[]Step{StepLogin}, "login"},
		{[]Step{StepLogin, StepTask}, "login and task"},
		{Steps(), "login, task, search and refresh"},
	} {
		if got := StepNames(tc.in); got != tc.want {
			t.Errorf("%v: %q", tc.in, got)
		}
	}
}
