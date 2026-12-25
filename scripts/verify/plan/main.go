// Command plan is a helper for scripts/verify/agents.js. It loads a project's
// ccodolo.toml, runs the real extensions.Plan and Apply, and prints the launch
// arguments and environment as JSON, so the real agents can be started with
// exactly what ccodolo would hand them.
//
// Container paths under an agent's config directory, such as
// /home/coder/.claude, are mapped to the -home directory here, in the helper:
// the product code keeps its container paths.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/extensions"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "plan:", err)
		os.Exit(1)
	}
}

func run() error {
	agentName := flag.String("agent", "claude", "agent name")
	project := flag.String("project", "", "project directory (holds ccodolo.toml)")
	workdir := flag.String("workdir", "", "repository directory")
	home := flag.String("home", "", "directory that stands in for /home/coder")
	flag.Parse()

	a, err := agent.Parse(*agentName)
	if err != nil {
		return err
	}
	projectCfg, err := config.LoadProjectOnly(*project)
	if err != nil {
		return err
	}
	cfg := config.Merge(&config.Config{}, projectCfg)
	if err := config.ValidateMerged(cfg); err != nil {
		return err
	}
	l, err := extensions.Plan(a, cfg, *project, *workdir)
	if err != nil {
		return err
	}
	if err := l.Apply(time.Now()); err != nil {
		return err
	}
	for _, n := range l.Notices {
		fmt.Fprintln(os.Stderr, "note:", n)
	}
	for _, n := range l.Warnings {
		fmt.Fprintln(os.Stderr, "warning:", n)
	}
	// Only the agents' config directories are mapped: a path the agent wrote
	// itself (a plugin's cache_path) already holds the throwaway HOME, which
	// may also start with /home/coder.
	mapPaths := strings.NewReplacer(
		"/home/coder/.claude/", *home+"/.claude/",
		"/home/coder/.codex/", *home+"/.codex/",
		"/home/coder/.copilot/", *home+"/.copilot/",
		"/home/coder/.opencode/", *home+"/.opencode/",
		"/home/coder/.local/share/opencode/", *home+"/.local/share/opencode/",
	)
	args := make([]string, len(l.Args))
	for i, s := range l.Args {
		args[i] = mapPaths.Replace(s)
	}
	// Mounts are printed as the product gives them: host path and container
	// path. A scenario that needs a mounted file in the container's / (the
	// managed settings of Claude Code) places the host file itself.
	type mount struct {
		Host      string `json:"host"`
		Container string `json:"container"`
		ReadOnly  bool   `json:"readonly"`
	}
	mounts := make([]mount, len(l.Mounts))
	for i, m := range l.Mounts {
		mounts[i] = mount{m.Host, m.Container, m.ReadOnly}
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args, "env": l.Env, "mounts": mounts})
}
