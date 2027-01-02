package cmd

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/judge"
)

// TestAppleNetworkStopIsGone pins that runtime = "apple" with [network] on launches.
//
// The stop went after a person ran scripts/verify.sh apple on a Mac with both
// sidecars and no check failed: "The Apple Runtime Checklist" in
// docs/development/testing.md has the versions and the result. The variable
// stays, so the stop can come back in one line, and this shows that it still
// guards what it guarded: with it false, the launch stops with the message.
func TestAppleNetworkStopIsGone(t *testing.T) {
	if !appleNetworkVerified {
		t.Fatal("appleNetworkVerified is false, so [network] on Apple's runtime is stopped again. If a run of scripts/verify.sh apple failed, say which in docs/development/testing.md and change this test in the same commit")
	}
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "deny"}}
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err != nil {
		t.Fatalf("[network] on Apple's runtime stopped: %v", err)
	}
	// Docker is not stopped, and a config with [network] off is not either.
	if err := checkNetworkReady(cfg, docker.RuntimeDocker); err != nil {
		t.Errorf("Docker: %v", err)
	}
	if err := checkNetworkReady(&config.Config{Agent: "claude"}, docker.RuntimeApple); err != nil {
		t.Errorf("[network] off: %v", err)
	}
	// The variable is still the stop.
	appleNetworkVerified = false
	t.Cleanup(func() { appleNetworkVerified = true })
	err := checkNetworkReady(cfg, docker.RuntimeApple)
	if err == nil || !strings.Contains(err.Error(), "not ready on Apple's runtime") {
		t.Fatalf("with the variable false, [network] on Apple's runtime did not stop: %v", err)
	}
}

// The judge has no stop of its own on Apple's runtime: it goes with the one for [network].
func TestAppleJudgeIsReadyWithTheRest(t *testing.T) {
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge"}}
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err != nil {
		t.Errorf("the judge on Apple's runtime stopped: %v", err)
	}
	// Docker's name for the host is taken there too: a rule of the user's makes it. The proxy is
	// given no --add-host, which Apple's runtime does not have.
	cfg.Network.Judge = &config.NetworkJudge{URL: "http://host.docker.internal:8000"}
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err != nil {
		t.Errorf("host.docker.internal on Apple's runtime: %v", err)
	}
	reach := judge.Reach{Host: "host.docker.internal", HostGateway: true}
	if got := proxyAddHosts(reach, docker.RuntimeApple); got != nil {
		t.Errorf("--add-host on Apple's runtime: %v", got)
	}
	if got := proxyAddHosts(reach, docker.RuntimeDocker); len(got) != 1 || got[0] != docker.HostGatewayAddHost {
		t.Errorf("--add-host on Docker: %v", got)
	}
	if got := proxyAddHosts(judge.Reach{Host: "10.0.0.5"}, docker.RuntimeDocker); got != nil {
		t.Errorf("--add-host for an address: %v", got)
	}
	appleNetworkVerified = false
	t.Cleanup(func() { appleNetworkVerified = true })
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err == nil {
		t.Error("with the variable false, the judge on Apple's runtime did not stop")
	}
}

// On Apple's runtime the launch says that the limit is weaker.
func TestNetworkLaunchLinesSayWhatAppleIs(t *testing.T) {
	apple := strings.Join(networkLaunchLines(networkLaunchInfo{Unknown: "deny", Apple: true}), "\n")
	if !strings.Contains(apple, "On Apple's runtime") || !strings.Contains(apple, "weaker than Docker's") || !strings.Contains(apple, "docs/SECURITY.md") {
		t.Errorf("lines = %s", apple)
	}
	if dock := strings.Join(networkLaunchLines(networkLaunchInfo{Unknown: "deny"}), "\n"); strings.Contains(dock, "Apple") {
		t.Errorf("the lines for Docker mention Apple's runtime: %s", dock)
	}
}
