package cmd

import (
	"errors"
	"fmt"
	"slices"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// What [network] does today: on Docker, with unknown = "deny" or "allow", it
// limits where the agent's container can connect. The rest is read and checked
// and not enforced, and a setting that cannot be enforced stops the launch: see
// "Never Fake a Limit" in docs/PRODUCT.md. Each later task takes one of these
// stops away.
//
// [network.credentials] has no stop any more: the proxy swaps a placeholder for
// the real value, and a name with no value, a value that is too short, or a
// host that the swap cannot cover stops the launch where it is found (see
// startNetwork and proxywire.CheckSecrets).
var (
	// errNetworkJudgeApple stops a launch with unknown = "judge" on Apple's runtime. On Docker the
	// judge works. How a sidecar in a VM on a Mac reaches a judge that runs on the Mac is not settled:
	// see "Judge Candidates" in docs/development/testing.md. A limit that has not been seen to hold
	// is a faked one, so this stays when appleNetworkVerified goes to true, until a person has run it.
	errNetworkJudgeApple = errors.New(`unknown = "judge" is not ready on Apple's runtime in this version of ccodolo: how the proxy sidecar, which runs in a VM, reaches a judge on the Mac has not been settled or tested, and without it every unknown host would be refused. ` +
		`Use runtime = "docker", or unknown = "deny" or "allow", or set enabled = false in [network]. --build-only, --exec and ` + "`ccodolo dump` still work")
)

// appleNetworkVerified is the stop for runtime = "apple" with [network] on. The
// code behind it is built and unit tested: the route lock, the sidecars on two
// networks, the exec of every command as coder. None of it has run on a Mac, and
// a limit that has not been seen to hold is a faked one.
//
// To take the stop away, change this to true, and the test that pins it
// (TestAppleNetworkStopStays), in one commit that also puts the macOS and
// container versions in docs/development/testing.md. Do it only after a person
// has run scripts/verify.sh apple on a Mac with both sidecars, and every line
// PASSed. The list is "The Apple Runtime Checklist" in that page. A NOT RUN, or a
// check that was skipped because it failed, is not a pass.
var appleNetworkVerified = false

// runtimeLabel names a runtime the way a person says it.
func runtimeLabel(rt docker.Runtime) string {
	if rt == docker.RuntimeApple {
		return `Apple's runtime (runtime = "apple")`
	}
	return fmt.Sprintf("the %s runtime", rt)
}

// checkNetworkReady stops a launch when the merged config turns [network] on
// and something in it cannot be enforced yet, for this runtime and for the
// features it uses. It returns nil with [network] off.
func checkNetworkReady(cfg *config.Config, rt docker.Runtime) error {
	if !cfg.NetworkEnabled() {
		return nil
	}
	appleReady := rt == docker.RuntimeApple && appleNetworkVerified
	if rt != docker.RuntimeDocker && !appleReady {
		return fmt.Errorf("[network] is not ready on %s in this version of ccodolo: it works on Docker only, so the agent would not be limited. "+
			`Use runtime = "docker", or set enabled = false in [network]. --build-only, --exec and `+"`ccodolo dump` still work", runtimeLabel(rt))
	}
	if cfg.Network.Unknown == "judge" && rt == docker.RuntimeApple {
		return errNetworkJudgeApple
	}
	return checkNetworkAgent(cfg, rt)
}

// netAgent returns the agent of the config and the runtime name that its
// results are kept under. An agent that does not parse has no results here: the
// config check says so elsewhere.
func netAgent(cfg *config.Config, rt docker.Runtime) (agent.Agent, string, bool) {
	name := cfg.Agent
	if name == "" {
		name = "claude" // the default a launch applies
	}
	a, err := agent.Parse(name)
	if err != nil {
		return "", "", false
	}
	runtime := agent.RuntimeDocker
	if rt == docker.RuntimeApple {
		runtime = agent.RuntimeApple
	}
	return a, runtime, true
}

// checkNetworkAgent stops a launch when a step of the agent's own check failed
// behind the proxy, for this runtime. A step that was not run does not stop it:
// networkAgentWarnings says so.
func checkNetworkAgent(cfg *config.Config, rt docker.Runtime) error {
	if !cfg.NetworkEnabled() {
		return nil
	}
	a, runtime, ok := netAgent(cfg, rt)
	if !ok {
		return nil
	}
	return agentStop(a, agent.VerdictFor(a, runtime))
}

// agentStop is the stop for a failed step. It is pure.
func agentStop(a agent.Agent, v agent.Verdict) error {
	if len(v.Failed) == 0 {
		return nil
	}
	return fmt.Errorf("[network] does not work with %s: %s. The record is in docs/agent-support.md. Set enabled = false in [network] to launch with an open network. --build-only, --exec and `ccodolo dump` still work",
		a, v.Failed[0].Describe())
}

// networkAgentWarnings returns the warnings of the launch with the agent's
// results folded in. warnings are the policy's.
func networkAgentWarnings(cfg *config.Config, rt docker.Runtime, warnings []string) []string {
	a, runtime, ok := netAgent(cfg, rt)
	if !ok {
		return warnings
	}
	meta, err := agent.Get(a)
	if err != nil {
		return warnings
	}
	return agentWarnings(a, runtime, meta.Network, agent.VerdictFor(a, runtime), warnings)
}

// agentWarnings is pure. It says that an agent with a step that was not run is
// untested, and it folds the policy's warning that the agent's hosts were not
// observed into that message: one message, not two. A passed agent, and one
// that failed (the launch has stopped by then), leave the warnings as they are.
func agentWarnings(a agent.Agent, runtime string, hosts agent.NetworkHosts, v agent.Verdict, warnings []string) []string {
	if v.Passed() || len(v.Failed) != 0 {
		return warnings
	}
	rest := slices.DeleteFunc(slices.Clone(warnings), func(w string) bool { return w == netpolicy.UnobservedWarning(string(a)) })
	msg := fmt.Sprintf("%s is untested with [network] on %s: its %s steps were not run.", a, runtime, agent.StepNames(v.NotRun))
	switch {
	case !hosts.Observed:
		msg += " No hosts are known for it, so none is allowed for it. Put its provider's hosts in allow, whatever unknown is: with unknown = \"allow\" a host that no rule names is still limited by a small budget."
	case hosts.Spike:
		msg += " Its hosts come from one session of the spike, not from these steps."
	}
	msg += " docs/agent-support.md has the record."
	return append([]string{msg}, rest...)
}
