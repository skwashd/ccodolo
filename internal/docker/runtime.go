package docker

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"

	"github.com/skwashd/ccodolo/internal/config"
)

// Runtime selects the container CLI backend. The two backends are modeled
// as an enum with a handful of branch points rather than an interface:
// Apple's container CLI is argv-compatible with docker for everything
// ccodolo does except the divergences handled explicitly in runArgs,
// listContainers, and Build's failure hint.
type Runtime string

const (
	// RuntimeDocker is the default backend.
	RuntimeDocker Runtime = config.RuntimeDocker
	// RuntimeApple is Apple's native container CLI (github.com/apple/container).
	// Experimental; requires macOS 26 on Apple Silicon.
	RuntimeApple Runtime = config.RuntimeApple
)

// ParseRuntime maps a config runtime value to a Runtime. Empty means docker.
func ParseRuntime(name string) (Runtime, error) {
	if name == "" {
		return RuntimeDocker, nil
	}
	if !config.ValidRuntime(name) {
		return "", fmt.Errorf("invalid runtime %q, must be one of: %v", name, config.AllRuntimeNames())
	}
	return Runtime(name), nil
}

// Binary returns the CLI executable name for the backend.
func (r Runtime) Binary() string {
	if r == RuntimeApple {
		return "container"
	}
	return "docker"
}

// MinAppleVersion is the oldest release of Apple's container CLI that ccodolo
// runs with. 1.2.0 fixed three faults in what every launch uses: an image
// could take variables from the environment of the CLI (CVE-2026-64786), a
// published port kept unbounded data (CVE-2026-64773), and a build could give
// away a host file outside its context (CVE-2026-64777). ccodolo starts the
// CLI with the user's whole environment and the values of [secrets], so the
// first matters most. docs/SECURITY.md says how far each one reaches.
//
// It also covers what ccodolo needs to run at all: --cap-drop came in 0.12.0,
// and the JSON that `container ls` prints changed shape in 1.0.0.
const MinAppleVersion = "1.2.0"

// appleVersionPattern finds the release in the output of `container
// --version`, which is one line like
// "container CLI version 1.8.0 (build: release, commit: 0123abc)".
var appleVersionPattern = regexp.MustCompile(`(\d+)\.(\d+)\.(\d+)`)

// appleVersion returns the first release number in s.
func appleVersion(s string) (v [3]int, ok bool) {
	m := appleVersionPattern.FindStringSubmatch(s)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1])
	}
	return v, true
}

// checkAppleVersion returns an error when output, from `container
// --version`, names a release older than MinAppleVersion. Output it cannot
// read passes, and so does 0.0.0, which a build from source without a release
// number prints: only a release known to be too old stops a launch.
func checkAppleVersion(output string) error {
	got, ok := appleVersion(output)
	if !ok || got == [3]int{} {
		return nil
	}
	if oldest, _ := appleVersion(MinAppleVersion); slices.Compare(got[:], oldest[:]) >= 0 {
		return nil
	}
	return fmt.Errorf(
		`runtime = "apple" requires version %s or later of Apple's container CLI, and this host has %d.%d.%d: install a newer release from https://github.com/apple/container/releases, or remove runtime = "apple" from ccodolo.toml to use Docker`,
		MinAppleVersion, got[0], got[1], got[2])
}

// CheckHost verifies the host can run this backend. Docker is deliberately
// a no-op: a missing docker binary surfaces at first use, exactly as it
// always has. The Apple runtime hard-fails early with setup instructions,
// so a config with runtime = "apple" still parses and validates on any
// platform but refuses to launch where it cannot deliver VM isolation, or
// where the container CLI is older than MinAppleVersion.
func (r Runtime) CheckHost() error {
	if r != RuntimeApple {
		return nil
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		return fmt.Errorf(
			`runtime = "apple" requires macOS 26 on Apple Silicon (this host is %s/%s); remove runtime = "apple" from ccodolo.toml (or set it to "docker") to use Docker`,
			runtime.GOOS, runtime.GOARCH)
	}
	if _, err := exec.LookPath("container"); err != nil {
		return fmt.Errorf(
			`runtime = "apple" requires Apple's container CLI: install it with "brew install --cask container" and start it with "container system start", or remove runtime = "apple" from ccodolo.toml to use Docker`)
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "container", "--version").Output()
	if err != nil {
		return nil // the launch reports a CLI that does not run
	}
	return checkAppleVersion(string(out))
}
