// Command plan is a helper for scripts/verify/agents.js. It loads a project's
// ccodolo.toml, runs the real extensions.Plan and Apply, and prints the launch
// arguments and environment as JSON, so the real agents can be started with
// exactly what ccodolo would hand them.
//
// Container paths such as /home/coder/.claude are mapped to the -home
// directory here, in the helper: the product code keeps its container paths.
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
	args := make([]string, len(l.Args))
	for i, s := range l.Args {
		args[i] = strings.ReplaceAll(s, "/home/coder", *home)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{"args": args, "env": l.Env})
}
