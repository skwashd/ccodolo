package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/extensions"
)

// This file is the setup flow for mcp and account_connectors, for a new
// project and for --reconfigure: the flags first, then the one screen
// (extconfig.go) when no flag was given. The screen is a seam, so tests need
// no terminal.

// extScreen shows the screen. A variable so tests can replace the terminal.
var extScreen = runExtConfig

// connectorAgent reports whether the agent has account connectors.
func connectorAgent(name string) bool {
	return name == string(agent.Claude) || name == string(agent.Codex)
}

// extFlow carries the state of one setup run. projectCfg is the project file's
// own config, changed in place; global is the global file alone.
type extFlow struct {
	out         io.Writer
	flags       extFlags
	screens     bool // show the screen
	isNew       bool // a new project: no login yet, so no fetch
	project     string
	projectPath string
	global      *config.Config
	projectCfg  *config.Config
	// prepare builds the image for the lookup (its output goes to the
	// terminal, so it runs before the screen opens).
	prepare func(a agent.Agent, merged *config.Config) (*lookupRun, error)
}

func (f *extFlow) agentName() string {
	switch {
	case f.projectCfg.Agent != "":
		return f.projectCfg.Agent
	case f.global.Agent != "":
		return f.global.Agent
	}
	return "claude"
}

func (f *extFlow) merged() *config.Config {
	m := config.Merge(f.global, f.projectCfg)
	m.Agent = f.agentName()
	return m
}

func (f *extFlow) printf(format string, a ...any) {
	_, _ = fmt.Fprintf(f.out, format, a...)
}

// run applies the flags, shows the screen when screens is set, and checks the
// result.
func (f *extFlow) run() error {
	before := snapshotExt(f.projectCfg)
	if err := applyExtFlags(f.projectCfg, f.global, f.flags); err != nil {
		return err
	}
	if f.screens {
		res, err := f.showScreen()
		if err != nil {
			return err
		}
		if res.Cfg != nil {
			f.projectCfg.MCP = res.Cfg.MCP
			f.projectCfg.AccountConnectors = res.Cfg.AccountConnectors
			f.projectCfg.MCPServers = res.Cfg.MCPServers
		}
	}
	// A run that changed nothing is not held up by what the files already
	// hold: the launch checks that.
	if _, changed := extDiffLines(before, f.projectCfg, f.global); !changed {
		return nil
	}
	return checkExt(f.projectCfg, f.global, true)
}

// showScreen builds what the screen needs and shows it. For an existing
// project of an agent with connectors the image is built first and the
// lookup runs behind the screen.
func (f *extFlow) showScreen() (extScreenResult, error) {
	name := f.agentName()
	in := extScreenInput{
		Agent: name, Project: f.project, Global: f.global, Cfg: f.projectCfg, IsNew: f.isNew,
		Reload: f.reloadServers,
	}
	stop := func() {}
	if connectorAgent(name) && !f.isNew {
		a := agent.Agent(name)
		table, err := extensions.ReadConnectors(f.projectPath, a)
		if err != nil {
			return extScreenResult{}, err
		}
		in.Table = table
		f.printf("Preparing the image to ask the %s account for its connectors.\n", a)
		run, err := f.prepare(a, f.merged())
		if err != nil {
			in.FetchErr = err
		} else {
			in.Fetch, stop = backgroundLookup(run)
		}
	}
	// Whatever way the screen ends, a lookup still running is ended and
	// waited for, so no container is left behind.
	defer stop()
	return extScreen(in)
}

// reloadServers reads the server definitions of both files again. A new
// project has no file yet: its servers stay as they are.
func (f *extFlow) reloadServers() (global, project map[string]config.MCPServer, err error) {
	g, err := config.LoadGlobalOnly()
	if err != nil {
		return nil, nil, err
	}
	if f.isNew {
		return g.MCPServers, f.projectCfg.MCPServers, nil
	}
	p, err := config.LoadProjectOnly(f.projectPath)
	if err != nil {
		return nil, nil, err
	}
	return g.MCPServers, p.MCPServers, nil
}

// backgroundLookup returns the fetch the screen calls, and the function that
// ends it. The lookup's standard error is collected, not shown: the screen
// owns the terminal.
func backgroundLookup(run *lookupRun) (fetch func() ([]extensions.Connector, error), stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	var (
		mu      sync.Mutex
		stopped bool
		running chan struct{}
	)
	fetch = func() ([]extensions.Connector, error) {
		mu.Lock()
		if stopped {
			mu.Unlock()
			return nil, errors.New("the lookup was cancelled")
		}
		done := make(chan struct{})
		running = done
		mu.Unlock()
		defer close(done)
		var stderr bytes.Buffer
		return run.run(ctx, &stderr)
	}
	stop = func() {
		cancel()
		mu.Lock()
		stopped = true
		done := running
		mu.Unlock()
		if done != nil {
			<-done
		}
	}
	return fetch, stop
}

// extSetup is one run of the setup flow.
type extSetup struct {
	flags       extFlags
	screens     bool
	isNew       bool
	project     string
	projectPath string
	global      *config.Config
	projectCfg  *config.Config
}

// runExtSetup runs the flags and the screen on the terminal.
func runExtSetup(s extSetup) error {
	f := &extFlow{
		out:   os.Stderr,
		flags: s.flags, screens: s.screens, isNew: s.isNew,
		project: s.project, projectPath: s.projectPath,
		global: s.global, projectCfg: s.projectCfg,
		prepare: func(a agent.Agent, merged *config.Config) (*lookupRun, error) {
			return prepareLookup(s.project, s.projectPath, a, merged)
		},
	}
	return f.run()
}
