package netpolicy

import (
	"slices"
	"strings"
)

// SwapPatterns are the hosts at which the placeholder of a secret that is not in
// [network.credentials] is swapped for the real value: every inspected rule of
// the policy that the user wrote, by an entry of allow or by a preset. The
// agent's own hosts and the hosts of `mcp` servers are left out unless the user
// named them too, because the user did not choose them and a real secret should
// not go to a host that they never saw. A rule that the agent's hosts and the
// user's entry both add is the user's.
//
// Each pattern is for TLS, on one port: the rule's own port, or 443 for a rule
// with none. A rule with port 80 is plain HTTP, where nothing is swapped, so it
// is not a pattern and its text is in unswappable instead (as the entry reads).
// A deny that covers part of a pattern is not applied here: the decision
// service applies deny before it swaps, so a request that deny refuses never
// reaches the swap.
//
// A pattern is a name, a wildcard such as "*.example.com", or either with a
// port. Every form that allow takes can be written as a rule of iron-proxy's
// secrets transform (see proxysidecar), except the one in unswappable.
func SwapPatterns(p *Policy) (patterns []Pattern, unswappable []string) {
	for _, r := range p.Allow {
		if !userRule(r) {
			continue
		}
		pat := r.patternOf()
		if pat.Port == 0 {
			pat.Port = 443
		}
		if pat.Port == 80 {
			unswappable = append(unswappable, r.pattern())
			continue
		}
		if !slices.Contains(patterns, pat) {
			patterns = append(patterns, pat)
		}
	}
	return patterns, unswappable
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

// swapCovers reports whether the user's own rules of p cover host and port, as
// SwapPatterns reads them, and deny does not remove it. It is what a reload checks
// again: the rules of iron-proxy and swapsAt were made at load and cannot be narrowed,
// so a token is refused wherever the policy that is in force now no longer covers the
// host, and iron-proxy never sees the request. It allocates nothing.
func (p *Policy) swapCovers(host string, port int) bool {
	if p.Denied(host, port) {
		return false
	}
	for _, r := range p.Allow {
		if !userRule(r) {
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
