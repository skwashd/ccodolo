package netpolicy

import (
	"net/url"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/blocklist"
)

// checkLists refuses what a bad site or repository list names (task 16). It comes
// after deny and before git and allow, so a host in allow does not go round it. It
// needs state.Lists, which is built by the sidecar from a copy that the host parsed:
// Decide reads no file and no network, and nil means no lists.
//
// Three things are asked, in this order, and the first yes refuses:
//
//  1. The host: an entry that is a host, or a domain above it.
//  2. The repository, for a path that is inside a repository that is listed on
//     the web, over Git and raw files alike. It is a path check and not a check
//     of Git's own paths, so it needs no marker: github.com/acme/bad, its pages, its
//     git-upload-pack and raw.githubusercontent.com/acme/bad/... are all inside it.
//  3. The URL, in full: scheme aside, host, port, path and query. See
//     blocklist.NormalizeURL for what that means.
//
// The agent's own provider hosts (the rules with the reason "agent") are not
// asked at all: a list that names one of them must not be able to end every
// session. A host that the user also put in allow is still the agent's. The
// lists have nothing to say about a CONNECT beyond its host.
func checkLists(c *Call) *Decision {
	set := c.State.Lists
	if set == nil || c.IP {
		return nil
	}
	if c.agentHost() {
		return nil
	}
	refuse := func(code Code) *Decision { return &Decision{Code: code, Lists: set.Version()} }
	if set.HostListed(c.Host) {
		return refuse(CodeListedSite)
	}
	if c.Req.Method == "CONNECT" {
		return nil
	}
	pathQuery, rawPath := c.listPath()
	// A repository first: its entry is a URL as well, and the code should say what it is.
	if set.HasRepositories(c.Host) {
		for _, v := range pathVariants(rawPath) {
			if set.RepositoryInPath(c.Host, blocklist.SplitPath(v)) {
				return refuse(CodeListedRepository)
			}
		}
	}
	// The URL, in each form that a server might read the path as (pathVariants: dot segments,
	// backslashes, escapes decoded up to three times, doubled slashes), each with the query as it
	// was written. A request that writes a listed path another way is still that path.
	query := ""
	if i := strings.IndexByte(pathQuery, '?'); i >= 0 {
		query = pathQuery[i:]
	}
	for _, v := range pathVariants(rawPath) {
		if set.URLListed(blocklist.KeyOf(c.TLS, c.Host, c.Port, v+query)) {
			return refuse(CodeListedSite)
		}
	}
	return nil
}

// agentHost reports whether a rule of the policy that has the reason "agent"
// covers the host: its own provider.
func (c *Call) agentHost() bool {
	for _, r := range c.State.Policy.Allow {
		if slices.Contains(r.Reasons, ReasonAgent) && r.patternOf().Matches(c.Host, c.Port) {
			return true
		}
	}
	return false
}

// listPath returns the path and the query of the request as the agent wrote them
// (the escapes are not undone), and the path alone. A request target is "/path?query"
// inside a tunnel, and an absolute URL for a plain proxy request.
func (c *Call) listPath() (pathQuery, rawPath string) {
	target := c.Req.URL
	if !strings.HasPrefix(target, "/") {
		u, err := url.Parse(target)
		if err != nil {
			return "", ""
		}
		target = u.EscapedPath()
		rawPath = target
		if u.RawQuery != "" {
			target += "?" + u.RawQuery
		}
		return target, rawPath
	}
	if i := strings.IndexByte(target, '#'); i >= 0 {
		target = target[:i]
	}
	rawPath = target
	if i := strings.IndexByte(target, '?'); i >= 0 {
		rawPath = target[:i]
	}
	return target, rawPath
}
