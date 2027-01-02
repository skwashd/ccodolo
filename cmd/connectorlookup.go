package cmd

import (
	"context"
	"fmt"
	"io"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/extensions"
	"github.com/skwashd/ccodolo/internal/project"
)

// dockerLookup runs the project's image once and returns what the agent
// printed. A seam, like dockerBuild, so tests need no container.
var dockerLookup = docker.Lookup

// dockerCPULimit asks the engine for the CPU limit of a container. A seam, so
// tests ask no engine.
var dockerCPULimit = docker.CPULimit

// connectorLookup is how one agent is asked for its connectors: the
// arguments to add to the image's entrypoint, and the reader of the answer.
type connectorLookup struct {
	spec  docker.LookupSpec
	parse func(output string) ([]extensions.Connector, error)
}

// lookupFor returns the lookup of an agent that has connectors.
//
// Claude Code reads `claude mcp list` with the settings files left out
// (`--setting-sources ""`): ccodolo writes disableClaudeAiConnectors there,
// and no flag undoes it. Codex answers app/list from `codex app-server`,
// which ends at end of input before it has answered, so its input stays open
// until the answer is in. The answer is ChatGPT's whole app directory, in
// pages: More asks for each next one.
func lookupFor(a agent.Agent) (connectorLookup, error) {
	switch a {
	case agent.Claude:
		return connectorLookup{
			spec:  docker.LookupSpec{Args: []string{"--setting-sources", "", "mcp", "list"}},
			parse: extensions.ParseClaudeMCPList,
		}, nil
	case agent.Codex:
		argv, stdin := extensions.CodexAppListCommand()
		return connectorLookup{
			spec:  docker.LookupSpec{Args: argv[1:], Stdin: stdin, More: extensions.CodexAppListMore, Answered: extensions.CodexAppListAnswered},
			parse: extensions.ParseCodexAppList,
		}, nil
	}
	return connectorLookup{}, fmt.Errorf("%s has no connector lookup", a)
}

// lookupRun is a lookup whose image is built: what is left is to run it. The
// build prints on the terminal, so it comes first, before a screen opens.
type lookupRun struct {
	rt          docker.Runtime
	merged      *config.Config
	project     string
	projectPath string
	imageTag    string
	cpus        int
	agent       agent.Agent
	lookup      connectorLookup
}

// prepareLookup checks the host, makes the agent's directories, builds the
// image for merged (the configuration chosen so far, merged with the global
// config) and works out the CPU limit. It asks the agent nothing.
func prepareLookup(projectName, projectPath string, a agent.Agent, merged *config.Config) (*lookupRun, error) {
	lk, err := lookupFor(a)
	if err != nil {
		return nil, err
	}
	meta, err := agent.Get(a)
	if err != nil {
		return nil, err
	}
	rt, err := docker.ParseRuntime(merged.Runtime)
	if err != nil {
		return nil, err
	}
	if err := rt.CheckHost(); err != nil {
		return nil, err
	}
	// The lookup mounts the agent's directories, and a mount source must exist.
	if err := project.EnsureDirs(projectPath, meta.ConfigDir, meta.LaunchDirs()...); err != nil {
		return nil, fmt.Errorf("setting up project directories: %w", err)
	}
	imageTag, err := buildProjectImage(rt, merged, projectName, projectPath, false)
	if err != nil {
		return nil, fmt.Errorf("building image: %w", err)
	}
	// Asked here and not in run: it can take seconds, and run goes on behind
	// a screen. The warning about an engine that cannot limit CPU is left to
	// the launch, where the container stays. A lookup lasts seconds.
	cpus := dockerCPULimit(rt, merged, io.Discard)
	return &lookupRun{rt: rt, merged: merged, project: projectName, projectPath: projectPath, imageTag: imageTag, cpus: cpus, agent: a, lookup: lk}, nil
}

// run asks the agent for its connectors in the built image, and saves the
// table. Nothing is saved unless every step worked, so a failure leaves the
// old table as it was. Nothing but the parsed names, URLs and IDs is saved.
// The container's standard error goes to stderr, which a screen must not
// let reach the terminal. Cancelling ctx ends the lookup.
func (l *lookupRun) run(ctx context.Context, stderr io.Writer) ([]extensions.Connector, error) {
	out, err := dockerLookup(ctx, l.rt, l.merged, l.project, l.projectPath, l.imageTag, l.cpus, l.lookup.spec, stderr)
	if err != nil {
		return nil, err
	}
	list, err := l.lookup.parse(out)
	if err != nil {
		return nil, err
	}
	if err := extensions.WriteConnectors(l.projectPath, l.agent, list); err != nil {
		return nil, err
	}
	return list, nil
}
