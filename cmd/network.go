package cmd

import (
	"errors"
	"fmt"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

// What [network] does today: on Docker, with unknown = "deny" or "allow", it
// limits where the agent's container can connect. The rest is read and checked
// and not enforced, and a setting that cannot be enforced stops the launch: see
// "Never Fake a Limit" in docs/PRODUCT.md. Each later task takes one of these
// stops away.
//
// Secrets are fetched after these stops, so the check that each name in
// [network.credentials] has a value (config.CheckCredentialValues) is not wired
// here. The launch that swaps credentials calls it where it has them.
var (
	// errNetworkCredentials stops a launch with [network.credentials]. The proxy
	// does not swap a placeholder for the real value yet, so the agent would
	// get a placeholder that nothing replaces.
	errNetworkCredentials = errors.New("[network.credentials] is not ready in this version of ccodolo: the proxy does not swap a placeholder for the real value yet, so the agent would not get a working credential. " +
		"Remove [network.credentials] to launch with [network], or set enabled = false in [network]. --build-only, --exec and `ccodolo dump` still work")
	// errNetworkJudge stops a launch with unknown = "judge".
	errNetworkJudge = errors.New(`unknown = "judge" is not ready in this version of ccodolo: nothing asks the judge yet, so every unknown host would be refused and the agent would not be limited the way you asked. ` +
		`Use unknown = "deny" or "allow", or set enabled = false in [network]. --build-only, --exec and ` + "`ccodolo dump` still work")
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
	if len(cfg.Network.CredentialNames()) > 0 {
		return errNetworkCredentials
	}
	if cfg.Network.Unknown == "judge" {
		return errNetworkJudge
	}
	return nil
}
