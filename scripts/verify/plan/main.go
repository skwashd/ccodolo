// Command plan is a helper for scripts/verify/agents.js. It loads a project's
// ccodolo.toml, runs the real extensions.Plan and Apply, and prints the launch
// arguments and environment as JSON, so the real agents can be started with
// exactly what ccodolo would hand them.
//
// Container paths under an agent's config directory, such as
// /home/coder/.claude, are mapped to the -home directory here, in the helper:
// the product code keeps its container paths.
//
// With -lookup-codex it runs the Codex app lookup instead: it starts the given
// Codex binary as `codex app-server`, feeds it what extensions.CodexAppList*
// say to, and prints what extensions.ParseCodexAppList makes of the answer.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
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
	lookupCodex := flag.String("lookup-codex", "", "path of the codex binary: run the app lookup with HOME set to -home, and print its result")
	flag.Parse()
	if *lookupCodex != "" {
		return runCodexLookup(*lookupCodex, *home)
	}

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

// runCodexLookup asks the real Codex for the account's apps the way the
// product does: the first request, then each request CodexAppListMore gives,
// with the input open until CodexAppListAnswered. It prints the connectors,
// or the error, as JSON. The container run itself (docker.Lookup) is not part
// of this: it has its own tests.
func runCodexLookup(bin, home string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	argv, stdin := extensions.CodexAppListCommand()
	// The image's entrypoint puts this argument first.
	cmd := exec.CommandContext(ctx, bin, append([]string{"--dangerously-bypass-approvals-and-sandbox"}, argv[1:]...)...)
	cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH")}
	cmd.Dir = home
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if _, err := io.WriteString(in, stdin); err != nil {
		return err
	}
	var output strings.Builder
	requests, sent := 1, ""
	r := bufio.NewReaderSize(out, 1<<20)
	for {
		line, err := r.ReadString('\n')
		output.WriteString(line)
		if err != nil {
			break
		}
		if more := extensions.CodexAppListMore(output.String()); more != "" && more != sent {
			sent = more
			requests++
			if _, err := io.WriteString(in, more); err != nil {
				break
			}
		}
		if extensions.CodexAppListAnswered(output.String()) {
			break
		}
	}
	_ = in.Close()
	cancel() // the server may wait for more work: the answer is in
	_ = cmd.Wait()

	list, err := extensions.ParseCodexAppList(output.String())
	result := map[string]any{"connectors": list, "requests": requests, "noLinkedApps": errors.Is(err, extensions.ErrNoLinkedApps)}
	if err != nil {
		result["error"] = err.Error()
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
