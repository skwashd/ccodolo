package cmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

func TestAgentWarnings(t *testing.T) {
	other := "something else"
	unobserved := netpolicy.UnobservedWarning("codex")
	spike := agent.NetworkHosts{Observed: true, Spike: true}

	t.Run("passed says nothing", func(t *testing.T) {
		in := []string{other}
		if got := agentWarnings(agent.Claude, "docker", spike, agent.Verdict{}, in); !slices.Equal(got, in) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("failed leaves the warnings, because the launch has stopped", func(t *testing.T) {
		v := agent.Verdict{Failed: []agent.Result{{Step: agent.StepLogin}}}
		in := []string{other}
		if got := agentWarnings(agent.Claude, "docker", spike, v, in); !slices.Equal(got, in) {
			t.Errorf("got %q", got)
		}
	})
	t.Run("not run, spike", func(t *testing.T) {
		v := agent.Verdict{NotRun: agent.Steps()}
		got := agentWarnings(agent.Claude, "docker", spike, v, []string{other})
		if len(got) != 2 || got[1] != other {
			t.Fatalf("got %q", got)
		}
		for _, want := range []string{"claude is untested with [network] on docker", "login, task, search and refresh", "spike", "docs/agent-support.md"} {
			if !strings.Contains(got[0], want) {
				t.Errorf("%q lacks %q", got[0], want)
			}
		}
	})
	t.Run("not run, not observed, one message", func(t *testing.T) {
		v := agent.Verdict{NotRun: []agent.Step{agent.StepSearch}}
		got := agentWarnings(agent.Codex, "docker", agent.NetworkHosts{}, v, []string{unobserved})
		if len(got) != 1 {
			t.Fatalf("want one message, got %q", got)
		}
		for _, want := range []string{"codex is untested", "its search steps were not run", "none is allowed for it", "whatever unknown is"} {
			if !strings.Contains(got[0], want) {
				t.Errorf("%q lacks %q", got[0], want)
			}
		}
		if strings.Contains(got[0], "not been observed") {
			t.Errorf("the old warning leaked: %q", got[0])
		}
	})
}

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

// Every agent is untested today, and a launch with [network] off says nothing.
func TestNetworkAgentWarningsToday(t *testing.T) {
	for _, a := range agent.All() {
		cfg := &config.Config{Agent: string(a), Network: &config.NetworkConfig{Unknown: "deny"}}
		if err := checkNetworkAgent(cfg, docker.RuntimeDocker); err != nil {
			t.Errorf("%s: %v", a, err)
		}
		in, err := cfg.NetworkInput()
		if err != nil {
			t.Fatal(err)
		}
		p, err := netpolicy.Build(in)
		if err != nil {
			t.Fatal(err)
		}
		got := networkAgentWarnings(cfg, docker.RuntimeDocker, p.Warnings)
		if len(got) == 0 || !strings.HasPrefix(got[0], string(a)+" is untested with [network]") {
			t.Errorf("%s: %q", a, got)
		}
		for _, w := range got {
			if strings.Contains(w, "not been observed") {
				t.Errorf("%s: two messages about hosts: %q", a, got)
			}
		}
	}
	off := &config.Config{Agent: "codex"}
	if err := checkNetworkAgent(off, docker.RuntimeDocker); err != nil {
		t.Error(err)
	}
}
