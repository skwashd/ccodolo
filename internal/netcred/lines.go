package netcred

import (
	"fmt"
	"slices"
	"strings"
)

// LaunchInfo is what the launch lines about credentials need. It has names and
// hosts, and never a value.
type LaunchInfo struct {
	// Credentials maps each name in [network.credentials] to its hosts.
	Credentials map[string][]string
	// AgentHosts are the hosts of the agent's own provider, as the policy has
	// them.
	AgentHosts []string
	// Classic are the credentials whose value starts with "ghp_".
	Classic []string
	// Shortened are values that are long, so a window of 64 bytes of each is searched
	// for. Dropped are passed in values that were left out because the proxy looks for
	// at most 64.
	Shortened, Dropped []string
	// Ignored are the passed in values that were too short to search for.
	Ignored []string
	// PassedNames are the variables from passthrough_vars and [secrets] whose values
	// the proxy looks for. A variable is a name and never a value.
	PassedNames []string
}

// LaunchLines returns what the launch says about credentials, one line each. A
// line that starts with "Warning:" is for the person to act on. It is pure, and
// the same whether or not there are credentials, except for the lines that are
// about them.
func LaunchLines(info LaunchInfo) []string {
	var lines []string
	names := make([]string, 0, len(info.Credentials))
	covered := map[string]bool{}
	for n, hosts := range info.Credentials {
		names = append(names, n)
		for _, h := range hosts {
			covered[h] = true
		}
	}
	slices.Sort(names)
	for _, n := range names {
		hosts := slices.Clone(info.Credentials[n])
		slices.Sort(hosts)
		lines = append(lines, fmt.Sprintf("%s is a placeholder in the container. The proxy swaps in the real value only for %s, and those hosts take no other key, token or cookie.", n, strings.Join(hosts, ", ")))
	}
	if len(info.AgentHosts) > 0 {
		var open []string
		for _, h := range info.AgentHosts {
			if !covered[h] {
				open = append(open, h)
			}
		}
		slices.Sort(open)
		switch {
		case len(open) == 0:
			lines = append(lines, "The agent's own provider is pinned: it takes the credential above and no other.")
		default:
			lines = append(lines, fmt.Sprintf("The agent's own provider (%s) is not pinned. A login made in a browser is a token that the agent holds, and the proxy cannot tie it to a host, so that provider stays a way out for anything the agent sends there. To pin it, give the agent an API key in [network.credentials].", strings.Join(open, ", ")))
		}
	}
	for _, n := range info.Classic {
		lines = append(lines, fmt.Sprintf("Warning: %s starts with ghp_, which is a classic GitHub token. A classic token covers every repository its owner can reach, whatever fetch and push say. Make a fine grained token for this project's repositories: docs/network.md says how.", n))
	}
	if len(info.PassedNames) > 0 {
		lines = append(lines, fmt.Sprintf("The proxy looks for the values of %s, from passthrough_vars or [secrets]. They stay in the container as they are, and the proxy refuses them at any host that is not in allow. It cannot tell a token from a setting: a value that is a setting, such as a region name, is refused too at a host whose name has it. Add that host to allow, or move the setting to [environment].", strings.Join(info.PassedNames, ", ")))
	}
	if len(info.Shortened) > 0 {
		lines = append(lines, fmt.Sprintf("%s %s long, so the proxy looks for a window of 64 bytes from the middle of %s, in every form. A request that has the whole value has the window, so it is found. A request that has only the window is found too.", strings.Join(info.Shortened, ", "), plural(len(info.Shortened), "is", "are"), plural(len(info.Shortened), "it", "each")))
	}
	if len(info.Dropped) > 0 {
		lines = append(lines, fmt.Sprintf("Warning: %s %s not searched for. The proxy looks for at most 64 values, credentials first, and %s left out. Nothing stops %s from leaving.", strings.Join(info.Dropped, ", "), plural(len(info.Dropped), "is", "are"), plural(len(info.Dropped), "it is", "they are"), plural(len(info.Dropped), "it", "them")))
	}
	if len(info.Ignored) > 0 {
		lines = append(lines, fmt.Sprintf("Warning: %s %s shorter than 8 characters, so the proxy does not look for %s.", strings.Join(info.Ignored, ", "), plural(len(info.Ignored), "is", "are"), plural(len(info.Ignored), "it", "them")))
	}
	return lines
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
