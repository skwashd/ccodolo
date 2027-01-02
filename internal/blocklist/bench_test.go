package blocklist

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

var timeNow = time.Now

// bigLists makes lists the size of real ones: 500,000 hosts and 100,000 URLs, with
// a few thousand repositories among the URLs.
func bigLists(tb testing.TB) *Lists {
	tb.Helper()
	hosts := make([]string, 0, 500_000)
	for i := range 500_000 {
		hosts = append(hosts, fmt.Sprintf("host%d.sub%d.bad%d.example.com", i, i%97, i%4001))
	}
	urls := make([]string, 0, 100_000)
	for i := range 100_000 {
		switch i % 25 {
		case 0:
			urls = append(urls, fmt.Sprintf("github.com/owner%d/repo%d", i, i))
		default:
			urls = append(urls, fmt.Sprintf("files%d.example.net/dl/%d/payload-%d.exe?id=%d", i%1013, i, i, i*7))
		}
	}
	l, err := Compile(Entries{Hosts: hosts, URLs: urls})
	if err != nil {
		tb.Fatal(err)
	}
	return l
}

// heap is the bytes in use after a collection.
func heap() uint64 {
	runtime.GC()
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapAlloc
}

// The memory of a set of the size of real lists is reported with -v. It has to
// fit in the proxy's 1 GiB with room: the limit here is a fifth of it.
func TestMemoryOfALargeSet(t *testing.T) {
	if testing.Short() {
		t.Skip("a large set")
	}
	l := bigLists(t)
	before := heap()
	s := NewSet(l, nil)
	after := heap()
	used := int64(after) - int64(before)
	h, u, r := s.Counts()
	t.Logf("%d hosts, %d URLs, %d repositories: the set uses %.1f MiB of heap (the parsed lists, held by the caller as well, use %.1f MiB)",
		h, u, r, float64(used)/(1<<20), float64(before)/(1<<20))
	if used > 200<<20 {
		t.Errorf("the set uses %d MiB", used>>20)
	}
	runtime.KeepAlive(l)
	runtime.KeepAlive(s)
}

func BenchmarkSet(b *testing.B) {
	l := bigLists(b)
	s := NewSet(l, nil)
	b.Run("host_miss", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.HostListed("registry.npmjs.org")
		}
	})
	b.Run("host_miss_deep", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.HostListed("a.b.c.d.e.f.g.registry.npmjs.org")
		}
	})
	b.Run("host_hit_subdomain", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.HostListed("x.host1.sub1.bad1.example.com")
		}
	})
	b.Run("url_miss", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.URLListed(KeyOf(true, "registry.npmjs.org", 443, "/left-pad/-/left-pad-1.3.0.tgz"))
		}
	})
	b.Run("url_hit", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.URLListed(KeyOf(true, "files1.example.net", 443, "/dl/1/payload-1.exe?id=7"))
		}
	})
	b.Run("repository_miss_other_host", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			s.RepositoryInPath("registry.npmjs.org", []string{"a", "b", "c"})
		}
	})
	b.Run("repository_miss_forge", func(b *testing.B) {
		segs := []string{"acme", "good", "blob", "main", "x.sh"}
		for i := 0; i < b.N; i++ {
			s.RepositoryInPath("github.com", segs)
		}
	})
}

// Reading the copy back is what a sidecar does at load, before it answers.
func TestReadingALargeCopy(t *testing.T) {
	if testing.Short() {
		t.Skip("a large copy")
	}
	l := bigLists(t)
	path := t.TempDir() + "/copy.json"
	if err := WriteFile(path, l); err != nil {
		t.Fatal(err)
	}
	t0 := timeNow()
	got, err := ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	took := timeNow().Sub(t0)
	t.Logf("reading and verifying a copy of %d entries took %s", got.Entries(), took)
	// The race detector makes this several times slower (CI on macOS: 6.4 seconds), so
	// the limit is for a build without it.
	if took.Seconds() > 5 && !raceDetector {
		t.Errorf("took %s", took)
	}
}
