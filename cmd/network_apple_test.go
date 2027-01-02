package cmd

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

// TestAppleNetworkStopStays pins the stop for runtime = "apple" with [network] on.
//
// The launch behind it is built and unit tested, and none of it has run on a Mac.
// A limit that has not been seen to hold is a faked one (docs/PRODUCT.md), so
// this fails if someone turns the stop off. Taking it away is a change to one
// line, appleNetworkVerified in cmd/network.go, and to this test, in a commit that
// also records the macOS and container versions in docs/development/testing.md.
// Do it only after a person has run scripts/verify.sh apple on a Mac with both
// sidecars and every line PASSed: see "The Apple Runtime Checklist" there.
func TestAppleNetworkStopStays(t *testing.T) {
	if appleNetworkVerified {
		t.Fatal("appleNetworkVerified is true, and no one has run scripts/verify.sh apple on a Mac. If someone has, and every check passed, update this test and docs/development/testing.md in the same commit")
	}
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}}
	err := checkNetworkReady(cfg, docker.RuntimeApple)
	if err == nil || !strings.Contains(err.Error(), "not ready on Apple's runtime") {
		t.Fatalf("[network] on Apple's runtime did not stop: %v", err)
	}
	// Docker is not stopped, and a config with [network] off is not either.
	if err := checkNetworkReady(cfg, docker.RuntimeDocker); err != nil {
		t.Errorf("Docker: %v", err)
	}
	if err := checkNetworkReady(&config.Config{Agent: "claude"}, docker.RuntimeApple); err != nil {
		t.Errorf("[network] off: %v", err)
	}
}

// Taking the stop away is the one line, and it is only that: with it true, the
// other stops still apply on Apple's runtime.
func TestAppleNetworkStopIsOneVariable(t *testing.T) {
	was := appleNetworkVerified
	appleNetworkVerified = true
	t.Cleanup(func() { appleNetworkVerified = was })
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}}
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err != nil {
		t.Errorf("with the variable true, Apple's runtime still stopped: %v", err)
	}
	cfg.Network.Unknown = "judge"
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err == nil || !strings.Contains(err.Error(), `unknown = "judge" is not ready`) {
		t.Errorf("the judge stop went with it: %v", err)
	}
	cfg.Network.Unknown = "deny"
	cfg.Network.Credentials = map[string][]string{"GH_TOKEN": {"github.com"}}
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err == nil {
		t.Error("the credentials stop went with it")
	}
}

// On Apple's runtime the launch says that the limit is weaker.
func TestNetworkLaunchLinesSayWhatAppleIs(t *testing.T) {
	apple := strings.Join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Apple: true}), "\n")
	if !strings.Contains(apple, "route lock inside the agent's own VM") || !strings.Contains(apple, "weaker than Docker's") {
		t.Errorf("lines = %s", apple)
	}
	if dock := strings.Join(networkLaunchLines(networkLaunchInfo{Unknown: "deny"}), "\n"); strings.Contains(dock, "route lock") {
		t.Errorf("the lines for Docker mention the lock: %s", dock)
	}
}
