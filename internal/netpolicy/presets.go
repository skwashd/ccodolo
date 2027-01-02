package netpolicy

import "sort"

// presets are the lists that "@name" stands for in allow and deny. Each is
// kept to what a clone, a fetch or an install needs, and no more. A host where
// anyone can publish for free under a shared name is not in a preset, unless
// the preset is for that service and the host holds that service's own
// content. TestPresetsHaveNoSharedHosting checks this.
//
// Each host is in a comment with how it was established. "Observed" means
// that the command was run on 27 December 2026 and the host showed up in its
// output. "Documented" means the vendor's own page says so, with the URL. A
// host that could be established neither way is not here. The lists are an
// allowance to let a tool work, not a promise that nothing else is needed:
// the user adds what a project uses beyond them.
var presets = map[string][]string{
	// github.com: observed. GIT_CURL_VERBOSE=1 git clone --depth 1 https://github.com/octocat/Hello-World
	//   connected to github.com only, for the clone.
	// codeload.github.com: observed. curl -sIL https://github.com/octocat/Hello-World/archive/refs/heads/master.tar.gz
	//   redirects to https://codeload.github.com/... (archives that go and
	//   package managers download for a repository).
	// api.github.com: documented. https://docs.github.com/en/rest/quickstart
	//   and https://docs.github.com/en/rest/using-the-rest-api/getting-started-with-the-rest-api
	//   give https://api.github.com as the REST API (gh and tokens use it).
	// Left out: gist.github.com (anyone can publish), and the *.githubusercontent.com
	//   hosts that release assets (release-assets.githubusercontent.com, observed as the
	//   redirect of a release download) and raw files are served from, because any
	//   user can publish there. Add the exact host if a project needs it.
	"github": {"api.github.com", "codeload.github.com", "github.com"},

	// gitlab.com: observed. GIT_CURL_VERBOSE=1 git clone --depth 1 https://gitlab.com/gitlab-org/gitlab-test.git
	//   connected to gitlab.com only. The API is at gitlab.com/api/v4, the same host.
	"gitlab": {"gitlab.com"},

	// bitbucket.org: observed. GIT_TERMINAL_PROMPT=0 GIT_CURL_VERBOSE=1 git ls-remote
	//   https://bitbucket.org/atlassian/python-bitbucket.git connected to bitbucket.org
	//   only.
	// api.bitbucket.org: documented. https://developer.atlassian.com/cloud/bitbucket/rest/intro/
	//   shows https://api.bitbucket.org/2.0 as the REST API.
	"bitbucket": {"api.bitbucket.org", "bitbucket.org"},

	// registry.npmjs.org: observed. npm install left-pad --loglevel http fetched the
	//   package list and the tarball from registry.npmjs.org and nothing else, and
	//   the dist.tarball of left-pad is on the same host.
	"npm": {"registry.npmjs.org"},

	// pypi.org: observed. curl -s -H "Accept: application/vnd.pypi.simple.v1+json"
	//   https://pypi.org/simple/idna/ is the index that pip reads.
	// files.pythonhosted.org: observed. Every file URL in that answer, and in
	//   https://pypi.org/pypi/idna/json, is on files.pythonhosted.org.
	"pypi": {"files.pythonhosted.org", "pypi.org"},

	// proxy.golang.org and sum.golang.org: observed. go mod download -x with
	//   GOPROXY=https://proxy.golang.org and GOSUMDB=sum.golang.org printed
	//   "get https://proxy.golang.org/..." and "get https://sum.golang.org/lookup/...".
	"go": {"proxy.golang.org", "sum.golang.org"},

	// index.crates.io: observed. curl https://index.crates.io/config.json
	//   (cargo's sparse index) answers with the next two.
	// static.crates.io: observed. That answer has "dl": "https://static.crates.io/crates",
	//   and curl -sIL https://crates.io/api/v1/crates/idna/0.5.0/download redirects there.
	// Left out: crates.io itself, which that answer names as "api". It is for
	//   publishing, search and login, and an install does not need it.
	"crates": {"index.crates.io", "static.crates.io"},

	// deb.debian.org: observed. apt-get update and apt-get --print-uris download on
	//   Debian trixie, with the sources the image uses (deb.debian.org/debian and
	//   deb.debian.org/debian-security), contacted this host and nothing else. apt
	//   uses plain http on port 80 by default.
	// Left out: security.debian.org, which answers but is not used by these sources.
	"debian": {"deb.debian.org"},
}

// PresetNames returns the names of the presets, sorted, without the "@".
func PresetNames() []string {
	names := make([]string, 0, len(presets))
	for n := range presets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// PresetHosts returns the hosts of a preset, sorted, or nil when there is no
// such preset. name has no "@".
func PresetHosts(name string) []string {
	return append([]string(nil), presets[name]...)
}
