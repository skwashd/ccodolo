package proxysidecar

// The bad site and repository lists, run against the real, pinned iron-proxy
// (CCODOLO_TEST_IRON_PROXY, which scripts/verify.sh proxy sets): a listed URL is
// refused at a host that is in allow, one bad file does not block its repository,
// a reload keeps the lists, the proxy refreshes them without going through its own
// decision service, and a refresh that fails keeps them.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/gitrules"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

var listSources = []string{"https://lists.example.com/urls.txt"}

// keepLists writes the lists to a new cache directory, as the host does, and
// returns the directory and what the load document says about them.
func keepLists(t *testing.T, e blocklist.Entries, sources []string) (string, *blocklist.Ref) {
	t.Helper()
	dir := t.TempDir()
	l, err := blocklist.Compile(e)
	must(t, err)
	file := blocklist.FileName(sources, l.Version)
	must(t, blocklist.WriteFile(filepath.Join(dir, file), l))
	return dir, &blocklist.Ref{File: file, Version: l.Version, Sources: sources}
}

func gitPolicy(t *testing.T, o sidecarOpts, hosts ...string) netpolicy.Policy {
	t.Helper()
	in := netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: o.allow, Deny: o.deny}
	for _, h := range hosts {
		in.Git = append(in.Git, gitrules.Host{Name: h})
	}
	p, err := netpolicy.Build(in)
	must(t, err)
	return p
}

// refusedBy returns the code of a refusal, and "" for a request that passed.
func refusedBy(t *testing.T, s *sidecar, port, url string) string {
	t.Helper()
	resp, _, err := get(t, s.client("https:"+port, false), url, "lists")
	if err != nil {
		t.Fatalf("%s: %v", url, err)
	}
	if resp.StatusCode == 403 {
		return resp.Header.Get(netpolicy.DeniedHeader)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("%s: status %d", url, resp.StatusCode)
	}
	return ""
}

func TestIron_ListedURLsAndRepositories(t *testing.T) {
	var up *upstream
	var dir string
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		var ref *blocklist.Ref
		dir, ref = keepLists(t, blocklist.Entries{
			Hosts: []string{"listed.test"},
			URLs: []string{
				"up.test:" + p + "/dl/v1/mal.exe",             // one bad file at an allowed host
				"up.test:" + p + "/acme/bad",                  // a whole repository
				"up.test:" + p + "/acme/tools/blob/main/x.sh", // one file of a repository
				"other.test:" + p + "/",                       // the root of an allowed host
			},
		}, listSources)
		return sidecarOpts{
			allow: []string{"up.test:" + p, "other.test:" + p, "listed.test:" + p},
			opts:  func(o *Options) { o.CacheDir = dir },
			load: func(s *sidecar, r *proxywire.LoadRequest) {
				r.Lists = ref
				// A policy with a [git] host, so that up.test can hold repositories.
				pj, err := gitPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p, "listed.test:" + p}}, "up.test").Marshal()
				must(t, err)
				r.Policy = pj
			},
		}
	}, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok " + r.URL.Path)) })
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)
	base := "https://up.test:" + p

	for name, tc := range map[string]struct{ url, want string }{
		"a listed file at a host in allow":           {base + "/dl/v1/mal.exe", "listed_site"},
		"another file at that host":                  {base + "/dl/v1/ok.exe", ""},
		"the same file with a query":                 {base + "/dl/v1/mal.exe?x=1", ""},
		"a listed host that is in allow":             {"https://listed.test:" + p + "/", "listed_site"},
		"the root of another allowed host, listed":   {"https://other.test:" + p + "/", "listed_site"},
		"another path of that host":                  {"https://other.test:" + p + "/x", ""},
		"a whole repository":                         {base + "/acme/bad", "listed_repository"},
		"a file inside the whole repository":         {base + "/acme/bad/blob/main/README.md", "listed_repository"},
		"a git fetch of the whole repository":        {base + "/acme/bad.git/info/refs?service=git-upload-pack", "listed_repository"},
		"one bad file does not block its repository": {base + "/acme/tools", ""},
		"another file of that repository":            {base + "/acme/tools/blob/main/README.md", ""},
		"the bad file of that repository":            {base + "/acme/tools/blob/main/x.sh", "listed_site"},
		"another repository":                         {base + "/acme/good", ""},
	} {
		t.Run(name, func(t *testing.T) {
			if got := refusedBy(t, s, p, tc.url); got != tc.want {
				t.Errorf("refused by %q, want %q", got, tc.want)
			}
		})
	}

	// The refusals carry the version of the lists, and the allowed requests do not.
	l, _ := blocklist.ReadFile(filepath.Join(dir, s.lastListsFile(t, dir)))
	log := s.log.String()
	if !strings.Contains(log, `"code":"listed_site"`) || !strings.Contains(log, `"lists":"`+l.Version+`"`) {
		t.Errorf("the log does not have the version of the lists:\n%s", log)
	}
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, `"code":"allowed"`) && strings.Contains(line, `"lists"`) {
			t.Errorf("an allowed request carries the lists: %s", line)
		}
	}
	for _, want := range []string{"lists loaded: version " + l.Version, "lists: not applied to Git: up.test:" + p + "/acme/tools/blob/main/x.sh"} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q", want)
		}
	}

	// A reload keeps the lists, and a host that it allows does not escape them.
	next := gitPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p, "listed.test:" + p, "more.test"}}, "up.test")
	if _, err := s.reload(next); err != nil {
		t.Fatal(err)
	}
	if got := refusedBy(t, s, p, base+"/dl/v1/mal.exe"); got != "listed_site" {
		t.Errorf("after a reload, the listed file was refused by %q", got)
	}
	if got := refusedBy(t, s, p, base+"/acme/bad"); got != "listed_repository" {
		t.Errorf("after a reload, the listed repository was refused by %q", got)
	}
	if got := refusedBy(t, s, p, base+"/dl/v1/ok.exe"); got != "" {
		t.Errorf("after a reload, another file was refused by %q", got)
	}
	st := s.status(t)
	if st.Lists != l.Version {
		t.Errorf("status says lists %q, want %q", st.Lists, l.Version)
	}
}

// lastListsFile is the one file in dir.
func (s *sidecar) lastListsFile(t *testing.T, dir string) string {
	t.Helper()
	m, _ := filepath.Glob(filepath.Join(dir, "lists-*.json"))
	if len(m) == 0 {
		t.Fatal("no copy of the lists")
	}
	return filepath.Base(m[0])
}

// A load that names lists that are not there stops the proxy, and one with no cache
// directory does too. Nothing starts without the limit that was asked for.
func TestSidecar_LoadRefusesListsItCannotRead(t *testing.T) {
	_, ref := keepLists(t, blocklist.Entries{Hosts: []string{"a.test"}}, listSources)
	for name, tc := range map[string]struct {
		cache string
		ref   *blocklist.Ref
	}{
		"no cache directory":     {"", ref},
		"a copy that is missing": {t.TempDir(), ref},
		"a bad file name":        {t.TempDir(), &blocklist.Ref{File: "../x", Version: ref.Version}},
	} {
		t.Run(name, func(t *testing.T) {
			s := startSidecar(t, sidecarOpts{
				allow: []string{"up.test"}, noIron: true,
				opts: func(o *Options) { o.CacheDir = tc.cache },
				load: func(_ *sidecar, r *proxywire.LoadRequest) { r.Lists = tc.ref },
			})
			if s.loadEr == nil || !strings.Contains(s.loadEr.Error(), "the lists were refused") {
				t.Fatalf("load error = %v", s.loadEr)
			}
		})
	}
}

// The proxy fetches the lists again by itself, from its own container, so a list that names
// the address of the list server cannot stop its own refresh. A new list takes effect, a refresh
// that fails keeps the last one, and the copy is kept in the cache directory.
func TestIron_ListsRefreshWithoutTheDecisionService(t *testing.T) {
	var mu sync.Mutex
	page := "up.test\n"
	list := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = w.Write([]byte(page))
	}))
	defer list.Close()
	setPage := func(p string) { mu.Lock(); page = p; mu.Unlock() }
	source := list.URL + "/list.txt"

	var up *upstream
	var dir string
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		var ref *blocklist.Ref
		// The first copy lists the list server itself, by address: it is a URL entry, and its
		// refresh is a request that this proxy never decides.
		dir, ref = keepLists(t, blocklist.Entries{Hosts: []string{"other.test"}, URLs: []string{strings.TrimPrefix(list.URL, "https://") + "/list.txt"}}, []string{source})
		return sidecarOpts{
			allow: []string{"up.test:" + p, "other.test:" + p},
			opts: func(o *Options) {
				o.CacheDir, o.ListsEvery = dir, 300*time.Millisecond
				o.ListsFetcher = &blocklist.Fetcher{Client: list.Client()}
			},
			load: func(_ *sidecar, r *proxywire.LoadRequest) { r.Lists = ref },
		}
	}, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ok")) })
	s.mustLoad()
	s.holdLifeline("")
	p := strconv.Itoa(up.port)

	if got := refusedBy(t, s, p, "https://other.test:"+p+"/"); got != "listed_site" {
		t.Fatalf("before the refresh, other.test was refused by %q", got)
	}
	if got := refusedBy(t, s, p, "https://up.test:"+p+"/"); got != "" {
		t.Fatalf("before the refresh, up.test was refused by %q", got)
	}
	// The server's list now names up.test and no longer names other.test.
	waitFor(t, "the refreshed list to refuse up.test", func() bool { return refusedBy(t, s, p, "https://up.test:"+p+"/") == "listed_site" })
	if got := refusedBy(t, s, p, "https://other.test:"+p+"/"); got != "" {
		t.Errorf("after the refresh, other.test, which is no longer listed, was refused by %q", got)
	}
	if m, _ := filepath.Glob(filepath.Join(dir, "lists-*.json")); len(m) != 2 {
		t.Errorf("the cache directory has %d copies, want the first and the refreshed one: %v", len(m), m)
	}
	if !strings.Contains(s.log.String(), "lists refreshed: version ") {
		t.Errorf("the log does not say that the lists were refreshed:\n%s", s.log.String())
	}

	// A refresh that fails, with a page that is not a list, leaves the lists as they were.
	setPage("<html>the list moved</html>\n")
	waitFor(t, "a failed refresh to be logged", func() bool { return strings.Contains(s.log.String(), "refreshing the lists failed") })
	if got := refusedBy(t, s, p, "https://up.test:"+p+"/"); got != "listed_site" {
		t.Errorf("after a failed refresh, up.test was refused by %q, and the lists should have stayed", got)
	}
	if strings.Contains(s.log.String(), list.URL) {
		t.Errorf("the log has the URL of the list:\n%s", s.log.String())
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// status asks the proxy what it has loaded.
func (s *sidecar) status(t *testing.T) proxywire.StatusReply {
	t.Helper()
	var out strings.Builder
	must(t, ctlsock.Send(context.Background(), s.sock, strings.NewReader(string(proxywire.StatusDocument())), &out))
	var r proxywire.StatusReply
	must(t, json.Unmarshal([]byte(out.String()), &r))
	return r
}
