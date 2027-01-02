package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

// listServer serves pages over TLS and puts a fetcher that trusts it in place of the
// launch's. It returns the server's URL and how many requests it has had.
func listServer(t *testing.T, pages map[string]string) (string, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	old := blockFetcher
	blockFetcher = &blocklist.Fetcher{Client: srv.Client()}
	t.Cleanup(func() { blockFetcher = old })
	return srv.URL, &n
}

const (
	hostsPage = "# hosts\n0.0.0.0 bad.example.com\n"
	urlsPage  = "github.com/acme/tools\ngithub.com/acme/other/releases/download/v1/x.zip\nevil.example.org/mal.exe\n"
)

func cacheFiles(t *testing.T, projectPath string) []string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(docker.SidecarDir(projectPath), "cache", "lists-*.json"))
	return m
}

func proxyRunArgs(f *netFixture) []string {
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "proxy" {
			return c.Args
		}
	}
	return nil
}

// With [network] on, the proxy has the cache directory writable and is told where it is, the
// load document names the copy and the sources, and the copy is on the host.
func TestBlocklistsReachTheProxy(t *testing.T) {
	base, n := listServer(t, map[string]string{"/hosts.txt": hostsPage, "/urls.txt": urlsPage})
	f := setupNet(t, "", projectClaude+netDeny+"blocklists = [\""+base+"/hosts.txt\", \""+base+"/urls.txt\"]\n")
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 2 {
		t.Errorf("%d fetches, want 2", n.Load())
	}
	files := cacheFiles(t, f.projectPath)
	if len(files) != 1 {
		t.Fatalf("copies = %v", files)
	}
	l, err := blocklist.ReadFile(files[0])
	if err != nil || len(l.Hosts) != 1 || len(l.URLs) != 3 {
		t.Fatalf("the copy: %+v, %v", l, err)
	}
	argv := strings.Join(proxyRunArgs(f), " ")
	cache := filepath.Join(docker.SidecarDir(f.projectPath), "cache")
	if !strings.Contains(argv, "-cache-dir "+docker.ListsCacheDir) || !strings.Contains(argv, "source="+cache+",target="+docker.ListsCacheDir) || strings.Contains(argv, "source="+cache+",target="+docker.ListsCacheDir+",readonly") {
		t.Errorf("the proxy's argv:\n%s", argv)
	}
	var doc string
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" {
			doc = string(c.Stdin)
		}
	}
	for _, want := range []string{`"lists":{"file":"` + filepath.Base(files[0]) + `","version":"` + l.Version + `","sources":["` + base + `/hosts.txt","` + base + `/urls.txt"]}`} {
		if !strings.Contains(doc, want) {
			t.Errorf("the load document lacks %q", want)
		}
	}
	for _, want := range []string{"Bad site and repository lists, refused before allow: 2 lists: 1 hosts, 3 URLs, 1 of them repositories. Version " + l.Version,
		"fetches the lists again each day", "1 entry on a git host name a part of a repository"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	// A list's URL is not shown: only counts and the version.
	if strings.Contains(stderr, base) {
		t.Errorf("stderr shows the URL of a list:\n%s", stderr)
	}
}

// With [git] alone, blocklists applies to Git: the gateway has the directory read only and no
// sources, there is no refresh, and the launch says so. A repository that is in push and on a
// list is named.
func TestBlocklistsApplyToGitAlone(t *testing.T) {
	base, _ := listServer(t, map[string]string{"/urls.txt": urlsPage})
	f := setupNet(t, gitGlobal, projectClaude+"\n[network]\nblocklists = [\""+base+"/urls.txt\"]\n")
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	var gw, doc string
	for _, c := range f.net.calls {
		switch f.net.label(c.Args) {
		case "git":
			gw = strings.Join(c.Args, " ")
		case "load-git":
			doc = string(c.Stdin)
		}
	}
	cache := filepath.Join(docker.SidecarDir(f.projectPath), "cache")
	if !strings.Contains(gw, "-cache-dir "+docker.ListsCacheDir) || !strings.Contains(gw, "source="+cache+",target="+docker.ListsCacheDir+",readonly") {
		t.Errorf("the gateway's argv:\n%s", gw)
	}
	if !strings.Contains(doc, `"lists":{"file":"lists-`) || strings.Contains(doc, "sources") {
		t.Errorf("the gateway's document: %s", doc)
	}
	for _, want := range []string{"[network] is off, so blocklists applies to Git alone", "keeps the copy it started with",
		"acme/tools on github.com is in push and is on a list of bad repositories, so it is refused"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if len(proxyRunArgs(f)) != 0 {
		t.Error("a proxy was started for blocklists alone")
	}
}

// A first fetch that fails, with no copy, stops the launch before anything is made. A
// refresh that fails, with a copy, goes on with a warning.
func TestBlocklistsFailedFetch(t *testing.T) {
	pages := map[string]string{"/urls.txt": urlsPage}
	base, _ := listServer(t, pages)
	f := setupNet(t, "", projectClaude+netDeny+"blocklists = [\""+base+"/urls.txt\"]\n")
	delete(pages, "/urls.txt")
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "no earlier copy") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "net" || c == "proxy" || c == "run" {
			t.Errorf("%s ran after a first fetch that failed: %v", c, f.rec.calls)
		}
	}
	if strings.Contains(err.Error(), base) {
		t.Errorf("the error shows the URL: %v", err)
	}

	pages["/urls.txt"] = urlsPage
	f = setupNet(t, "", projectClaude+netDeny+"blocklists = [\""+base+"/urls.txt\"]\n")
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	// The same project, a server that is now broken.
	f.rec.calls, f.net.calls, f.net.nets = nil, nil, map[string][]string{}
	pages["/urls.txt"] = "<html>moved</html>\n"
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatalf("a failed refresh with a copy stopped the launch: %v", err)
	}
	if !strings.Contains(stderr, "Warning:") || !strings.Contains(stderr, "last good copy is used") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// With neither section on, nothing is fetched, nothing is made and the launch says so. Without
// blocklists the launch has no cache directory.
func TestBlocklistsWithNothingToLimit(t *testing.T) {
	base, n := listServer(t, map[string]string{"/urls.txt": urlsPage})
	rec, projectPath := setupLaunch(t, "", projectClaude+"\n[network]\nblocklists = [\""+base+"/urls.txt\"]\n")
	_ = rec
	var err error
	stderr := captureStderr(t, func() { err = runRoot(rootCmd, nil) })
	if err != nil {
		t.Fatal(err)
	}
	if n.Load() != 0 {
		t.Errorf("%d fetches with nothing to limit", n.Load())
	}
	if !strings.Contains(stderr, "[network] blocklists is set, but neither [network] (unknown) nor [git] is on") {
		t.Errorf("stderr:\n%s", stderr)
	}
	if _, err := os.Stat(filepath.Join(docker.SidecarDir(projectPath), "cache")); err == nil {
		t.Error("a cache directory was made")
	}

	// A launch with [network] and no blocklists has no cache, no argument and no extra mount.
	f := setupNet(t, "", projectClaude+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(docker.SidecarDir(f.projectPath), "cache")); err == nil {
		t.Error("a cache directory was made with no blocklists")
	}
	if argv := strings.Join(proxyRunArgs(f), " "); strings.Contains(argv, "cache") {
		t.Errorf("the proxy's argv has the cache:\n%s", argv)
	}
}

// The merged config reaches the launch: a list from the global file is used with the project's.
func TestBlocklistsSourcesAreTheUnion(t *testing.T) {
	cfg := &config.Config{Network: &config.NetworkConfig{Blocklists: []string{"https://a.example.com/x"}}}
	if got := cfg.Network.BlocklistSources(); len(got) != 1 {
		t.Errorf("sources = %v", got)
	}
}

// The table of internal/blocklist/testdata/repositories.json, in the launch warning: a repository in
// fetch or push is named when a list names it or a group above it, and not otherwise. The same table
// gives the same answers on the web and over SSH.
func TestRepositoryTableInTheLaunchWarning(t *testing.T) {
	b, err := os.ReadFile("../internal/blocklist/testdata/repositories.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab struct {
		URLs     []string `json:"urls"`
		GitHosts []string `json:"git_hosts"`
		Cases    []struct {
			Host, Repo string
			Listed     bool
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &tab); err != nil {
		t.Fatal(err)
	}
	l, err := blocklist.Compile(blocklist.Entries{URLs: tab.URLs})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"push", "fetch"} {
		for _, c := range tab.Cases {
			h := config.GitHost{Host: c.Host}
			if kind == "push" {
				h.Push = []string{c.Repo}
			} else {
				h.Fetch = []string{c.Repo}
			}
			cfg := &config.Config{Git: &config.GitConfig{Key: "~/.ssh/k", Hosts: []config.GitHost{h}}}
			bl := &blockLaunch{set: blocklist.NewSet(l, tab.GitHosts)}
			lines := bl.listedInGit(cfg)
			if (len(lines) == 1) != c.Listed || len(lines) > 1 {
				t.Errorf("%s %s in %s: %d warnings, listed should be %v", c.Host, c.Repo, kind, len(lines), c.Listed)
			}
		}
	}
}
