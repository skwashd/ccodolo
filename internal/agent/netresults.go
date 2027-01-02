package agent

import (
	"fmt"
	"slices"
)

// The record of what was run with [network] on, for each agent. A person fills it in by editing the one table named
// recorded, below, after the steps in "Recording an Agent" in
// docs/development/testing.md.
//
// Nothing here is a guess. A cell that nobody ran is "not run", which is what
// every cell is until a person has run its step with a real login. The launch
// reads this table: see Verdict.

// Step is one of the four things that a person does with an agent behind the
// proxy.
type Step string

const (
	// StepLogin is a login as a new user.
	StepLogin Step = "login"
	// StepTask is one question that reads and edits a file.
	StepTask Step = "task"
	// StepSearch is a web search. Where says whether it ran in the container or
	// at the provider.
	StepSearch Step = "search"
	// StepRefresh is a session left open past the life of the token, then asked
	// again.
	StepRefresh Step = "refresh"
)

// Steps returns the four steps, in the order that a person runs them.
func Steps() []Step { return []Step{StepLogin, StepTask, StepSearch, StepRefresh} }

// Status is the outcome of a step.
type Status string

const (
	NotRun Status = "not run"
	Passed Status = "passed"
	Failed Status = "failed"
)

// The ways of signing in, as docs/authentication.md lists them for each agent.
const (
	SignInToken       = "token"        // a token the agent's docs name, passed in
	SignInAPIKey      = "api key"      // an API key passed in
	SignInBrowser     = "browser"      // a browser login inside the container
	SignInDevice      = "device"       // a device flow login
	SignInGH          = "gh login"     // gh auth login inside the container
	SignInProviderKey = "provider key" // the model provider's own key
	SignInSaved       = "saved login"  // a sign in that the agent keeps in the project
)

// The runtimes a result is for. Windows uses Docker.
const (
	RuntimeDocker = "docker"
	RuntimeApple  = "apple"
)

// Runtimes returns the runtimes that a result is kept for.
func Runtimes() []string { return []string{RuntimeDocker, RuntimeApple} }

// signIns are the documented ways of signing in, for each agent. The list is
// the rows of "Agent Logins" and the setup lines of docs/authentication.md, and
// nothing else: a way that the docs do not name is not tested.
var signIns = map[Agent][]string{
	Claude:      {SignInToken, SignInBrowser},
	Codex:       {SignInToken, SignInAPIKey, SignInBrowser, SignInDevice},
	Copilot:     {SignInToken, SignInGH},
	Kiro:        {SignInAPIKey, SignInDevice},
	Antigravity: {SignInAPIKey, SignInBrowser},
	OpenCode:    {SignInProviderKey, SignInSaved},
}

// SignIns returns the ways of signing in that are tested for the agent.
func SignIns(a Agent) []string { return slices.Clone(signIns[a]) }

// Result is what one step gave, for one agent, runtime and way of signing in.
// Version and Date are required for Passed and Failed: the version of the agent
// that ran (its own --version output), and the date as YYYY-MM-DD.
type Result struct {
	Agent   Agent
	Runtime string
	SignIn  string
	Step    Step
	Status  Status
	Version string
	Date    string
	// Where is for StepSearch when it passed or failed: "container" or "provider".
	Where string
	// Note is a short reason, for a failure: what stopped working, and the host.
	Note string
}

// recorded holds every result that is not "not run". Add a row for each step
// that a person ran, and leave the rest out: Lookup answers "not run" for a
// step with no row. TestNetworkResults checks the rows.
var recorded = []Result{
	// A person ran these on OrbStack, in a pass with unknown = "allow" and then a pass with
	// unknown = "deny". The refresh step was not waited for, so it has no row.
	{Agent: Claude, Runtime: RuntimeDocker, SignIn: SignInBrowser, Step: StepLogin, Status: Passed, Version: "2.1.358", Date: "2026-12-30"},
	{Agent: Claude, Runtime: RuntimeDocker, SignIn: SignInBrowser, Step: StepTask, Status: Passed, Version: "2.1.358", Date: "2026-12-30"},
	{Agent: Claude, Runtime: RuntimeDocker, SignIn: SignInBrowser, Step: StepSearch, Status: Passed, Version: "2.1.358", Date: "2026-12-30", Where: "provider"},
	// The maintainer ran these on Apple's runtime, in a real session on this project with unknown = "deny"
	// and a browser login that the project already held, so the login step has no row. The task was a code
	// review that edited a file. Where the search ran was not noted: with unknown = "deny" and no search
	// host in allow, the container could not have reached one, so it is recorded as the provider's.
	{Agent: Claude, Runtime: RuntimeApple, SignIn: SignInBrowser, Step: StepTask, Status: Passed, Version: "2.1.358", Date: "2027-01-01"},
	{Agent: Claude, Runtime: RuntimeApple, SignIn: SignInBrowser, Step: StepSearch, Status: Passed, Version: "2.1.358", Date: "2027-01-01", Where: "provider"},
	// The same two passes for Codex, signed in with a device code. The refresh step was not waited for.
	{Agent: Codex, Runtime: RuntimeDocker, SignIn: SignInDevice, Step: StepLogin, Status: Passed, Version: "0.180.0", Date: "2026-12-30"},
	{Agent: Codex, Runtime: RuntimeDocker, SignIn: SignInDevice, Step: StepTask, Status: Passed, Version: "0.180.0", Date: "2026-12-30"},
	{Agent: Codex, Runtime: RuntimeDocker, SignIn: SignInDevice, Step: StepSearch, Status: Passed, Version: "0.180.0", Date: "2026-12-30", Where: "provider"},
}

// Lookup returns the result of a step in a table. A step with no row is
// "not run".
func Lookup(table []Result, a Agent, runtime, signIn string, s Step) Result {
	for _, r := range table {
		if r.Agent == a && r.Runtime == runtime && r.SignIn == signIn && r.Step == s {
			return r
		}
	}
	return Result{Agent: a, Runtime: runtime, SignIn: signIn, Step: s, Status: NotRun}
}

// Results returns the result of every step, for every way of signing in and
// every runtime, for the agent, from the recorded table.
func Results(a Agent) []Result { return resultsIn(recorded, a) }

func resultsIn(table []Result, a Agent) []Result {
	var out []Result
	for _, rt := range Runtimes() {
		for _, in := range signIns[a] {
			for _, s := range Steps() {
				out = append(out, Lookup(table, a, rt, in, s))
			}
		}
	}
	return out
}

// Verdict is what the launch does with an agent's results on one runtime.
type Verdict struct {
	// Failed are the results that failed. A launch with one stops.
	Failed []Result
	// NotRun are the steps with at least one way of signing in that was not
	// run, in the order of Steps. A launch with one warns.
	NotRun []Step
}

// Passed says that every step passed for every way of signing in.
func (v Verdict) Passed() bool { return len(v.Failed) == 0 && len(v.NotRun) == 0 }

// VerdictFor is Verdict for the recorded table.
func VerdictFor(a Agent, runtime string) Verdict { return verdictIn(recorded, a, runtime) }

// verdictIn is pure. It is strict: the launch cannot tell which way of signing
// in the user took, so one that was not run counts against the agent.
func verdictIn(table []Result, a Agent, runtime string) Verdict {
	var v Verdict
	notRun := map[Step]bool{}
	for _, in := range signIns[a] {
		for _, s := range Steps() {
			r := Lookup(table, a, runtime, in, s)
			switch r.Status {
			case Failed:
				v.Failed = append(v.Failed, r)
			case Passed:
			default:
				notRun[s] = true
			}
		}
	}
	for _, s := range Steps() {
		if notRun[s] {
			v.NotRun = append(v.NotRun, s)
		}
	}
	return v
}

// Describe says a failed result in one sentence, with its version and date.
func (r Result) Describe() string {
	s := fmt.Sprintf("the %s step failed with %s on %s", r.Step, r.SignIn, r.Runtime)
	if r.Version != "" || r.Date != "" {
		s += fmt.Sprintf(" (version %s, %s)", r.Version, r.Date)
	}
	if r.Note != "" {
		s += ": " + r.Note
	}
	return s
}
