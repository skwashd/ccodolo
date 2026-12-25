package extensions

import (
	"slices"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// planCopilot turns the built-in GitHub servers off unless account_connectors
// = true. mcp and plugins are not enforced for Copilot yet.
func planCopilot(in *input) (Launch, error) {
	if err := unsupported(agent.Copilot, in.cfg); err != nil {
		return Launch{}, err
	}
	return Launch{Args: copilotConnectorArgs(in.cfg)}, nil
}

// copilotConnectorArgs returns the flags that turn off Copilot's built-in
// servers. Listing github-mcp-server in mcp keeps that one: only the other
// built-in is disabled, by name.
func copilotConnectorArgs(cfg *config.Config) []string {
	if connectorsOn(cfg) {
		return nil
	}
	if slices.Contains(cfg.MCP, config.GitHubMCPServer) {
		return []string{"--disable-mcp-server", "githubiq"}
	}
	return []string{"--disable-builtin-mcps"}
}
