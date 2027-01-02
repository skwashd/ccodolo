package cmd

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

func TestAgentStop(t *testing.T) {
	if err := agentStop(agent.Codex, agent.Verdict{NotRun: agent.Steps()}); err != nil {
		t.Errorf("not run stops the launch: %v", err)
	}
	v := agent.Verdict{Failed: []agent.Result{{Agent: agent.Codex, Runtime: "docker", SignIn: "token", Step: agent.StepRefresh,
		Status: agent.Failed, Version: "1.2.3", Date: "2026-03-04", Note: "auth.example.com was refused"}}}
	err := agentStop(agent.Codex, v)
	if err == nil {
		t.Fatal("a failed step did not stop the launch")
	}
	for _, want := range []string{"codex", "refresh step failed with token on docker", "1.2.3", "2026-03-04", "auth.example.com was refused", "docs/agent-support.md", "enabled = false"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q lacks %q", err, want)
		}
	}
}

// No recorded step has failed, so no agent is stopped, on either runtime. A
// step that was not run stops nothing and adds no line to the launch: the
// record is in docs/agent-support.md. A launch with [network] off is not
// checked at all.
func TestNoAgentIsStoppedToday(t *testing.T) {
	for _, a := range agent.All() {
		cfg := &config.Config{Agent: string(a), Network: &config.NetworkConfig{Unknown: "deny"}}
		if err := checkNetworkAgent(cfg, docker.RuntimeDocker); err != nil {
			t.Errorf("%s: %v", a, err)
		}
	}
	off := &config.Config{Agent: "codex"}
	if err := checkNetworkAgent(off, docker.RuntimeDocker); err != nil {
		t.Error(err)
	}
}
