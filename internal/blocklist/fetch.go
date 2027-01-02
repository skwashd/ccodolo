package blocklist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// FetchTimeout is how long one list may take, from the request to the last byte.
const FetchTimeout = 2 * time.Minute

// Fetcher fetches lists over HTTPS. A zero Fetcher is the one ccodolo uses: the
// host's own network, the default transport (so a proxy in the environment is
// used), no cookie, no credential and no header but a User-Agent.
type Fetcher struct {
	// Client is for a test, which needs one that trusts its own server. Its
	// CheckRedirect is replaced, so a test cannot turn the rule off.
	Client *http.Client
	// Timeout is FetchTimeout when zero.
	Timeout time.Duration
	// Now is the clock for the record of the latest copy. Nil is time.Now.
	Now func() time.Time
}

func (f *Fetcher) client() *http.Client {
	var c http.Client
	if f.Client != nil {
		c = *f.Client
	}
	c.Jar = nil
	c.Timeout = f.Timeout
	if c.Timeout == 0 {
		c.Timeout = FetchTimeout
	}
	// A redirect may go to another host, as a list on GitHub does to its own
	// content host, but never to plain HTTP: the list would then be open to change on
	// the way, which is what https is for.
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return errors.New("the list redirected to a URL that is not https")
		}
		if len(via) >= 5 {
			return errors.New("the list redirected more than 5 times")
		}
		return nil
	}
	return &c
}

func (f *Fetcher) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

// Fetch fetches and parses one list. The size limit is enforced while the body is read: a
// body that is larger is never held. A body that arrives compressed is limited after
// it is unpacked. The error never holds the URL, only the host.
func (f *Fetcher) Fetch(ctx context.Context, source string) (Entries, error) {
	var e Entries
	if err := f.fetchInto(ctx, source, &e, MaxEntries); err != nil {
		return Entries{}, err
	}
	return e, nil
}

// fetchInto adds the entries of one list to out, as Parse does, with out holding at most max.
func (f *Fetcher) fetchInto(ctx context.Context, source string, out *Entries, max int) error {
	host, err := ParseSource(source)
	if err != nil {
		return fmt.Errorf("a list is not a URL that can be fetched: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, f.client().Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil {
		return fmt.Errorf("list at %s: it is not a URL that can be fetched", host)
	}
	req.Header.Set("User-Agent", "ccodolo-blocklist")
	req.Header.Set("Accept", "text/plain, */*;q=0.1")
	resp, err := f.client().Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return fmt.Errorf("list at %s: %w", host, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("list at %s: the server answered %d", host, resp.StatusCode)
	}
	if err := parseInto(resp.Body, out, max); err != nil {
		return fmt.Errorf("list at %s: %w", host, err)
	}
	// Anything left after the reader stopped is not read.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1))
	return nil
}

// FetchAll fetches every source and joins them. It stops at the first that fails, and at the
// list that takes the lists over MaxEntries together, which it names. The entries of every list
// go into one pair of slices as they are read, and are sorted and deduplicated in place, so the
// lists are held once and not once for each list and again when joined.
func (f *Fetcher) FetchAll(ctx context.Context, sources []string) (*Lists, error) {
	var all Entries
	for _, s := range sources {
		if err := f.fetchInto(ctx, s, &all, MaxEntries); err != nil {
			return nil, err
		}
	}
	return compileOwned(&all)
}

// Result is what a launch gets from Resolve.
type Result struct {
	Lists *Lists
	// File is the name of the file in the cache directory that holds Lists.
	File string
	// Stale is true when the fetch failed and the last good copy is used.
	Stale bool
	// Warning says why, when Stale is true.
	Warning string
}

// latest is the record of which copy was the result of the latest good fetch of one set of
// sources. It is written by rename, and does not depend on the modification time of a copy,
// which a fetch that gave a version that was already there never changed and another
// process can.
type latest struct {
	File    string    `json:"file"`
	Version string    `json:"version"`
	At      time.Time `json:"at"`
}

func latestPath(dir, digest string) string { return filepath.Join(dir, "latest-"+digest+".json") }

func writeLatest(dir, digest string, l latest) error {
	b, err := json.Marshal(l)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".latest-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, werr := f.Write(append(b, '\n'))
	_ = f.Chmod(0o644)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		_ = os.Remove(tmp)
		return werr
	}
	return os.Rename(tmp, latestPath(dir, digest))
}

func readLatest(dir, digest string) (latest, bool) {
	b, err := os.ReadFile(latestPath(dir, digest))
	if err != nil {
		return latest{}, false
	}
	var l latest
	if json.Unmarshal(b, &l) != nil || !ValidFileName(l.File) || !strings.HasPrefix(l.File, "lists-"+digest+"-") {
		return latest{}, false
	}
	return l, true
}

// Refresh fetches the lists and keeps them in dir, as a file named by FileName, and records
// that file as the copy of the latest good fetch. A file that is already there with that name
// is read and checked first, and is written again if it does not verify: a damaged copy with the
// right name is never left to fail every launch. It does not look at an earlier copy: the caller
// decides what a failure means.
func (f *Fetcher) Refresh(ctx context.Context, sources []string, dir string) (*Result, error) {
	l, err := f.FetchAll(ctx, sources)
	if err != nil {
		return nil, err
	}
	name := FileName(sources, l.Version)
	path := filepath.Join(dir, name)
	if v, verr := VerifyFile(path); verr != nil || v != l.Version {
		if err := WriteFile(path, l); err != nil {
			return nil, fmt.Errorf("keeping a copy of the lists: %w", err)
		}
	}
	digest := SourcesDigest(sources)
	if err := writeLatest(dir, digest, latest{File: name, Version: l.Version, At: f.now().UTC()}); err != nil {
		return nil, fmt.Errorf("keeping a copy of the lists: %w", err)
	}
	prune(dir, digest, name)
	return &Result{Lists: l, File: name}, nil
}

// Resolve is the launch's step: fetch the lists and keep a copy; when the fetch fails,
// use the last good copy of these lists, and say so. With no copy it is an error, and
// the launch must stop: a list that cannot be read is not one that has nothing on it.
func (f *Fetcher) Resolve(ctx context.Context, sources []string, dir string) (*Result, error) {
	r, err := f.Refresh(ctx, sources, dir)
	if err == nil {
		return r, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	name, l, at := LastGood(dir, sources)
	if l == nil {
		return nil, fmt.Errorf("%w. There is no earlier copy of these lists to use, so the launch stops: a list that cannot be read is not one with nothing on it", err)
	}
	return &Result{Lists: l, File: name, Stale: true,
		Warning: fmt.Sprintf("%v. The last good copy is used instead (version %s, from %s)", err, l.Version, at.UTC().Format("2006-01-02 15:04 UTC"))}, nil
}

type cacheFile struct {
	name string
	mod  time.Time
}

// copies are the files in dir that hold lists of these sources, newest first by modification
// time. It is the order for when there is no record of the latest.
func copies(dir, digest string) []cacheFile {
	matches, _ := filepath.Glob(filepath.Join(dir, "lists-"+digest+"-*.json"))
	var out []cacheFile
	for _, m := range matches {
		name := filepath.Base(m)
		if !ValidFileName(name) {
			continue
		}
		if fi, err := os.Stat(m); err == nil && fi.Mode().IsRegular() {
			out = append(out, cacheFile{name, fi.ModTime()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].mod.After(out[j].mod) })
	return out
}

// LastGood returns the copy of the latest good fetch of these sources, and when it was made. That is the
// file that the record names, when it reads and verifies, and else the newest copy by
// modification time that does (a record that was lost or a copy that was damaged). nil Lists
// means there is none.
func LastGood(dir string, sources []string) (string, *Lists, time.Time) {
	digest := SourcesDigest(sources)
	if rec, ok := readLatest(dir, digest); ok {
		if l, err := ReadFile(filepath.Join(dir, rec.File)); err == nil && l.Version == rec.Version {
			return rec.File, l, rec.At
		}
	}
	for _, c := range copies(dir, digest) {
		if l, err := ReadFile(filepath.Join(dir, c.name)); err == nil {
			return c.name, l, c.mod
		}
	}
	return "", nil, time.Time{}
}

// keepCopies is how many copies of one set of lists stay in the cache. A copy that
// is younger than pruneGrace is never removed: a launch may have just written it and not
// yet told its sidecars. The copy that the record names is never removed.
const (
	keepCopies = 3
	pruneGrace = 10 * time.Minute
)

func prune(dir, digest, keep string) {
	protect := map[string]bool{keep: true}
	if rec, ok := readLatest(dir, digest); ok {
		protect[rec.File] = true
	}
	cs := copies(dir, digest)
	for i, c := range cs {
		if i < keepCopies || protect[c.name] || time.Since(c.mod) < pruneGrace {
			continue
		}
		_ = os.Remove(filepath.Join(dir, c.name))
	}
}
