package gitgateway

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/gitwire"
)

// listsRig writes lists to a cache directory, as the host does, and starts a
// gateway that is told to load them.
func listsRig(t *testing.T, urls []string, hosts func(*forge) []gitwire.Host, public map[string]bool) (*rig, *blocklist.Lists) {
	t.Helper()
	dir := t.TempDir()
	l, err := blocklist.Compile(blocklist.Entries{URLs: urls})
	if err != nil {
		t.Fatal(err)
	}
	sources := []string{"https://lists.example.com/urls.txt"}
	file := blocklist.FileName(sources, l.Version)
	if err := blocklist.WriteFile(dir+"/"+file, l); err != nil {
		t.Fatal(err)
	}
	r := startRig(t, rigOptions{
		hosts: hosts,
		opts: func(o *Options) {
			o.CacheDir = dir
			o.Public = fakePublic(public)
		},
		edit: func(req *gitwire.LoadRequest) {
			req.Lists = &blocklist.Ref{File: file, Version: l.Version, Sources: sources}
		},
	})
	seedStandard(r.forge, t)
	r.lifeline()
	return r, l
}

// A repository on a list is refused over SSH, with real git, in each way that [git] lets
// one in: push, fetch and public. One that is not listed works as before. One bad
// file of a repository does not block it.
func TestListedRepositoryIsRefusedOverSSH(t *testing.T) {
	requireGit(t)
	r, l := listsRig(t,
		[]string{"forge.test/owner/app", "forge.test/owner/lib", "forge.test/owner/secret", "forge.test/owner/other/blob/main/x.sh"},
		forgeHosts([]string{"owner/app", "owner/other"}, []string{"owner/lib"}, true),
		map[string]bool{"forge.test/owner/secret": true, "forge.test/owner/open": true},
	)
	work := t.TempDir()
	for name, repo := range map[string]string{"push": "owner/app", "fetch": "owner/lib", "public": "owner/secret"} {
		out, err := r.git(work, nil, "ls-remote", "git@forge.test:"+repo+".git")
		if err == nil || !strings.Contains(out, "is on a list of bad repositories") {
			t.Errorf("%s: a listed repository was not refused:\n%s", name, out)
		}
	}
	// A push of a listed repository that is in push.
	src := t.TempDir()
	runGit(t, src, "init", "-b", "main")
	runGit(t, src, "commit", "--allow-empty", "-m", "x")
	if out, err := r.git(src, nil, "push", "git@forge.test:owner/app.git", "main"); err == nil {
		t.Errorf("a push to a listed repository worked:\n%s", out)
	}
	// owner/other is in push, and only a file of it is on a list: the repository works.
	r.forge.seedRepo(t, "owner/other", map[string]string{"README": "other\n"})
	if out, err := r.git(work, nil, "ls-remote", "git@forge.test:owner/other.git"); err != nil {
		t.Errorf("a repository with one bad file listed was refused: %v\n%s", err, out)
	}
	// A repository that is public and is not listed is still allowed.
	r.forge.seedRepo(t, "owner/open", map[string]string{"README": "open\n"})
	if out, err := r.git(work, nil, "ls-remote", "git@forge.test:owner/open.git"); err != nil {
		t.Errorf("a public repository that is not listed was refused: %v\n%s", err, out)
	}
	logs := r.logs.String()
	for _, want := range []string{`"lists":"` + l.Version + `"`, `listed repository`, `lists loaded: version ` + l.Version, `lists: not applied to Git: forge.test/owner/other/blob/main/x.sh`} {
		if !strings.Contains(logs, want) {
			t.Errorf("the log does not have %q:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, "https://") {
		t.Errorf("the log has a URL:\n%s", logs)
	}
}

// Without lists the same repositories work, so the refusal above is the lists' own.
func TestListedRepositoryWorksWithoutLists(t *testing.T) {
	requireGit(t)
	r := startRig(t, rigOptions{hosts: forgeHosts([]string{"owner/app"}, []string{"owner/lib"}, false)})
	seedStandard(r.forge, t)
	r.lifeline()
	for _, repo := range []string{"owner/app", "owner/lib"} {
		if out, err := r.git(t.TempDir(), nil, "ls-remote", "git@forge.test:"+repo+".git"); err != nil {
			t.Errorf("%s: %v\n%s", repo, err, out)
		}
	}
	if strings.Contains(r.logs.String(), "lists") {
		t.Errorf("a gateway with no lists wrote about them:\n%s", r.logs.String())
	}
}

// A load that names lists that are not there, or are not the version that was sent, stops
// the gateway.
func TestLoadRefusesLists(t *testing.T) {
	dir := t.TempDir()
	l, _ := blocklist.Compile(blocklist.Entries{URLs: []string{"forge.test/a/b"}})
	file := blocklist.FileName([]string{"https://lists.example.com/x"}, l.Version)
	if err := blocklist.WriteFile(dir+"/"+file, l); err != nil {
		t.Fatal(err)
	}
	userSigner, userPEM := newKey(t)
	f := newForge(t, userSigner.PublicKey())
	for name, tc := range map[string]struct {
		cache string
		ref   blocklist.Ref
	}{
		"a copy that is not there": {dir, blocklist.Ref{File: blocklist.FileName([]string{"x"}, "0123456789abcdef"), Version: "0123456789abcdef"}},
		"another version":          {dir, blocklist.Ref{File: file, Version: "0123456789abcdef"}},
		"a name with a path in it": {dir, blocklist.Ref{File: "../" + file, Version: l.Version}},
		"no cache directory":       {"", blocklist.Ref{File: file, Version: l.Version}},
	} {
		t.Run(name, func(t *testing.T) {
			g := New(Options{SSHAddr: "127.0.0.1:0", LifelineAddr: "127.0.0.1:0", CacheDir: tc.cache})
			defer g.Close()
			doc := mustJSON(gitwire.LoadRequest{Version: gitwire.Version, Token: newToken(), PrivateKey: userPEM,
				Hosts: []gitwire.Host{{Host: "forge.test", HostKey: f.hostKeyLine()}}, Lists: &tc.ref})
			if _, err := g.Load([]byte(doc)); err == nil || !strings.Contains(err.Error(), "the lists were refused") {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

// The table of internal/blocklist/testdata/repositories.json, over SSH with real git: each
// repository is in fetch, exists on the forge, and is refused when the table says it is listed,
// and works when it is not. The same table gives the same answers over HTTPS (internal/netpolicy)
// and in the launch warning (cmd). A GitLab group that a list names is refused for the projects
// below it.
func TestRepositoryTableOverSSH(t *testing.T) {
	requireGit(t)
	b, err := os.ReadFile("../blocklist/testdata/repositories.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab struct {
		URLs     []string `json:"urls"`
		GitHosts []string `json:"git_hosts"`
		Cases    []struct {
			Host, Repo string
			Listed     bool
			SSH        *bool
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &tab); err != nil {
		t.Fatal(err)
	}
	fetch := map[string][]string{}
	for _, c := range tab.Cases {
		if c.SSH == nil || *c.SSH {
			fetch[c.Host] = append(fetch[c.Host], c.Repo)
		}
	}
	// The hosts are named as the table names them, with the forge's own host key, which the
	// request for a key says replaces the shipped one.
	hosts := func(f *forge) []gitwire.Host {
		var out []gitwire.Host
		for h, repos := range fetch {
			out = append(out, gitwire.Host{Host: h, HostKey: f.hostKeyLine(), Fetch: repos})
		}
		return out
	}
	r, _ := listsRig(t, tab.URLs, hosts, nil)
	for _, c := range tab.Cases {
		if c.SSH != nil && !*c.SSH {
			continue
		}
		// Two names of the table differ only by case. On a file system that ignores case
		// (macOS by default) they are one directory, which is seeded once.
		if _, err := os.Stat(filepath.Join(r.forge.root, filepath.FromSlash(c.Repo)+".git", "HEAD")); err == nil {
			continue
		}
		r.forge.seedRepo(t, c.Repo, map[string]string{"README": c.Repo + "\n"})
	}
	for _, c := range tab.Cases {
		if c.SSH != nil && !*c.SSH {
			continue
		}
		out, err := r.git(t.TempDir(), nil, "ls-remote", "git@"+c.Host+":"+c.Repo+".git")
		refused := err != nil && strings.Contains(out, "is on a list of bad repositories")
		if refused != c.Listed || (!c.Listed && err != nil) {
			t.Errorf("%s %s: refused by a list = %v (err %v), listed should be %v\n%s", c.Host, c.Repo, refused, err, c.Listed, out)
		}
	}
	// The one the review named: a clone of a project below a listed group.
	if out, err := r.git(t.TempDir(), nil, "clone", "git@gitlab.com:badgroup/tools/payload.git", "x"); err == nil || !strings.Contains(out, "is on a list of bad repositories") {
		t.Errorf("a clone below a listed group worked or was refused for another reason:\n%s", out)
	}
}
