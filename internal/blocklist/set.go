package blocklist

import (
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/gitrules"
)

// Set is Lists made ready to answer: a map for the hosts, one for the URL keys
// and one for the repositories. A Set never changes once it is made, so any
// number of requests can ask it at once.
type Set struct {
	version string
	hosts   map[string]struct{}
	urls    map[string]struct{}
	// repos holds "host/repository" for each entry that is exactly a
	// repository on a forge. The repository is as NormalizeRepository writes it.
	repos map[string]struct{}
	// repoHosts are the hosts that have an entry in repos, so a request to any
	// other host skips the search.
	repoHosts map[string]bool
	gitHosts  map[string]bool
	// partial are the entries on a forge that name a part of a repository and
	// so apply to the web only.
	partial []string
	// reposOnly is true for a set that was built to answer about repositories only.
	reposOnly bool
}

// NewSet builds the maps. gitHosts are the host names of [[git.hosts]]. An entry on
// one of them, or on a known forge, may be a repository: see RepositoryOf.
func NewSet(l *Lists, gitHosts []string) *Set {
	b := newSetBuilder(l.Version, gitHosts, len(l.Hosts), len(l.URLs), false)
	for _, h := range l.Hosts {
		b.host(h)
	}
	for _, k := range l.URLs {
		b.url(k)
	}
	return b.s
}

// setBuilder makes a Set from entries as they come, so a file can be turned into a set
// without a list of its entries in between. With reposOnly it keeps only the repositories
// and the entries on a forge that are not one, which is all the git gateway uses, and no host
// and no other URL.
type setBuilder struct {
	s         *Set
	reposOnly bool
}

func newSetBuilder(version string, gitHosts []string, hosts, urls int, reposOnly bool) *setBuilder {
	s := &Set{
		version:   version,
		repos:     map[string]struct{}{},
		repoHosts: map[string]bool{},
		gitHosts:  map[string]bool{},
		reposOnly: reposOnly,
	}
	if !reposOnly {
		s.hosts = make(map[string]struct{}, hosts)
		s.urls = make(map[string]struct{}, urls)
	}
	for _, h := range gitHosts {
		s.gitHosts[strings.ToLower(h)] = true
	}
	return &setBuilder{s: s, reposOnly: reposOnly}
}

func (b *setBuilder) host(h string) {
	if !b.reposOnly {
		b.s.hosts[h] = struct{}{}
	}
}

func (b *setBuilder) url(k string) {
	s := b.s
	host, rest := splitKey(k)
	// A port is not part of the identity of a repository: the same forge answers on it.
	if i := strings.LastIndexByte(host, ':'); i >= 0 {
		host = host[:i]
	}
	forge := s.isForge(host)
	if !b.reposOnly {
		s.urls[k] = struct{}{}
	}
	if !forge {
		return
	}
	if repo, ok := RepositoryOf(host, s.gitHosts[host], rest); ok {
		s.repos[host+"/"+repo] = struct{}{}
		s.repoHosts[host] = true
	} else {
		s.partial = append(s.partial, k)
	}
}

func (s *Set) isForge(host string) bool {
	return s.gitHosts[host] || gitrules.KnownForge(host)
}

func splitKey(k string) (host, rest string) {
	i := strings.IndexByte(k, '/')
	if i < 0 {
		return k, "/"
	}
	return k[:i], k[i:]
}

// Version is the version of the lists that this set was made from.
func (s *Set) Version() string {
	if s == nil {
		return ""
	}
	return s.version
}

// Counts returns how many hosts, URLs and repositories the set holds. The
// repositories are among the URLs: each is an entry that was read as one.
func (s *Set) Counts() (hosts, urls, repos int) {
	if s == nil {
		return 0, 0, 0
	}
	return len(s.hosts), len(s.urls), len(s.repos)
}

// Partial returns the entries on a forge or a git host that are not exactly a
// repository. They refuse that URL on the web and are not applied to Git. The
// result is sorted, and the caller must not change it.
func (s *Set) Partial() []string {
	if s == nil {
		return nil
	}
	return s.partial
}

// Repositories returns "host/repository" for each listed repository, sorted.
func (s *Set) Repositories() []string {
	if s == nil {
		return nil
	}
	out := make([]string, 0, len(s.repos))
	for r := range s.repos {
		out = append(out, r)
	}
	slices.Sort(out)
	return out
}

// HostListed reports whether host, in the form NormalizeHost returns, is on a list:
// as an entry, or below one. "example.com" covers "example.com" and
// "a.example.com", and not "notexample.com".
func (s *Set) HostListed(host string) bool {
	if s == nil || len(s.hosts) == 0 {
		return false
	}
	for {
		if _, ok := s.hosts[host]; ok {
			return true
		}
		i := strings.IndexByte(host, '.')
		if i < 0 {
			return false
		}
		host = host[i+1:]
	}
}

// URLListed reports whether a key, as KeyOf makes it, is the key of a listed URL. A
// key with a run of slashes in its path is also tried with them made one.
func (s *Set) URLListed(key string) bool {
	if s == nil || len(s.urls) == 0 {
		return false
	}
	if _, ok := s.urls[key]; ok {
		return true
	}
	if c, changed := CollapseSlashes(key); changed {
		_, ok := s.urls[c]
		return ok
	}
	return false
}

// HasRepositories reports whether any listed repository is on host, or on a
// host whose requests are for it (see the aliases below). It is the quick check
// that lets a request to any other host skip the rest.
func (s *Set) HasRepositories(host string) bool {
	if s == nil || len(s.repos) == 0 {
		return false
	}
	if s.repoHosts[host] {
		return true
	}
	_, ok := aliasOf(host)
	return ok && s.repoHosts[forgeOfAlias(host)]
}

// RepositoryListed reports whether the repository on a git host is listed, or is inside a
// listed one: a GitLab group that a list names covers the projects below it. This is the one
// rule. The git gateway, the launch warning and the web check (RepositoryInPath) all end
// here, so they answer the same for the same name. The name is normalised as
// gitrules.NormalizeRepository does it for the host, so the gateway and the proxy compare
// names as the rules of [git] do.
func (s *Set) RepositoryListed(host, repository string) bool {
	if s == nil || len(s.repos) == 0 {
		return false
	}
	return s.covers(strings.ToLower(host), SplitPath(strings.Trim(repository, "/")))
}

// covers tries each prefix of two or more segments, with a trailing ".git" taken off its last segment.
func (s *Set) covers(host string, segs []string) bool {
	known := gitrules.KnownForge(host)
	for k := 2; k <= len(segs); k++ {
		repo := gitrules.NormalizeRepository(known, strings.Join(segs[:k], "/"))
		if _, ok := s.repos[host+"/"+repo]; ok {
			return true
		}
	}
	return false
}

// RepositoryInPath reports whether the path of a web request is inside a listed
// repository. segs is the path split on "/" with the empty segment before the
// first "/" removed. The repository may be the first two segments (GitHub's
// owner and name), or more for GitLab, so each prefix of two or more segments is
// tried, with a trailing ".git" taken off its last segment. The hosts that
// serve a forge's files under their own names (raw.githubusercontent.com,
// codeload.github.com and api.github.com/repos) are read as the forge.
func (s *Set) RepositoryInPath(host string, segs []string) bool {
	if !s.HasRepositories(host) {
		return false
	}
	if alias, ok := aliasOf(host); ok {
		host = alias.forge
		if alias.prefix != "" {
			if len(segs) == 0 || !strings.EqualFold(segs[0], alias.prefix) {
				return false
			}
			segs = segs[1:]
		}
	}
	return s.covers(host, segs)
}

type alias struct {
	forge  string
	prefix string
}

// aliases are hosts that serve the files of a repository, under the path of the
// repository.
var aliases = map[string]alias{
	"raw.githubusercontent.com": {forge: "github.com"},
	"codeload.github.com":       {forge: "github.com"},
	"api.github.com":            {forge: "github.com", prefix: "repos"},
}

func aliasOf(host string) (alias, bool) { a, ok := aliases[host]; return a, ok }

func forgeOfAlias(host string) string { return aliases[host].forge }

// RepositoryOf says whether the path of an entry is exactly a repository on host,
// and which. path is "/segments", as in a key. gitHost is true for a host of
// [[git.hosts]] that is not a known forge.
//
// The rule, by host:
//
//   - github.com, codeberg.org, bitbucket.org and a host of [[git.hosts]]:
//     exactly two segments, "owner/repository", with a trailing "/" or ".git"
//     allowed. Anything longer is a file, a release, a page or an issue of one.
//   - gitlab.com: two or more segments with none that is "-". A GitLab URL
//     for a file or a release has "/-/" in it, and what comes before it is the
//     project. The project of "gitlab.com/a/b/c" is "a/b/c", and that may be a
//     group: the URL alone cannot say. It is taken as a repository, and a group
//     that is listed is refused as a whole, which is what a list that names a
//     group means.
//
// An entry with a query, an escape or a segment that a repository name cannot
// have is not a repository, whatever its path.
func RepositoryOf(host string, gitHost bool, path string) (string, bool) {
	if strings.ContainsAny(path, "?%") {
		return "", false
	}
	path = strings.Trim(path, "/")
	path = strings.TrimSuffix(path, ".git")
	segs := strings.Split(path, "/")
	switch {
	case host == "gitlab.com":
		if len(segs) < 2 || slices.Contains(segs, "-") {
			return "", false
		}
	case gitrules.KnownForge(host) || gitHost:
		if len(segs) != 2 {
			return "", false
		}
	default:
		return "", false
	}
	repo := strings.Join(segs, "/")
	if gitrules.CheckRepository(repo) != "" {
		return "", false
	}
	return gitrules.NormalizeRepository(gitrules.KnownForge(host), repo), true
}

// SplitPath returns the segments of a path for RepositoryInPath: the path
// without its leading "/" split on "/". It is here so a caller does not have to
// know that an empty path has none.
func SplitPath(p string) []string {
	p = strings.TrimPrefix(p, "/")
	if p == "" {
		return nil
	}
	return strings.Split(p, "/")
}

// ParseSource checks one entry of blocklists: an https URL with a host, and no
// user name, password, query or fragment, because a key could be in any of them
// and ccodolo sends no credential. The error never repeats the entry.
func ParseSource(raw string) (host string, err error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, " \t\r\n\x00") {
		return "", errSource("it is empty, too long or has a space")
	}
	u, perr := url.Parse(raw)
	switch {
	case perr != nil || u.Host == "" || u.Hostname() == "":
		return "", errSource("it is not a URL with a host")
	case u.Scheme != "https":
		return "", errSource("it is not an https URL: a list that is fetched in the clear can be changed on the way")
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#"):
		return "", errSource("it has a user name, a password, a query or a fragment, and a key could be in any of them. ccodolo sends no credential, so a list that needs a key cannot be used")
	}
	if p := u.Port(); p != "" {
		if _, err := Key(true, "h:"+p); err != nil {
			return "", errSource("its port is not a port")
		}
	}
	if _, err := NormalizeHost(u.Hostname()); err != nil {
		return "", errSource("its host is not a plain host name")
	}
	return strings.ToLower(u.Hostname()), nil
}

type errSource string

func (e errSource) Error() string { return string(e) }

// maxPartialLogged is how many entries that are not applied to Git a load names, one
// line each. The count is always given.
const maxPartialLogged = 20

// LogLines are the lines that a sidecar writes to its log when it loads or
// refreshes the lists: the version and the counts, and the entries on a git host
// that are not applied to Git. verb is "loaded" or "refreshed".
func (s *Set) LogLines(verb string) []string {
	if s == nil {
		return nil
	}
	hosts, urls, repos := s.Counts()
	out := []string{fmt.Sprintf("lists %s: version %s, %d hosts, %d URLs, %d repositories", verb, s.version, hosts, urls, repos)}
	if s.reposOnly {
		out = []string{fmt.Sprintf("lists %s: version %s, %d repositories (a git gateway uses only these, so it did not read the hosts and the other URLs)", verb, s.version, repos)}
	}
	if len(s.partial) == 0 {
		return out
	}
	note := "so they refuse that URL on the web and are not applied to Git"
	if s.reposOnly {
		note = "so they are not applied to Git"
	}
	out = append(out, fmt.Sprintf("lists %s: %d entries on a git host name a part of a repository, not the repository, %s", s.version, len(s.partial), note))
	for i, e := range s.partial {
		if i == maxPartialLogged {
			out = append(out, fmt.Sprintf("lists %s: and %d more", s.version, len(s.partial)-maxPartialLogged))
			break
		}
		out = append(out, "lists: not applied to Git: "+e)
	}
	return out
}
