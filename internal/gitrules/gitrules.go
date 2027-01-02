// Package gitrules holds the one rule for what the agent may do with a git
// repository: which host and repository a name refers to, and whether it may
// be fetched or pushed.
//
// It imports only the standard library, so the git gateway, which runs in its
// own container, and internal/config, which reads ccodolo.toml, share it
// without sharing anything else. Nothing here reads a file or the network.
package gitrules

import (
	"net"
	"slices"
	"strconv"
	"strings"
)

// DefaultPort is the SSH port of a host that sets none.
const DefaultPort = 22

// Host is one forge the agent may use, and the repositories it may use there.
// Push and Fetch hold repository names as the user wrote them.
type Host struct {
	Name   string
	Port   int // 0 means DefaultPort
	Push   []string
	Fetch  []string
	Public bool
}

// EffectivePort returns the host's SSH port, 22 when it sets none.
func (h Host) EffectivePort() int {
	if h.Port == 0 {
		return DefaultPort
	}
	return h.Port
}

// Address is the host name for port 22, and "host:port" for any other port.
func (h Host) Address() string {
	if h.EffectivePort() == DefaultPort {
		return h.Name
	}
	return net.JoinHostPort(h.Name, strconv.Itoa(h.EffectivePort()))
}

// Rules is the list of hosts the agent may use. A host that is not in it
// allows nothing.
type Rules []Host

// Lookup returns the host with this Address, ignoring ASCII case, or nil.
func (r Rules) Lookup(address string) *Host {
	for i := range r {
		if strings.EqualFold(r[i].Address(), address) {
			return &r[i]
		}
	}
	return nil
}

// Access says what the agent may do with one repository on one host. host is
// the Address of a listed Host. repository is "owner/repository", with more
// levels for GitLab groups, and NormalizeRepository says how it is compared. A
// repository that is not a valid name (see CheckRepository) is refused, public
// or not.
//
// read is true when the repository is listed in Push or Fetch. write is true
// when it is in Push. viaPublic is true when it is not listed and the host is
// Public: the agent may fetch it only if it is public, which the caller has to
// check, so read is false until it has.
func (r Rules) Access(host, repository string) (read, write, viaPublic bool) {
	h := r.Lookup(host)
	if h == nil {
		return false, false, false
	}
	known := KnownForge(h.Address())
	repository = NormalizeRepository(known, repository)
	if CheckRepository(repository) != "" {
		return false, false, false
	}
	listed := func(list []string) bool {
		return slices.ContainsFunc(list, func(e string) bool { return NormalizeRepository(known, e) == repository })
	}
	switch {
	case listed(h.Push):
		return true, true, false
	case listed(h.Fetch):
		return true, false, false
	case h.Public:
		return false, false, true
	}
	return false, false, false
}

// KnownForges are the hosts whose SSH host keys ship with ccodolo. They are
// the forges where repository names are not case sensitive.
var knownForges = []string{"github.com", "gitlab.com", "bitbucket.org", "codeberg.org"}

// KnownForges returns the hosts of KnownForge, a copy.
func KnownForges() []string { return slices.Clone(knownForges) }

// KnownForge reports whether address, in the form of Host.Address, is a forge
// whose host key ships with ccodolo. A known forge on a port other than 22 is
// not one: its address has a port, so it does not match.
func KnownForge(address string) bool {
	return slices.Contains(knownForges, strings.ToLower(address))
}

// NormalizeRepository is the one rule for comparing repository names, for the
// gateway (SSH) and the decision service (HTTPS) alike. On a known forge it
// drops one leading "/" and a trailing ".git" and folds ASCII case. On any
// other host it drops only a trailing ".git" and compares exactly, because
// "Team/App" can be a different repository from "team/app" on a self hosted
// server.
func NormalizeRepository(knownForge bool, repository string) string {
	repository = strings.TrimSuffix(repository, ".git")
	if !knownForge {
		return repository
	}
	repository = strings.TrimPrefix(repository, "/")
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, repository)
}

// CheckRepository says why entry is not a repository name, or returns "" when
// it is. A name is "owner/repository", with more levels for GitLab groups. It
// has no leading "/", no trailing ".git", no wildcard and no "." or ".." part,
// and each part is letters, digits, ".", "_" and "-". Apply NormalizeRepository
// first to a name that came from a request.
func CheckRepository(entry string) string {
	switch {
	case entry == "":
		return "it is empty"
	case strings.HasPrefix(entry, "/"):
		return "it starts with /"
	case strings.HasSuffix(entry, ".git"):
		return "leave off the trailing .git"
	case strings.ContainsAny(entry, "*?[]{}"):
		return "wildcards are not supported, so list each repository"
	}
	parts := strings.Split(entry, "/")
	if len(parts) < 2 {
		return "it has no owner"
	}
	for _, p := range parts {
		switch {
		case p == "":
			return "it has an empty part"
		case p == "." || p == "..":
			return `"." and ".." are not allowed`
		case !validSegment(p):
			return "it has a character that a repository path does not"
		}
	}
	return ""
}

func validSegment(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
