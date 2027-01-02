package netpolicy

import (
	"slices"
	"strings"
)

// SwapPatterns are the hosts at which the placeholder of a secret that is not in
// [network.credentials] is swapped for the real value: every inspected rule of
// the policy that the user wrote, by an entry of allow or by a preset, and the
// agent's own always hosts (the built in list of the selected agent), except a
// host that a credential in [network.credentials] owns, which is pinned. The
// agent's connector host and the hosts of `mcp` servers are left out unless the user named
// them too, because the user did not choose them and a real secret should not go
// to a host that they never saw. A rule that the agent's hosts and the user's
// entry both add is the user's.
//
// Each pattern is for TLS, on one port: the rule's own port, or 443 for a rule
// with none. A rule with port 80 is plain HTTP, where nothing is swapped, so it
// is not a pattern. A user's rule like that has its text in unswappable instead
// (as the entry reads), and an agent's has nothing said about it, because the
// user wrote no entry to warn about. A deny that covers part of a pattern is not
// applied here: the decision service applies deny before it swaps, so a request
// that deny refuses never reaches the swap.
//
// A pattern is a name, a wildcard such as "*.example.com", or either with a
// port. Every form that allow takes can be written as a rule of iron-proxy's
// secrets transform (see proxysidecar), except the one in unswappable.
func SwapPatterns(p *Policy) (patterns []Pattern, unswappable []string) {
	user, agent, unswappable := SwapPatternsBySource(p)
	for _, pat := range agent {
		if !slices.Contains(user, pat) {
			user = append(user, pat)
		}
	}
	return user, unswappable
}

// SwapPatternsBySource is SwapPatterns with the two sources kept apart: the
// patterns of the user's own rules, and the patterns that only the agent's own
// hosts add. A pattern is in one list only. The launch names them apart, because
// a long list of the agent's hosts must not hide the ones the user wrote.
func SwapPatternsBySource(p *Policy) (user, agent []Pattern, unswappable []string) {
	var fromAgent []Pattern
	for _, r := range p.Allow {
		isUser := userRule(r)
		if !isUser && !p.agentSwapRule(r) {
			continue
		}
		pat := r.patternOf()
		if pat.Port == 0 {
			pat.Port = 443
		}
		switch {
		case pat.Port == 80 && isUser:
			unswappable = append(unswappable, r.pattern())
		case pat.Port == 80:
		case isUser:
			if !slices.Contains(user, pat) {
				user = append(user, pat)
			}
		default:
			fromAgent = append(fromAgent, pat)
		}
	}
	for _, pat := range fromAgent {
		if !slices.Contains(user, pat) && !slices.Contains(agent, pat) {
			agent = append(agent, pat)
		}
	}
	return user, agent, unswappable
}

// userRule reports whether the user wrote the rule: it has the reason "allow",
// or a preset's name. A rule that has only "agent" or "mcp" is not theirs.
func userRule(r Rule) bool {
	for _, why := range r.Reasons {
		if why == ReasonAllow || strings.HasPrefix(why, "@") {
			return true
		}
	}
	return false
}

// agentRule reports whether the rule is one of the agent's always hosts, which
// the held secrets are swapped at: it has the reason "agent" and not
// "connector". The connector host relays to servers that the user never listed,
// so it is left out unless the user listed it. A rule that an `mcp` server also adds
// is still the agent's. (A rule with "mcp" alone is neither.)
func agentRule(r Rule) bool {
	return slices.Contains(r.Reasons, ReasonAgent) && !slices.Contains(r.Reasons, ReasonConnector)
}

// pinnedRule reports whether a credential in [network.credentials] owns the
// host of the rule, or any host that a wildcard rule covers. Such a host takes
// only its own credential, so a held secret must not be swapped there.
func (p *Policy) pinnedRule(r Rule) bool {
	pat := r.patternOf()
	pat.Port = 443
	for _, cr := range p.Credentials {
		for _, h := range cr.Hosts {
			if pat.Matches(h, 443) {
				return true
			}
		}
	}
	return false
}

// agentSwapRule is agentRule, and no credential owns its host. It is what the
// agent's hosts need to join the swap, and the user's own rules need only userRule.
func (p *Policy) agentSwapRule(r Rule) bool {
	return agentRule(r) && !userRule(r) && !p.pinnedRule(r)
}

// swapsAt reports whether the placeholder of a secret that is not a credential
// is swapped at host and port, over TLS.
func (s *SecretSet) swapsAt(host string, port int) bool {
	for _, p := range s.swap {
		if p.Matches(host, port) {
			return true
		}
	}
	return false
}

// swapCovers reports whether the user's own rules and the agent's own hosts of p cover host and port, as
// SwapPatterns reads them, and deny does not remove it. It is what a reload checks
// again: the rules of iron-proxy and swapsAt were made at load and cannot be narrowed,
// so a token is refused wherever the policy that is in force now no longer covers the
// host, and iron-proxy never sees the request. It allocates nothing.
func (p *Policy) swapCovers(host string, port int) bool {
	if p.Denied(host, port) {
		return false
	}
	for _, r := range p.Allow {
		if !userRule(r) && !p.agentSwapRule(r) {
			continue
		}
		pat := r.patternOf()
		if pat.Port == 0 {
			pat.Port = 443
		}
		if pat.Port != 80 && pat.Matches(host, port) {
			return true
		}
	}
	return false
}
