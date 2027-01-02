package docker

import (
	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/tool"
)

// The golden files pin the shape of the template and the staging and hashing
// logic. They are rendered from these stand ins, with made up names, images and
// versions, so a bump of an agent or tool pin in the catalog never changes
// them. Rule 1 of plans/network-and-git: with no sidecar section on, the
// Dockerfile and the image tag are byte for byte what they were.

// standInAgent is an npm style agent.
var standInAgent = agent.Meta{
	InstallCmd: "RUN npm install -g example-agent@0.0.1",
	Entrypoint: []string{"example-agent", "--yes"},
	ExtraEnv:   map[string]string{"EXAMPLE_HOME": "/home/coder/.example", "EXAMPLE_FLAG": "1"},
}

// standInTools has a runtime that turns the npm config on, a tool with a
// startup hook, and one with a path entry and an environment variable.
var standInTools = []tool.ResolvedTool{
	{
		Tool: tool.Tool{Name: "nodejs", SourceImage: "registry.invalid/node", PathEntries: []string{"/usr/local/node/bin"}},
		Tag:  "0.0.1-slim",
		DockerLines: []string{
			"COPY --from=registry.invalid/node:0.0.1-slim /usr/local/bin/node /usr/local/bin/node",
		},
	},
	{
		Tool:        tool.Tool{Name: "exampletool", EnvVars: map[string]string{"EXAMPLE_TOOL_HOME": "/opt/exampletool"}, StartupHook: "printf '%s\\n' \"$EXAMPLE_TOKEN\" | exampletool login", StartupHookVars: []string{"EXAMPLE_TOKEN"}},
		Tag:         "0.0.2",
		DockerLines: []string{"RUN echo install exampletool 0.0.2"},
	},
}

// goldenConfigs are the configs rendered with the stand ins above.
var goldenConfigs = map[string]*config.Config{
	"default": {Agent: "claude"},
	"steps": {
		Agent: "claude",
		Build: config.BuildConfig{
			RootSteps:   []string{"RUN echo root"},
			CustomSteps: []string{"RUN echo custom"},
		},
	},
}
