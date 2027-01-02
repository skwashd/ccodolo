package cmd

import (
	"errors"
	"fmt"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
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

// appleNetworkVerified was the stop for runtime = "apple" with [network] on, and
// is true since a person ran scripts/verify.sh apple on a Mac with both sidecars
// and no check failed: the route lock, the sidecars on two networks, the proxy's
// ports, the forwarder of the tcp entries and the exec of every command as coder.
// docs/development/testing.md, The Apple Runtime Checklist, has the versions, the
// result and the checks that did not run there.
//
// It stays a variable so that the tests can show what it guards, and so that a
// release of the runtime that breaks one of those can be stopped again in one
// line. A limit that has not been seen to hold is a faked one: do not leave it
// true past a failing run.
var appleNetworkVerified = true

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
		return fmt.Errorf("[network] is not ready on %s in this version of ccodolo: it works on Docker and on Apple's runtime only, so the agent would not be limited. "+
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
// behind the proxy, for this runtime. A step that was not run does not stop it
// and is not said at launch: docs/agent-support.md has the record.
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
