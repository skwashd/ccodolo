package cmd

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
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

// The judge has a stop of its own on Apple's runtime, which did not go with the
// other one.
func TestAppleJudgeStopStays(t *testing.T) {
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
