package extensions

import "github.com/skwashd/ccodolo/internal/agent"

// planCodex turns Apps off unless account_connectors = true. mcp and plugins
// are not enforced for Codex yet.
func planCodex(in *input) (Launch, error) {
	if err := unsupported(agent.Codex, in.cfg); err != nil {
		return Launch{}, err
	}
	var l Launch
	if !connectorsOn(in.cfg) {
		l.Args = append(l.Args, "--disable", "apps")
	}
	return l, nil
}
