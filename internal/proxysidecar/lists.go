package proxysidecar

import (
	"context"
	"fmt"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// DefaultCacheDir is where the proxy container has the project's sidecar/cache
// directory. It is the one writable mount besides the log, and holds only copies of the
// lists: the agent never has it.
const DefaultCacheDir = "/var/cache/ccodolo"

// DefaultListsEvery is how often the lists are fetched again.
const DefaultListsEvery = 24 * time.Hour

// listsRefreshTimeout is how long one refresh may take in all.
const listsRefreshTimeout = 10 * time.Minute

// listsState is the lists of a loaded proxy.
type listsState struct {
	set atomic.Pointer[blocklist.Set]
}

// Lists returns the version of the lists that are loaded, or "".
func (p *Proxy) Lists() string { return p.lists.set.Load().Version() }

// gitHostNames are the host names of the policy's [[git.hosts]]: the hosts on which
// an entry of a list can be a repository.
func gitHostNames(pol *netpolicy.Policy) []string {
	out := make([]string, 0, len(pol.Git))
	for _, h := range pol.Git {
		out = append(out, h.Host)
	}
	return out
}

// logLists writes what was loaded: the version, the counts and the entries that
// are on a forge or a git host and are not a whole repository, which apply to the
// web only.
func logLists(l *Log, verb string, set *blocklist.Set) {
	for _, line := range set.LogLines(verb) {
		l.Event(line)
	}
}

// refreshLists fetches the lists again every ListsEvery until the proxy stops. It
// fetches straight from this container, with its own client, and never through
// iron-proxy and the decision service: a list that is itself on a list could
// otherwise stop its own refresh. A failure is a line in the log, and the lists
// that are loaded stay. A refresh that gives the same version changes nothing.
func (p *Proxy) refreshLists(ref blocklist.Ref, gitHosts []string) {
	every := p.o.ListsEvery
	if every <= 0 {
		every = DefaultListsEvery
	}
	f := p.o.ListsFetcher
	if f == nil {
		f = &blocklist.Fetcher{}
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
		}
		p.refreshOnce(f, ref, gitHosts)
	}
}

// fetchKept fetches the lists and keeps the copy, and returns the name and the version. The
// parsed lists end with this call, so the caller does not hold them while it builds the set.
func fetchKept(ctx context.Context, f *blocklist.Fetcher, sources []string, dir string) (file, version string, err error) {
	res, err := f.Refresh(ctx, sources, dir)
	if err != nil {
		return "", "", err
	}
	return res.File, res.Lists.Version, nil
}

// refreshOnce is one refresh. The proxy holds the set that it has and one new thing at a time:
// the parsed lists, which are let go when fetchKept returns, and then the new set, which is made
// from the file as a stream. A collection runs between them, because the limit of the container
// is on what the process has, and the collector would otherwise let the heap grow to twice what is live.
func (p *Proxy) refreshOnce(f *blocklist.Fetcher, ref blocklist.Ref, gitHosts []string) {
	ctx, cancel := context.WithTimeout(context.Background(), listsRefreshTimeout)
	go func() {
		select {
		case <-p.done:
			cancel()
		case <-ctx.Done():
		}
	}()
	file, version, err := fetchKept(ctx, f, ref.Sources, p.o.CacheDir)
	cancel()
	curVersion := p.lists.set.Load().Version()
	if err != nil {
		p.log.Event(fmt.Sprintf("refreshing the lists failed, and the lists of version %s stay: %v", curVersion, err))
		return
	}
	if version == curVersion {
		p.log.Event(fmt.Sprintf("lists refreshed: version %s is unchanged", curVersion))
		return
	}
	runtime.GC()
	next, err := (&blocklist.Ref{File: file, Version: version}).LoadSet(p.o.CacheDir, gitHosts)
	if err != nil {
		p.log.Event(fmt.Sprintf("refreshing the lists failed, and the lists of version %s stay: %v", curVersion, err))
		return
	}
	p.mu.Lock()
	srv := p.srv
	p.mu.Unlock()
	if srv == nil {
		return
	}
	srv.SetLists(next)
	p.lists.set.Store(next)
	runtime.GC()
	logLists(p.log, "refreshed", next)
}
