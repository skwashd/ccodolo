package blocklist

import (
	"strings"
	"testing"
)

func mustLists(t testing.TB, hosts, urls []string) *Lists {
	t.Helper()
	l, err := Compile(Entries{Hosts: hosts, URLs: urls})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// A domain covers itself and what is below it, and nothing that only ends with
// the same letters.
func TestHostListedMatchesTheDomainAndBelow(t *testing.T) {
	s := NewSet(mustLists(t, []string{"example.com", "tracker.example.net"}, nil), nil)
	for host, want := range map[string]bool{
		"example.com":              true,
		"sub.example.com":          true,
		"a.b.c.example.com":        true,
		"notexample.com":           false,
		"example.com.evil.test":    false,
		"example.co":               false,
		"com":                      false,
		"tracker.example.net":      true,
		"x.tracker.example.net":    true,
		"example.net":              false,
		"other.example.net":        false,
		"xtracker.example.net":     false,
		"tracker.example.net.test": false,
	} {
		if got := s.HostListed(host); got != want {
			t.Errorf("HostListed(%q) = %v, want %v", host, got, want)
		}
	}
	if (*Set)(nil).HostListed("example.com") {
		t.Error("a nil set listed a host")
	}
}

func TestNormalizeURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.COM/a/b.exe":                     "example.com/a/b.exe",
		"http://example.com/a/b.exe":                      "example.com/a/b.exe",
		"example.com/a/b.exe":                             "example.com/a/b.exe",
		"https://example.com":                             "example.com/",
		"https://example.com/":                            "example.com/",
		"https://example.com./a":                          "example.com/a",
		"https://example.com:443/a":                       "example.com/a",
		"http://example.com:80/a":                         "example.com/a",
		"http://example.com:443/a":                        "example.com:443/a",
		"https://example.com:80/a":                        "example.com:80/a",
		"https://example.com:8080/a":                      "example.com:8080/a",
		"https://example.com/a#frag":                      "example.com/a",
		"https://example.com/a?":                          "example.com/a",
		"https://example.com/a?x=1&y=2":                   "example.com/a?x=1&y=2",
		"https://example.com/%61%2fb%7e%7E":               "example.com/a%2Fb~~",
		"https://example.com/a%2fb":                       "example.com/a%2Fb",
		"https://example.com/a%zz":                        "example.com/a%zz",
		"https://example.com/a%":                          "example.com/a%",
		"https://example.com/a/":                          "example.com/a/",
		"https://example.com/A":                           "example.com/A",
		"https://example.com/p?q=%41%3d":                  "example.com/p?q=A%3D",
		"http://1.2.3.4:8000/mal.sh":                      "1.2.3.4:8000/mal.sh",
		"https://github.com/acme/bad.git":                 "github.com/acme/bad.git",
		"HTTPS://Example.com/x":                           "example.com/x",
		"example.com/redirect?u=http://evil.test/x":       "example.com/redirect?u=http://evil.test/x",
		"https://example.com/r?u=ftp://x.test/y#http://z": "example.com/r?u=ftp://x.test/y",
		"example.com/a#b://c":                             "example.com/a",
		"example.com?u=https://x.test/":                   "example.com/?u=https://x.test/",
	} {
		got, err := NormalizeURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"ftp://example.com/a", "https://u:p@example.com/a", "https://example.com:0/a", "https://example.com:x/a",
		"https://[::1]/a", "https:///a", "https://exa mple.com/a", "https://example.com:08/a",
	} {
		if got, err := NormalizeURL(in); err == nil {
			t.Errorf("NormalizeURL(%q) = %q, want an error", in, got)
		}
	}
}

// The URL of one file is a different entry from the URL of the next, and from
// its host. Each near miss is a request that must pass.
func TestURLListedNearMisses(t *testing.T) {
	s := NewSet(mustLists(t, nil, []string{
		"files.example.com/dl/mal.exe", "files.example.com/q?a=1&b=2", "files.example.com:8080/x", "files.example.com/dir/",
	}), nil)
	req := func(tls bool, host string, port int, pathQuery string) bool {
		return s.URLListed(KeyOf(tls, host, port, pathQuery))
	}
	for name, tc := range map[string]struct {
		tls       bool
		host      string
		port      int
		pathQuery string
		want      bool
	}{
		"the URL, over https":        {true, "files.example.com", 443, "/dl/mal.exe", true},
		"the URL, over http":         {false, "files.example.com", 80, "/dl/mal.exe", true},
		"with a fragment-less query": {true, "files.example.com", 443, "/dl/mal.exe?", true},
		"escaped as an unreserved":   {true, "files.example.com", 443, "/dl/mal%2Eexe", true},
		"a doubled slash":            {true, "files.example.com", 443, "//dl//mal.exe", true},
		"another file":               {true, "files.example.com", 443, "/dl/ok.exe", false},
		"a longer path":              {true, "files.example.com", 443, "/dl/mal.exe/more", false},
		"a shorter path":             {true, "files.example.com", 443, "/dl", false},
		"another case in the path":   {true, "files.example.com", 443, "/dl/MAL.exe", false},
		"a query on a plain entry":   {true, "files.example.com", 443, "/dl/mal.exe?x=1", false},
		"the host alone":             {true, "files.example.com", 443, "/", false},
		"a sibling host":             {true, "other.example.com", 443, "/dl/mal.exe", false},
		"the same host, a subdomain": {true, "a.files.example.com", 443, "/dl/mal.exe", false},
		"the query in order":         {true, "files.example.com", 443, "/q?a=1&b=2", true},
		"the query in another order": {true, "files.example.com", 443, "/q?b=2&a=1", false},
		"a part of the query":        {true, "files.example.com", 443, "/q?a=1", false},
		"another port":               {true, "files.example.com", 8081, "/x", false},
		"the listed port":            {true, "files.example.com", 8080, "/x", true},
		"the port with a default":    {true, "files.example.com", 443, "/x", false},
		"a trailing slash is a part": {true, "files.example.com", 443, "/dir", false},
		"the trailing slash":         {true, "files.example.com", 443, "/dir/", true},
		"an escaped slash":           {true, "files.example.com", 443, "/dl%2Fmal.exe", false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := req(tc.tls, tc.host, tc.port, tc.pathQuery); got != tc.want {
				t.Errorf("= %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRepositoryOfTheEntry(t *testing.T) {
	for _, tc := range []struct {
		host    string
		gitHost bool
		path    string
		repo    string
		ok      bool
	}{
		{"github.com", false, "/acme/bad", "acme/bad", true},
		{"github.com", false, "/Acme/Bad/", "acme/bad", true},
		{"github.com", false, "/acme/bad.git", "acme/bad", true},
		{"github.com", false, "/acme/bad/blob/main/x.sh", "", false},
		{"github.com", false, "/acme/bad/releases/download/v1/x.zip", "", false},
		{"github.com", false, "/acme", "", false},
		{"github.com", false, "/", "", false},
		{"github.com", false, "/acme/bad?tab=readme", "", false},
		{"github.com", false, "/acme/b%61d", "", false},
		{"github.com", false, "/acme/b@d", "", false},
		{"codeberg.org", false, "/a/b", "a/b", true},
		{"bitbucket.org", false, "/a/b", "a/b", true},
		{"bitbucket.org", false, "/a/b/src/main", "", false},
		{"gitlab.com", false, "/a/b", "a/b", true},
		{"gitlab.com", false, "/group/sub/proj", "group/sub/proj", true},
		{"gitlab.com", false, "/group/sub/proj/-/blob/main/x", "", false},
		{"gitlab.com", false, "/group/sub/proj/-/releases/v1", "", false},
		{"gitlab.com", false, "/a", "", false},
		{"git.example.com", true, "/Team/App", "Team/App", true},
		{"git.example.com", true, "/team/app/src/x", "", false},
		{"git.example.com", false, "/team/app", "", false},
		{"example.org", false, "/a/b", "", false},
	} {
		repo, ok := RepositoryOf(tc.host, tc.gitHost, tc.path)
		if repo != tc.repo || ok != tc.ok {
			t.Errorf("RepositoryOf(%q, %v, %q) = %q, %v; want %q, %v", tc.host, tc.gitHost, tc.path, repo, ok, tc.repo, tc.ok)
		}
	}
}

func TestRepositoriesAndPartial(t *testing.T) {
	s := NewSet(mustLists(t, nil, []string{
		"github.com/acme/bad", "github.com/acme/file/blob/main/x.sh", "gitlab.com/grp/sub/proj", "gitlab.com/grp/p/-/releases/1",
		"git.example.com/Team/App", "other.example.com/a/b", "evil.example.org/x.exe",
	}), []string{"git.example.com"})
	if got, want := strings.Join(s.Repositories(), " "), "git.example.com/Team/App github.com/acme/bad gitlab.com/grp/sub/proj"; got != want {
		t.Errorf("repositories = %q, want %q", got, want)
	}
	if got, want := strings.Join(s.Partial(), " "), "github.com/acme/file/blob/main/x.sh gitlab.com/grp/p/-/releases/1"; got != want {
		t.Errorf("partial = %q, want %q", got, want)
	}
	if h, u, r := s.Counts(); h != 0 || u != 7 || r != 3 {
		t.Errorf("counts = %d %d %d", h, u, r)
	}
	// Names are compared as the rules of [git] do: a known forge folds case and a
	// host that is not one does not.
	for _, tc := range []struct {
		host, repo string
		want       bool
	}{
		{"github.com", "acme/bad", true},
		{"GitHub.com", "ACME/Bad", true},
		{"github.com", "acme/bad.git", true},
		{"github.com", "/acme/bad", true},
		{"github.com", "acme/other", false},
		{"github.com", "acme/renamed", false},
		{"gitlab.com", "grp/sub/proj", true},
		{"gitlab.com", "grp/sub", false},
		{"git.example.com", "Team/App", true},
		{"git.example.com", "team/app", false},
		{"other.example.com", "a/b", false},
	} {
		if got := s.RepositoryListed(tc.host, tc.repo); got != tc.want {
			t.Errorf("RepositoryListed(%q, %q) = %v, want %v", tc.host, tc.repo, got, tc.want)
		}
	}
}

func TestRepositoryInPath(t *testing.T) {
	s := NewSet(mustLists(t, nil, []string{"github.com/acme/bad", "gitlab.com/grp/sub/proj"}), nil)
	for _, tc := range []struct {
		host, path string
		want       bool
	}{
		{"github.com", "/acme/bad", true},
		{"github.com", "/acme/bad/", true},
		{"github.com", "/Acme/BAD/blob/main/x.sh", true},
		{"github.com", "/acme/bad.git/info/refs", true},
		{"github.com", "/acme/bad/releases/download/v1/a.zip", true},
		{"github.com", "/acme/good", false},
		{"github.com", "/acme", false},
		{"github.com", "/", false},
		{"github.com", "/acme/bad2", false},
		{"github.com", "/xacme/bad", false},
		{"github.com", "/other/acme/bad", false},
		{"raw.githubusercontent.com", "/acme/bad/main/x.sh", true},
		{"raw.githubusercontent.com", "/acme/good/main/x.sh", false},
		{"codeload.github.com", "/acme/bad/zip/refs/heads/main", true},
		{"api.github.com", "/repos/acme/bad/contents/x", true},
		{"api.github.com", "/repos/acme/good/contents/x", false},
		{"api.github.com", "/acme/bad", false},
		{"gitlab.com", "/grp/sub/proj/-/blob/main/x", true},
		{"gitlab.com", "/grp/sub/proj.git/info/refs", true},
		{"gitlab.com", "/grp/sub/other", false},
		{"example.com", "/acme/bad", false},
	} {
		if got := s.RepositoryInPath(tc.host, SplitPath(tc.path)); got != tc.want {
			t.Errorf("RepositoryInPath(%q, %q) = %v, want %v", tc.host, tc.path, got, tc.want)
		}
	}
}

func TestCompileIsTheSameInAnyOrder(t *testing.T) {
	a, _ := Compile(Entries{Hosts: []string{"b.example.com", "a.example.com", "b.example.com"}, URLs: []string{"x.example.com/1"}},
		Entries{Hosts: []string{"c.example.com"}})
	b, _ := Compile(Entries{Hosts: []string{"c.example.com"}}, Entries{URLs: []string{"x.example.com/1"}, Hosts: []string{"a.example.com", "b.example.com"}})
	if a.Version != b.Version || len(a.Hosts) != 3 {
		t.Errorf("versions %s and %s, hosts %v", a.Version, b.Version, a.Hosts)
	}
	c, _ := Compile(Entries{Hosts: []string{"a.example.com"}})
	d, _ := Compile(Entries{URLs: []string{"a.example.com"}})
	if c.Version == d.Version {
		t.Error("a host and a URL of the same text have one version")
	}
}
