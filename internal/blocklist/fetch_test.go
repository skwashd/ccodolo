package blocklist

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// server serves each path from the map, over TLS, and counts the requests. A path
// that is not there is a 404. It returns the fetcher that trusts it.
func server(t *testing.T, pages map[string]string) (*httptest.Server, *Fetcher, *atomic.Int64) {
	t.Helper()
	var n atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" {
			http.Error(w, "a credential was sent", http.StatusTeapot)
			return
		}
		body, ok := pages[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv, &Fetcher{Client: srv.Client()}, &n
}

const hostsList = "# a hosts file\n0.0.0.0 bad.example.com\n0.0.0.0 worse.example.net\n"
const urlList = "https://files.example.com/mal.exe\ngithub.com/acme/bad\n"

func TestFetchEachFormat(t *testing.T) {
	srv, f, _ := server(t, map[string]string{
		"/hosts.txt":   hostsList,
		"/domains.txt": "bad.example.com\nworse.example.net\n",
		"/urls.txt":    urlList,
	})
	for path, format := range map[string]Format{"/hosts.txt": FormatHosts, "/domains.txt": FormatDomains, "/urls.txt": FormatURLs} {
		e, err := f.Fetch(context.Background(), srv.URL+path)
		if err != nil || e.Format != format {
			t.Errorf("%s: %v, format %s", path, err, e.Format)
		}
	}
}

func TestFetchRefusals(t *testing.T) {
	srv, f, _ := server(t, map[string]string{"/html": "<html>login</html>\n", "/empty": "# nothing\n"})
	for name, tc := range map[string]struct{ path, want string }{
		"a page of HTML": {"/html", "line 1"},
		"no entries":     {"/empty", "no entries"},
		"a missing list": {"/gone", "answered 404"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.Fetch(context.Background(), srv.URL+tc.path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if strings.Contains(err.Error(), tc.path) || strings.Contains(err.Error(), "https://") {
				t.Errorf("the error repeats the URL: %v", err)
			}
		})
	}
	// A URL that cannot be a source never leaves the machine.
	for _, bad := range []string{"http://example.com/list", "https://u:p@example.com/l", "https://example.com/l?key=1", "ftp://example.com/l", "https://example.com/l#x"} {
		if _, err := f.Fetch(context.Background(), bad); err == nil || strings.Contains(err.Error(), "example.com") {
			t.Errorf("%q: err = %v", bad, err)
		}
	}
}

// A server that never stops is read up to the limit, and the fetch ends with an
// error, in a short time and without holding what it sent.
func TestFetchStopsAtTheLimitWhileReading(t *testing.T) {
	var sent atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := []byte(strings.Repeat("# "+strings.Repeat("c", 100)+"\n", 100))
		for r.Context().Err() == nil {
			n, err := w.Write(line)
			sent.Add(int64(n))
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client()}
	start := time.Now()
	_, err := f.Fetch(context.Background(), srv.URL+"/big")
	if err == nil || !strings.Contains(err.Error(), "larger than 50 MiB") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 30*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
	if got := sent.Load(); got > MaxBytes+(64<<20) {
		t.Errorf("the server was read to %d bytes: the limit is not enforced while reading", got)
	}
}

func TestFetchNeverRedirectsToPlainHTTP(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(hostsList)) }))
	defer plain.Close()
	var srvURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/to-http":
			http.Redirect(w, r, plain.URL+"/list", http.StatusFound)
		case "/to-https":
			http.Redirect(w, r, srvURL+"/list", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, srvURL+"/loop", http.StatusFound)
		default:
			_, _ = w.Write([]byte(hostsList))
		}
	}))
	defer srv.Close()
	srvURL = srv.URL
	f := &Fetcher{Client: srv.Client()}
	if _, err := f.Fetch(context.Background(), srv.URL+"/to-https"); err != nil {
		t.Errorf("a redirect to https: %v", err)
	}
	for _, p := range []string{"/to-http", "/loop"} {
		if _, err := f.Fetch(context.Background(), srv.URL+p); err == nil {
			t.Errorf("%s was followed", p)
		}
	}
}

func TestFetchSendsNoCredential(t *testing.T) {
	srv, f, _ := server(t, map[string]string{"/l": hostsList})
	// The server answers 418 when it sees an Authorization header or a cookie. A
	// client with a jar and a stored cookie would trip it on the second request.
	for range 2 {
		if _, err := f.Fetch(context.Background(), srv.URL+"/l"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFetchTimeout(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client(), Timeout: 300 * time.Millisecond}
	start := time.Now()
	if _, err := f.Fetch(context.Background(), srv.URL+"/slow"); err == nil {
		t.Fatal("a list that never ends was read")
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
}

func TestResolveFirstFetchKeepsACopy(t *testing.T) {
	srv, f, _ := server(t, map[string]string{"/a": hostsList, "/b": urlList})
	dir := t.TempDir()
	sources := []string{srv.URL + "/a", srv.URL + "/b"}
	r, err := f.Resolve(context.Background(), sources, dir)
	if err != nil || r.Stale {
		t.Fatalf("%+v %v", r, err)
	}
	if len(r.Lists.Hosts) != 2 || len(r.Lists.URLs) != 2 || !ValidFileName(r.File) {
		t.Errorf("lists %+v file %s", r.Lists, r.File)
	}
	got, err := ReadFile(filepath.Join(dir, r.File))
	if err != nil || got.Version != r.Lists.Version {
		t.Fatalf("the copy: %v", err)
	}
	// The same lists in another order are the same copy.
	r2, err := f.Resolve(context.Background(), []string{sources[1], sources[0]}, dir)
	if err != nil || r2.Lists.Version != r.Lists.Version {
		t.Errorf("another order: %v", err)
	}
}

func TestResolveFailedFirstFetchWithNoCopyStops(t *testing.T) {
	srv, f, _ := server(t, map[string]string{})
	dir := t.TempDir()
	_, err := f.Resolve(context.Background(), []string{srv.URL + "/missing"}, dir)
	if err == nil || !strings.Contains(err.Error(), "no earlier copy") {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Errorf("the cache has %d files", len(entries))
	}
}

func TestResolveFailedRefreshKeepsTheCopy(t *testing.T) {
	pages := map[string]string{"/a": hostsList}
	srv, f, _ := server(t, pages)
	dir := t.TempDir()
	src := []string{srv.URL + "/a"}
	first, err := f.Resolve(context.Background(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	// The list is now a page of HTML.
	delete(pages, "/a")
	pages["/a"] = "<html>moved</html>\n"
	r, err := f.Resolve(context.Background(), src, dir)
	if err != nil || !r.Stale || r.Lists.Version != first.Lists.Version || !strings.Contains(r.Warning, "last good copy") {
		t.Fatalf("%+v %v", r, err)
	}
	if strings.Contains(r.Warning, "https://") {
		t.Errorf("the warning has the URL: %s", r.Warning)
	}
	// Other lists have no copy to fall back to.
	if _, err := f.Resolve(context.Background(), []string{srv.URL + "/other"}, dir); err == nil {
		t.Error("a copy of other lists was used")
	}
	// A copy that was changed on disk is not used.
	path := filepath.Join(dir, first.File)
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), "bad.example.com", "good.example.com", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Resolve(context.Background(), src, dir); err == nil {
		t.Error("a copy that was changed was used")
	}
}

func TestPruneKeepsTheNewest(t *testing.T) {
	pages := map[string]string{"/a": "a1.example.com\n"}
	srv, f, _ := server(t, pages)
	dir := t.TempDir()
	src := []string{srv.URL + "/a"}
	var names []string
	for i := range 6 {
		pages["/a"] = fmt.Sprintf("a%d.example.com\n", i)
		r, err := f.Refresh(context.Background(), src, dir)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, r.File)
		old := time.Now().Add(-time.Duration(60-i) * time.Minute)
		_ = os.Chtimes(filepath.Join(dir, r.File), old, old)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "lists-*.json"))
	if len(files) > keepCopies+1 {
		t.Errorf("%d copies are kept", len(files))
	}
	if _, err := os.Stat(filepath.Join(dir, names[len(names)-1])); err != nil {
		t.Error("the newest copy was removed")
	}
}

func TestFileNames(t *testing.T) {
	name := FileName([]string{"https://a.example.com/x"}, "0123456789abcdef")
	if !ValidFileName(name) {
		t.Errorf("%s is not valid", name)
	}
	for _, bad := range []string{"", "../lists-0123456789ab-0123456789abcdef.json", "lists-0123456789ab-0123456789abcdef.json/x",
		"lists-0123456789ab-0123456789abcdeg.json", "lists-0123456789ab-0123456789abcde.json", "/etc/passwd", "lists-0123456789AB-0123456789abcdef.json"} {
		if ValidFileName(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
	if FileName([]string{"a", "b"}, "v") != FileName([]string{"b", "a", "a"}, "v") {
		t.Error("the order of the sources changes the name")
	}
}

// The digest of the sources is as case sensitive as the paths are: two lists whose paths differ
// only in case are two sets of sources.
func TestSourcesDigestKeepsPathCase(t *testing.T) {
	a := SourcesDigest([]string{"https://lists.example.com/Bad.txt"})
	b := SourcesDigest([]string{"https://lists.example.com/bad.txt"})
	if a == b {
		t.Error("two lists that differ in the case of the path have one digest")
	}
}

// A list that serves A, then B, then A again: the copy of the latest good fetch is A, and a
// later failure falls back to A and not to B, though B's file is newer by modification time
// and A's is the oldest. The age is that of the latest fetch, from the clock the fetcher has.
func TestLastGoodIsTheLatestFetchAndNotTheNewestFile(t *testing.T) {
	pages := map[string]string{"/a": "a.example.com\n"}
	srv, f, _ := server(t, pages)
	clock := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	f.Now = func() time.Time { return clock }
	dir := t.TempDir()
	src := []string{srv.URL + "/a"}
	fetch := func(page string, at time.Time) *Result {
		t.Helper()
		pages["/a"], clock = page, at
		r, err := f.Refresh(context.Background(), src, dir)
		if err != nil {
			t.Fatal(err)
		}
		// The files keep the times they were made at, as another process may change them.
		_ = os.Chtimes(filepath.Join(dir, r.File), at, at)
		return r
	}
	a := fetch("a.example.com\n", clock)
	b := fetch("b.example.com\n", clock.Add(24*time.Hour))
	// Another process touched B, and A's file is the oldest of the two.
	oldest := clock.Add(-48 * time.Hour)
	_ = os.Chtimes(filepath.Join(dir, a.File), oldest, oldest)
	a2 := fetch("a.example.com\n", clock.Add(48*time.Hour))
	if a2.File != a.File {
		t.Fatal("the same list gave another file")
	}
	// Now A's file is the oldest by time, and it is the latest fetch.
	_ = os.Chtimes(filepath.Join(dir, a.File), oldest, oldest)
	_ = os.Chtimes(filepath.Join(dir, b.File), clock.Add(72*time.Hour), clock.Add(72*time.Hour))
	pages["/a"] = "<html>moved</html>\n"
	r, err := f.Resolve(context.Background(), src, dir)
	if err != nil || !r.Stale || r.File != a.File {
		t.Fatalf("fell back to %v (%v), want %s", r, err, a.File)
	}
	if !strings.Contains(r.Warning, "2026-01-04 10:00 UTC") {
		t.Errorf("the age in the warning is not that of the latest fetch: %s", r.Warning)
	}
	// With the record gone it is the newest file that verifies.
	_ = os.Remove(filepath.Join(dir, "latest-"+SourcesDigest(src)+".json"))
	if name, _, _ := LastGood(dir, src); name != b.File {
		t.Errorf("without the record, the newest file is %s, got %s", b.File, name)
	}
	// A record that names a file that is not there, or a name with a path in it, is not used.
	_ = os.WriteFile(filepath.Join(dir, "latest-"+SourcesDigest(src)+".json"), []byte(`{"file":"../x","version":"v","at":"2026-01-01T00:00:00Z"}`), 0o644)
	if name, _, _ := LastGood(dir, src); name != b.File {
		t.Errorf("with a bad record, got %s", name)
	}
}

// A file with the right name that is damaged is written again by the next fetch, so the sidecar
// can load it, and a file that is whole is not written again.
func TestRefreshRewritesADamagedCopy(t *testing.T) {
	srv, f, _ := server(t, map[string]string{"/a": "a.example.com\nb.example.com\n"})
	dir := t.TempDir()
	src := []string{srv.URL + "/a"}
	r, err := f.Refresh(context.Background(), src, dir)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, r.File)
	for name, damage := range map[string]string{"garbage": "not json", "another version": strings.Replace(mustRead(t, path), "a.example.com", "c.example.com", 1), "empty": ""} {
		if err := os.WriteFile(path, []byte(damage), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFile(path); err == nil {
			t.Fatalf("%s: the damage was not damage", name)
		}
		if _, err := f.Refresh(context.Background(), src, dir); err != nil {
			t.Fatal(err)
		}
		if l, err := ReadFile(path); err != nil || l.Version != r.Lists.Version {
			t.Errorf("%s: the copy was not written again: %v", name, err)
		}
	}
	// A whole file is left alone.
	old := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_ = os.Chtimes(path, old, old)
	if _, err := f.Refresh(context.Background(), src, dir); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(path); !fi.ModTime().Equal(old) {
		t.Error("a whole copy was written again")
	}
}

func mustRead(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
