package netcred

import (
	"fmt"
	"slices"
	"strings"
)

// LaunchInfo is what the launch lines about secrets need. It has names and
// hosts, and never a value.
type LaunchInfo struct {
	// Credentials maps each name in [network.credentials] to its hosts.
	Credentials map[string][]string
	// Held are the secrets that [secrets] fetched, that are not credentials, and
	// that the proxy holds. SwapHosts are where it swaps them, as host:port, with a
	// wildcard as "*.host:port", and Unswappable are the entries of allow that are
	// for plain HTTP and so have no swap.
	Held                   []string
	SwapHosts, Unswappable []string
	// AgentSwapHosts are the hosts of the agent's own provider that add a swap
	// the user's entries of allow do not give, as host:port.
	AgentSwapHosts []string
	// Signing are the AWS names that the proxy signs requests with, or none.
	Signing []string
	// SigningHosts are the hosts that the proxy signs for, as host:port.
	SigningHosts []string
	// Passthrough are the variables of passthrough_vars that have a value. The
	// real value is in the container, and the proxy does not look for it.
	Passthrough []string
	// AgentHosts are the hosts of the agent's own provider, as the policy has
	// them.
	AgentHosts []string
	// Classic are the credentials whose value starts with "ghp_".
	Classic []string
	// Shortened are secrets whose value is long, so a window of 64 bytes of each is
	// searched for.
	Shortened []string
}

// maxHostsShown is how many swap hosts a launch line names before it says how
// many more there are.
const maxHostsShown = 8

// LaunchLines returns what the launch says about secrets, one line each. A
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
	if len(info.Held) > 0 {
		held := slices.Clone(info.Held)
		slices.Sort(held)
		// ccodolo cannot tell a secret from a setting and does not guess. Say what is held, and
		// the way out for a setting.
		lines = append(lines, fmt.Sprintf("The proxy holds the real value of %s, from [secrets], and searches every request for it, at every host. The container has a replacement token for %s. ccodolo cannot tell a secret from a setting: a plain setting such as NODE_ENV=production belongs in [environment], not in the secrets environment, or the tool gets a token where it expected the value, and any request that contains the value is refused as a likely leak (secret_leak, with the name of the variable).",
			strings.Join(held, ", "), plural(len(held), "it", "each")))
		user, agent := slices.Clone(info.SwapHosts), slices.Clone(info.AgentSwapHosts)
		switch {
		case len(user) == 0 && len(agent) == 0:
			lines = append(lines, fmt.Sprintf("Warning: %s from [secrets] %s held by the proxy, and the container has a replacement token for %s. allow names no host where a token can be swapped, and the agent has no hosts of its own that are known, so the real value reaches no host, and a request with the token is refused. Add the hosts that need it to allow, or name it in [network.credentials] with its hosts.",
				strings.Join(held, ", "), plural(len(held), "is", "are"), plural(len(held), "it", "each")))
		default:
			where := ""
			if len(user) > 0 {
				where = "at the hosts that you listed in allow (" + shownHosts(user) + ")"
			}
			if len(agent) > 0 {
				if where != "" {
					where += " and "
				}
				where += "at the agent's own hosts (" + shownHosts(agent) + ")"
			}
			lines = append(lines, fmt.Sprintf("%s from [secrets] %s held by the proxy, and the container has a replacement token for %s. The proxy swaps in the real value only in a request header, over HTTPS, %s. Those hosts are not pinned to it. The hosts of mcp servers are not among them unless you listed them. A token that goes anywhere else is refused.",
				strings.Join(held, ", "), plural(len(held), "is", "are"), plural(len(held), "it", "each"), where))
		}
		for _, e := range info.Unswappable {
			lines = append(lines, fmt.Sprintf("Warning: the allow entry %s is plain HTTP, where nothing is swapped, so a replacement token is refused there.", e))
		}
	}
	if len(info.Signing) > 0 {
		names := strings.Join(info.Signing, " and ")
		if len(info.SigningHosts) == 0 {
			lines = append(lines, fmt.Sprintf("Warning: the proxy holds the real value of %s, from [secrets], and the container has placeholders in their place, but allow names no AWS host that the proxy signs for, so nothing will be signed and a request to AWS is refused. Name each AWS host in allow, with its exact name, such as s3.ap-southeast-2.amazonaws.com: a wildcard is not accepted there.", names))
		} else {
			hosts := slices.Clone(info.SigningHosts)
			slices.Sort(hosts)
			shown := strings.Join(hosts, ", ")
			if len(hosts) > maxHostsShown {
				shown = strings.Join(hosts[:maxHostsShown], ", ") + fmt.Sprintf(" and %d more", len(hosts)-maxHostsShown)
			}
			lines = append(lines, fmt.Sprintf("The proxy holds the real value of %s, from [secrets], and the container has placeholders in their place. Requests over HTTPS to %s, which you named in allow, are signed by the proxy with the real keys, and to no other host. The key ID, which is not secret, reaches whoever runs those hosts. Static keys only, no presigned URLs made in the container, and a request body is held whole and must be under the body limit.", names, shown))
		}
	}
	if len(info.Passthrough) > 0 {
		pass := slices.Clone(info.Passthrough)
		slices.Sort(pass)
		lines = append(lines, fmt.Sprintf("%s from passthrough_vars %s in the container as %s, and the proxy does not look for %s. %s as exposed to the agent as without [network].",
			strings.Join(pass, ", "), plural(len(pass), "is", "are"), plural(len(pass), "the real value", "the real values"), plural(len(pass), "it", "them"), plural(len(pass), "It is", "They are")))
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
			lines = append(lines, fmt.Sprintf("The agent's own provider (%s) is not pinned. A login made in a browser is a token that the agent holds, and the proxy cannot tie it to a host, so that provider stays a way out for anything the agent sends there. To pin it, give the agent an API key in [network.credentials]. With [network] on, give the agent its key through [secrets] and do not log in inside the container.", strings.Join(open, ", ")))
		}
	}
	for _, n := range info.Classic {
		lines = append(lines, fmt.Sprintf("Warning: %s starts with ghp_, which is a classic GitHub token. A classic token covers every repository its owner can reach, whatever fetch and push say. Make a fine grained token for this project's repositories: docs/network.md says how.", n))
	}
	if len(info.Shortened) > 0 {
		lines = append(lines, fmt.Sprintf("%s %s long, so the proxy looks for a window of 64 bytes from the middle of %s, in every form. A request that has the whole value has the window, so it is found. A request that has only the window is found too.", strings.Join(info.Shortened, ", "), plural(len(info.Shortened), "is", "are"), plural(len(info.Shortened), "it", "each")))
	}
	return lines
}

// shownHosts joins hosts, sorted, and cuts a long list after maxHostsShown with
// the number that are left.
func shownHosts(hosts []string) string {
	hosts = slices.Clone(hosts)
	slices.Sort(hosts)
	if len(hosts) > maxHostsShown {
		return strings.Join(hosts[:maxHostsShown], ", ") + fmt.Sprintf(" and %d more", len(hosts)-maxHostsShown)
	}
	return strings.Join(hosts, ", ")
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}
