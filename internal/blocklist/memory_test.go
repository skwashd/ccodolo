package blocklist

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// peakHeap runs f and returns the most that the heap held while it ran, above what it held
// before. It samples every millisecond with the heap in use including garbage, which is
// what a container's limit counts, and the default collector.
func peakHeap(f func()) (above uint64) {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	base := m.HeapAlloc
	var mu sync.Mutex
	peak := base
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		var s runtime.MemStats
		for {
			select {
			case <-stop:
				return
			default:
			}
			runtime.ReadMemStats(&s)
			mu.Lock()
			peak = max(peak, s.HeapAlloc)
			mu.Unlock()
			time.Sleep(time.Millisecond)
		}
	}()
	f()
	close(stop)
	<-done
	mu.Lock()
	defer mu.Unlock()
	return peak - base
}

// bigServer serves two lists that together hold the most that the limits allow: MaxEntries
// entries, 60 percent as domains and the rest as URLs.
func bigServer(t *testing.T, domains, urls int) (*httptest.Server, *Fetcher, []string) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/domains.txt":
			var sb strings.Builder
			for i := range domains {
				fmt.Fprintf(&sb, "host%d.sub%d.bad%d.example.com\n", i, i%97, i%4001)
				if sb.Len() > 1<<20 {
					_, _ = w.Write([]byte(sb.String()))
					sb.Reset()
				}
			}
			_, _ = w.Write([]byte(sb.String()))
		case "/urls.txt":
			var sb strings.Builder
			for i := range urls {
				fmt.Fprintf(&sb, "https://files%d.example.net/dl/%d/payload-%d.exe?id=%d\n", i%1013, i, i, i*7)
				if sb.Len() > 1<<20 {
					_, _ = w.Write([]byte(sb.String()))
					sb.Reset()
				}
			}
			_, _ = w.Write([]byte(sb.String()))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &Fetcher{Client: srv.Client()}, []string{srv.URL + "/domains.txt", srv.URL + "/urls.txt"}
}

// The most that the limits allow is MaxEntries entries. Building the set from the fetch holds the
// entries once, and the peak is stated here: the figure is measured on Linux arm64 (see the
// comment that sized the proxy before internal/proxymem, in the history of internal/docker/net_argv.go) and the bound has room for
// another machine.
func TestPeakHeapOfTheLargestSetAtLaunch(t *testing.T) {
	if testing.Short() {
		t.Skip("the largest set")
	}
	_, f, sources := bigServer(t, MaxEntries*6/10, MaxEntries*4/10)
	var l *Lists
	var set *Set
	var err error
	peak := peakHeap(func() {
		l, err = f.FetchAll(context.Background(), sources)
		if err == nil {
			set = NewSet(l, nil)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the largest set (%d entries): peak %d MiB above the start, to fetch, parse, join and build the set", l.Entries(), peak>>20)
	const bound = 220 << 20
	if peak > bound {
		t.Errorf("peak %d MiB is over the %d MiB that is stated", peak>>20, bound>>20)
	}
	runtime.KeepAlive(set)
}

// The daily refresh holds the set that it has and one new thing at a time: the parsed lists while
// they are written, and then the new set, made from the file. The peak is above a heap that
// already holds the old set, as it does in the proxy.
func TestPeakHeapOfARefreshWithTheOldSetHeld(t *testing.T) {
	if testing.Short() {
		t.Skip("the largest set")
	}
	_, f, sources := bigServer(t, MaxEntries*6/10, MaxEntries*4/10)
	dir := t.TempDir()
	// The old set: the same size, from a first fetch.
	first, err := f.Refresh(context.Background(), sources, dir)
	if err != nil {
		t.Fatal(err)
	}
	old, err := (&Ref{File: first.File, Version: first.Lists.Version}).LoadSet(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	first = nil
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	t.Logf("the old set of %d entries, held: %d MiB", MaxEntries, ms.HeapAlloc>>20)
	var next *Set
	peak := peakHeap(func() {
		file, version := func() (string, string) {
			res, err := f.Refresh(context.Background(), sources, dir)
			if err != nil {
				t.Fatal(err)
			}
			return res.File, res.Lists.Version
		}()
		runtime.GC()
		next, err = (&Ref{File: file, Version: version}).LoadSet(dir, nil)
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Logf("a refresh with the old set held: peak %d MiB above the old set", peak>>20)
	const bound = 320 << 20
	if peak > bound {
		t.Errorf("peak %d MiB is over the %d MiB that is stated", peak>>20, bound>>20)
	}
	runtime.KeepAlive(old)
	runtime.KeepAlive(next)
}

// The git gateway uses only the repositories, so it reads the copy as a stream and keeps those.
// A copy with 500,000 hosts and 100,000 URLs loads in a few MiB, well inside the 128 MiB that the
// gateway has, and the version it gives is the one of the whole copy.
func TestGatewayLoadOfALargeCopyStaysSmall(t *testing.T) {
	if testing.Short() {
		t.Skip("a large copy")
	}
	l := bigLists(t)
	dir := t.TempDir()
	path := filepath.Join(dir, FileName([]string{"x"}, l.Version))
	if err := WriteFile(path, l); err != nil {
		t.Fatal(err)
	}
	version, hosts := l.Version, len(l.Hosts)
	l = nil
	var set *Set
	var err error
	peak := peakHeap(func() {
		set, err = (&Ref{File: filepath.Base(path), Version: version}).LoadRepositories(dir, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the gateway's load of %d hosts and 100000 URLs: peak %d MiB above the start, %d repositories kept", hosts, peak>>20, len(set.Repositories()))
	const bound = 12 << 20
	if peak > bound {
		t.Errorf("peak %d MiB is over the %d MiB that is stated", peak>>20, bound>>20)
	}
	if set.Version() != version || len(set.Repositories()) != 4000 {
		t.Errorf("version %q, %d repositories", set.Version(), len(set.Repositories()))
	}
	if h, u, _ := set.Counts(); h != 0 || u != 0 {
		t.Errorf("the gateway's set holds %d hosts and %d URLs", h, u)
	}
	if !set.RepositoryListed("github.com", "owner25/repo25") || set.RepositoryListed("github.com", "owner26/repo26") {
		t.Error("the repositories of the gateway's set are not those of the copy")
	}
}

// Over the limit, the lists stop at the list that goes over, which is named, and the other list
// is not read to its end.
func TestEntriesAreCountedAcrossLists(t *testing.T) {
	var served sync2
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := 700_000
		if r.URL.Path == "/b.txt" {
			n = 5_000_000
		}
		for i := range n {
			c, err := fmt.Fprintf(w, "h%d.%s.example.com\n", i, strings.TrimPrefix(r.URL.Path, "/"))
			served.add(r.URL.Path, c)
			if err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	f := &Fetcher{Client: srv.Client()}
	_, err := f.FetchAll(context.Background(), []string{srv.URL + "/a.txt", srv.URL + "/b.txt"})
	if err == nil || !strings.Contains(err.Error(), "list at 127.0.0.1") || !strings.Contains(err.Error(), "more than 1000000 entries") {
		t.Fatalf("err = %v", err)
	}
	if got := served.get("/b.txt"); got > 20<<20 {
		t.Errorf("the second list was read for %d MiB after the first had used most of the room", got>>20)
	}
}

type sync2 struct {
	mu sync.Mutex
	m  map[string]int
}

func (s *sync2) add(k string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]int{}
	}
	s.m[k] += n
}

func (s *sync2) get(k string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[k]
}
