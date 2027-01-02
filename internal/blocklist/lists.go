package blocklist

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// FileVersion is the version of the file format that WriteFile writes.
const FileVersion = 1

// Lists is the parsed copy of every list of a launch: what the host sends to each
// sidecar. Hosts and URLs are normalised, sorted and unique, and Version is a digest of
// them, so two sidecars that hold the same Version hold the same copy.
type Lists struct {
	// Version is the first 16 hex digits of a SHA-256 of the hosts and the URLs, in order.
	// It is the same for the same lists, whatever order they were named in.
	Version string   `json:"version"`
	Hosts   []string `json:"hosts"`
	URLs    []string `json:"urls"`
}

// Compile joins the entries of the lists, sorts and deduplicates them, and
// gives the result its version. It refuses more than MaxEntries. It copies: the
// fetch does not use it, because it joins as it parses and compiles in place.
func Compile(parts ...Entries) (*Lists, error) {
	var e Entries
	for _, p := range parts {
		e.Hosts = append(e.Hosts, p.Hosts...)
		e.URLs = append(e.URLs, p.URLs...)
	}
	return compileOwned(&e)
}

// compileOwned sorts and deduplicates in place, and takes the slices of e: it holds one copy of
// the entries and not two.
func compileOwned(e *Entries) (*Lists, error) {
	if len(e.Hosts)+len(e.URLs) > MaxEntries {
		return nil, tooMany()
	}
	l := &Lists{Hosts: sortedUnique(e.Hosts), URLs: sortedUnique(e.URLs)}
	e.Hosts, e.URLs = nil, nil
	if len(l.Hosts)+len(l.URLs) > MaxEntries {
		return nil, tooMany()
	}
	l.Version = l.digest()
	return l, nil
}

func tooMany() error {
	return fmt.Errorf("the lists hold more than %d entries together", MaxEntries)
}

func sortedUnique(s []string) []string {
	if len(s) == 0 {
		return []string{}
	}
	sort.Strings(s)
	return slices.Compact(s)
}

// digester computes the version as entries go by, so a file can be checked without holding
// it. The hosts come first and then the urls, each followed by a line feed, with a marker
// between them and the two counts at the end, so that an entry cannot be moved from one to
// the other.
type digester struct {
	h      hash.Hash
	hosts  int
	urls   int
	inURLs bool
}

func newDigester() *digester {
	d := &digester{h: sha256.New()}
	_, _ = fmt.Fprintf(d.h, "ccodolo blocklists %d\n", FileVersion)
	return d
}

func (d *digester) host(s string) {
	_, _ = io.WriteString(d.h, s)
	_, _ = d.h.Write([]byte{'\n'})
	d.hosts++
}

func (d *digester) url(s string) {
	if !d.inURLs {
		d.startURLs()
	}
	_, _ = io.WriteString(d.h, s)
	_, _ = d.h.Write([]byte{'\n'})
	d.urls++
}

func (d *digester) startURLs() {
	if !d.inURLs {
		_, _ = io.WriteString(d.h, "--urls--\n")
		d.inURLs = true
	}
}

func (d *digester) sum() string {
	d.startURLs()
	_, _ = fmt.Fprintf(d.h, "end %d %d\n", d.hosts, d.urls)
	return hex.EncodeToString(d.h.Sum(nil))[:16]
}

// digest is the version of the lists as they are.
func (l *Lists) digest() string {
	d := newDigester()
	for _, s := range l.Hosts {
		d.host(s)
	}
	d.startURLs()
	for _, s := range l.URLs {
		d.url(s)
	}
	return d.sum()
}

// Entries is how many hosts and URLs the lists hold.
func (l *Lists) Entries() int { return len(l.Hosts) + len(l.URLs) }

// Verify checks the lists: the version has to be the digest, and every host has to be in
// the form that Parse makes. A file that was changed, or one that a newer ccodolo wrote, does
// not pass.
func (l *Lists) Verify() error {
	if l.Version == "" || l.Version != l.digest() {
		return errors.New("the version of the lists is not the digest of what they hold")
	}
	if l.Entries() > MaxEntries {
		return tooMany()
	}
	for _, h := range l.Hosts {
		if n, err := NormalizeHost(h); err != nil || n != h {
			return errors.New("the lists hold a host that is not normalised")
		}
	}
	return nil
}

// WriteFile writes the lists to path as JSON, by writing a file next to it and renaming
// it, so a reader sees the old file or the new one and never half of one. The
// file is 0644: the sidecars run as another user.
func WriteFile(path string, l *Lists) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".lists-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(f, 256<<10)
	enc := json.NewEncoder(bw)
	enc.SetEscapeHTML(false)
	if err = enc.Encode(struct {
		Format int `json:"format"`
		*Lists
	}{FileVersion, l}); err != nil {
		return err
	}
	if err = bw.Flush(); err != nil {
		return err
	}
	// A file system with no modes (Windows) refuses this, and keeps its default.
	_ = f.Chmod(0o644)
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// maxFileBytes is the largest file that a file of the most entries can make, and no more.
const maxFileBytes = 512 << 20

var errNotThisForm = errors.New("the copy of the lists is not a file of this form")

// scanFile streams a file that WriteFile wrote, one entry at a time, and calls onHost and
// onURL (either may be nil) with each. It computes the digest as it goes and returns the version
// only when the file says that version and it is the digest of what was read: nothing is held,
// so a caller keeps only what it wants. The keys must come in the order that WriteFile writes
// them. The error never holds what the file says.
func scanFile(path string, onHost, onURL func(string) error) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(bufio.NewReaderSize(io.LimitReader(f, maxFileBytes), 256<<10))
	delim := func(want json.Delim) error {
		if t, err := dec.Token(); err != nil || t != want {
			return errNotThisForm
		}
		return nil
	}
	key := func(want string) error {
		if t, err := dec.Token(); err != nil || t != want {
			return errNotThisForm
		}
		return nil
	}
	if err := delim('{'); err != nil {
		return "", err
	}
	if err := key("format"); err != nil {
		return "", err
	}
	var format int
	if err := dec.Decode(&format); err != nil {
		return "", errNotThisForm
	}
	if format != FileVersion {
		return "", fmt.Errorf("the copy of the lists is of format %d, and this program reads %d", format, FileVersion)
	}
	if err := key("version"); err != nil {
		return "", err
	}
	var version string
	if err := dec.Decode(&version); err != nil {
		return "", errNotThisForm
	}
	d := newDigester()
	total := 0
	array := func(name string, each func(string) error) error {
		if err := key(name); err != nil {
			return err
		}
		if err := delim('['); err != nil {
			return err
		}
		for dec.More() {
			var s string
			if err := dec.Decode(&s); err != nil {
				return errNotThisForm
			}
			if total++; total > MaxEntries {
				return tooMany()
			}
			if err := each(s); err != nil {
				return err
			}
		}
		return delim(']')
	}
	if err := array("hosts", func(s string) error {
		if n, err := NormalizeHost(s); err != nil || n != s {
			return errors.New("the lists hold a host that is not normalised")
		}
		d.host(s)
		if onHost != nil {
			return onHost(s)
		}
		return nil
	}); err != nil {
		return "", err
	}
	d.startURLs()
	if err := array("urls", func(s string) error {
		d.url(s)
		if onURL != nil {
			return onURL(s)
		}
		return nil
	}); err != nil {
		return "", err
	}
	if err := delim('}'); err != nil {
		return "", err
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", errNotThisForm
	}
	if version == "" || version != d.sum() {
		return "", errors.New("the version of the lists is not the digest of what they hold")
	}
	return version, nil
}

// ReadFile reads a file that WriteFile wrote, and verifies it. The error never holds what the
// file says.
func ReadFile(path string) (*Lists, error) {
	l := &Lists{Hosts: []string{}, URLs: []string{}}
	v, err := scanFile(path,
		func(s string) error { l.Hosts = append(l.Hosts, s); return nil },
		func(s string) error { l.URLs = append(l.URLs, s); return nil })
	if err != nil {
		return nil, err
	}
	l.Version = v
	return l, nil
}

// VerifyFile reads a file and checks it, holding none of it, and returns its version.
func VerifyFile(path string) (string, error) { return scanFile(path, nil, nil) }

// FileName is the name of the file that holds lists with this version, for the
// lists of these sources. Its stem is the digest of the sources, so a copy of
// other lists is never taken for this launch's, and its end is the version, so a
// file is never replaced by one with other content.
func FileName(sources []string, version string) string {
	return "lists-" + SourcesDigest(sources) + "-" + version + ".json"
}

// SourcesDigest is a digest of the sources, in the form of a name. The order does not matter.
func SourcesDigest(sources []string) string {
	s := slices.Clone(sources)
	sort.Strings(s)
	h := sha256.Sum256([]byte(strings.Join(slices.Compact(s), "\n")))
	return hex.EncodeToString(h[:])[:12]
}

// ValidFileName reports whether name is a name that FileName makes, with no
// path in it. The sidecars refuse any other name, so a load document cannot
// make them read a file elsewhere.
func ValidFileName(name string) bool {
	rest, ok := strings.CutPrefix(name, "lists-")
	rest, ok2 := strings.CutSuffix(rest, ".json")
	if !ok || !ok2 || len(rest) != 12+1+16 || rest[12] != '-' {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if i == 12 {
			continue
		}
		if c := rest[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// Ref is what a load document says about the lists: which file in the cache
// directory holds the copy, the version it must have, and the sources it came
// from. The sidecars read the file, and refuse the load when it is not there or
// is not that version. The proxy fetches the Sources again every day.
type Ref struct {
	File    string   `json:"file"`
	Version string   `json:"version"`
	Sources []string `json:"sources,omitempty"`
}

// check validates the reference itself and returns the path of the file.
func (r *Ref) check(dir string) (string, error) {
	if r == nil {
		return "", errors.New("no lists were named")
	}
	if !ValidFileName(r.File) {
		return "", errors.New("the lists file is not named as ccodolo names it")
	}
	if dir == "" {
		return "", errors.New("this sidecar has no directory for the lists")
	}
	if len(r.Sources) > MaxSources {
		return "", errors.New("too many sources of lists")
	}
	for _, s := range r.Sources {
		if _, err := ParseSource(s); err != nil {
			return "", errors.New("a source of the lists is not valid")
		}
	}
	return filepath.Join(dir, r.File), nil
}

// Load reads the copy that ref names from dir, and checks it against the ref. The
// error never holds what the file says. It holds the whole copy as slices: a sidecar uses
// LoadSet or LoadRepositories instead, which keep less.
func (r *Ref) Load(dir string) (*Lists, error) {
	path, err := r.check(dir)
	if err != nil {
		return nil, err
	}
	l, err := ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the lists could not be read: %w", err)
	}
	if l.Version != r.Version {
		return nil, errors.New("the copy of the lists is not the version that the launch sent")
	}
	return l, nil
}

// LoadSet streams the copy into a Set, holding no list of its entries on the way. The whole file
// is verified against its version, which has to be the one that the ref names.
func (r *Ref) LoadSet(dir string, gitHosts []string) (*Set, error) {
	return r.loadSet(dir, gitHosts, false)
}

// LoadRepositories is LoadSet for the git gateway, which uses only the repositories: it streams
// the copy, checks all of it, and keeps only the entries on a forge or on one of gitHosts. The
// version is that of the whole copy, so the gateway and the proxy log the same one. Memory
// does not grow with the hosts and the other URLs.
func (r *Ref) LoadRepositories(dir string, gitHosts []string) (*Set, error) {
	return r.loadSet(dir, gitHosts, true)
}

func (r *Ref) loadSet(dir string, gitHosts []string, reposOnly bool) (*Set, error) {
	path, err := r.check(dir)
	if err != nil {
		return nil, err
	}
	// The version is in the file before the entries, and the maps are sized from nothing: a
	// map that grows is a little larger than one that was sized, and a size would need a second
	// pass over the file.
	b := newSetBuilder(r.Version, gitHosts, 0, 0, reposOnly)
	v, err := scanFile(path,
		func(s string) error { b.host(s); return nil },
		func(s string) error { b.url(s); return nil })
	if err != nil {
		return nil, fmt.Errorf("the lists could not be read: %w", err)
	}
	if v != r.Version {
		return nil, errors.New("the copy of the lists is not the version that the launch sent")
	}
	return b.s, nil
}
