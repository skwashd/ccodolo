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
// about them. A line says what is in effect and no more: docs/network.md,
// Credentials, has the reasons, and the first line about secrets names it.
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
		lines = append(lines, fmt.Sprintf("%s is a placeholder in the container. The proxy swaps in the real value only at %s, and those hosts take no other credential.", n, shownHosts(info.Credentials[n])))
	}
	if len(info.Held) > 0 {
		held := slices.Clone(info.Held)
		slices.Sort(held)
		what := fmt.Sprintf("%s from [secrets] %s held by the proxy, and the container has a replacement token", strings.Join(held, ", "), plural(len(held), "is", "are"))
		var where []string
		if len(info.SwapHosts) > 0 {
			where = append(where, "the hosts that you listed in allow ("+shownHosts(info.SwapHosts)+")")
		}
		if len(info.AgentSwapHosts) > 0 {
			where = append(where, "the agent's own hosts ("+shownHosts(info.AgentSwapHosts)+")")
		}
		if len(where) == 0 {
			lines = append(lines, "Warning: "+what+", but no host takes it: allow names none, and no hosts are known for the agent. Add the hosts that need it to allow, or name it in [network.credentials].")
		} else {
			lines = append(lines, what+". The proxy swaps in the real value in a header, over HTTPS, at "+strings.Join(where, " and at ")+", and refuses the token and the value anywhere else. docs/network.md, Credentials, has the rest.")
		}
		for _, e := range info.Unswappable {
			lines = append(lines, fmt.Sprintf("Warning: the allow entry %s is plain HTTP, so a replacement token is refused there.", e))
		}
	}
	if len(info.Signing) > 0 {
		names := strings.Join(info.Signing, " and ")
		if len(info.SigningHosts) == 0 {
			lines = append(lines, fmt.Sprintf("Warning: the proxy holds %s, but allow names no AWS host, so nothing is signed and a request to AWS is refused. Name each AWS host in allow, such as s3.ap-southeast-2.amazonaws.com.", names))
		} else {
			lines = append(lines, fmt.Sprintf("The proxy holds %s and signs requests over HTTPS to %s with them. docs/network.md, AWS Keys, has the limits.", names, shownHosts(info.SigningHosts)))
		}
	}
	if len(info.Passthrough) > 0 {
		pass := slices.Clone(info.Passthrough)
		slices.Sort(pass)
		lines = append(lines, fmt.Sprintf("%s from passthrough_vars %s in the container, and the proxy does not look for %s.",
			strings.Join(pass, ", "), plural(len(pass), "is the real value", "are the real values"), plural(len(pass), "it", "them")))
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
			lines = append(lines, fmt.Sprintf("The agent's own provider (%s) is not pinned, so a login made in the container stays a way out. docs/network.md, Credentials, says how to pin it.", strings.Join(open, ", ")))
		}
	}
	for _, n := range info.Classic {
		lines = append(lines, fmt.Sprintf("Warning: %s is a classic GitHub token (ghp_), which covers every repository its owner can reach. docs/network.md, A Token for GitHub, says how to make a fine grained one.", n))
	}
	if len(info.Shortened) > 0 {
		lines = append(lines, fmt.Sprintf("%s %s long, so the proxy searches for 64 bytes from the middle of %s.", strings.Join(info.Shortened, ", "), plural(len(info.Shortened), "is", "are"), plural(len(info.Shortened), "it", "each")))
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
