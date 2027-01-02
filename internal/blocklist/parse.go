// Package blocklist reads lists of bad sites and repositories, fetches them,
// keeps the last good copy, and answers whether a host, a URL or a repository is
// on them. It imports only the standard library and gitrules, so the proxy
// sidecar, the git gateway and the host side share it without sharing
// anything else.
//
// The rules for what a list may hold are strict on purpose. A list that is
// not understood stops the launch, because a list that is read half, or read
// as something else, is a limit that is not there.
package blocklist

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
)

// Format is what a list is: found from its content, never from its name or its
// content type.
type Format string

// The three formats. A list has one: the format of its first line of data.
const (
	// FormatHosts is a hosts file: "0.0.0.0 example.com" or "127.0.0.1 example.com".
	FormatHosts Format = "hosts"
	// FormatDomains is one domain a line.
	FormatDomains Format = "domains"
	// FormatURLs is one URL a line.
	FormatURLs Format = "urls"
)

// Limits.
const (
	// MaxBytes is the most that one list may be, as it is read: 50 MiB. The
	// reader stops at the limit, so a list that is larger is never held.
	MaxBytes = 50 << 20
	// MaxLine is the longest line of a list, in bytes. A longer one makes the
	// list invalid: it is not a domain, a host or any URL that is listed.
	MaxLine = 8192
	// MaxEntries is how many entries, hosts and URLs together, the lists of
	// one launch may have after they are joined.
	MaxEntries = 1_000_000
	// MaxSources is how many lists blocklists may name.
	MaxSources = 16
)

// Entries is what one list holds, normalised: Hosts are lower case names with no
// trailing dot, and URLs are keys (see NormalizeURL). Nothing is sorted or
// deduplicated yet: Compile does that.
type Entries struct {
	Format Format
	Hosts  []string
	URLs   []string
}

// ParseError says why a list was refused. It holds a line number and a fixed
// reason, never the line: a list can be a page of HTML or anything, and what it
// says is not repeated.
type ParseError struct {
	// Line is the line number, from 1, or 0 for the whole list.
	Line   int
	Reason string
}

func (e *ParseError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("line %d: %s", e.Line, e.Reason)
	}
	return e.Reason
}

// ErrTooBig is returned when a list is larger than MaxBytes.
var ErrTooBig = &ParseError{Reason: fmt.Sprintf("it is larger than %d MiB", MaxBytes>>20)}

// capReader returns ErrTooBig as soon as more than n bytes have been read, so
// a list is never held past the limit.
type capReader struct {
	r io.Reader
	n int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.n < 0 {
		return 0, ErrTooBig
	}
	if int64(len(p)) > c.n+1 {
		p = p[:c.n+1]
	}
	n, err := c.r.Read(p)
	c.n -= int64(n)
	if c.n < 0 {
		return n, ErrTooBig
	}
	return n, err
}

// hostsAddresses are the addresses a hosts file puts before a name, to block it.
// Any other address is a line that fits no format.
var hostsAddresses = map[string]bool{"0.0.0.0": true, "127.0.0.1": true, "::": true, "::1": true}

// localNames are the names that every hosts file lists for the machine itself.
// They are skipped, so a hosts file is read as it is shipped.
var localNames = map[string]bool{
	"localhost": true, "localhost.localdomain": true, "local": true, "broadcasthost": true,
	"ip6-localhost": true, "ip6-loopback": true, "ip6-localnet": true, "ip6-mcastprefix": true,
	"ip6-allnodes": true, "ip6-allrouters": true, "ip6-allhosts": true, "0.0.0.0": true,
}

// Parse reads one list from r, and returns what it holds. The format is the
// kind of its first line of data, and every later line must be the same
// kind. The rules, in full:
//
//   - A line is trimmed. A blank line and a line that starts with "#" are
//     skipped, and so is a "#" after a space or a tab, to the end of the line.
//     A byte order mark at the start is ignored.
//   - A line with one word that has "://" in it, or a "/" after a host, is a
//     URL. A scheme must be http or https, and a line with none is read as https.
//     A user name, a password and an address in [brackets] are refused.
//   - A line with one word and no "/" is a domain. It needs a dot, because
//     a name with none, such as "com", would block everything below it, and it
//     may not be an IP address. "*.example.com" is read as "example.com".
//   - A line with an address that is 0.0.0.0, 127.0.0.1, :: or ::1 and then
//     one or more names is a hosts line. The names of the machine itself
//     (localhost, broadcasthost, ip6-loopback) are skipped.
//   - Anything else, a line over MaxLine bytes, a byte that is not ASCII, and a
//     line of another format than the first, makes the list invalid. There
//     is no tolerance for a bad line: a list with one is probably not the list
//     that was meant, such as a page of HTML. A list with no entries is invalid.
//
// The error is a *ParseError, or the error of r.
func Parse(r io.Reader) (Entries, error) {
	var out Entries
	if err := parseInto(r, &out, MaxEntries); err != nil {
		return Entries{}, err
	}
	return out, nil
}

// parseInto is Parse that adds to out, so the lists of one launch are held once, as they are
// read, and not once for each list and again when they are joined. It stops with an error when
// out holds more than max entries, and the rest of the list that went over is not read.
func parseInto(r io.Reader, out *Entries, max int) error {
	before := len(out.Hosts) + len(out.URLs)
	sc := bufio.NewScanner(&capReader{r: r, n: MaxBytes})
	sc.Buffer(make([]byte, 0, 64<<10), MaxLine+2)
	var kind Format
	line := 0
	for sc.Scan() {
		line++
		text := sc.Text()
		if line == 1 {
			text = strings.TrimPrefix(text, "\ufeff")
		}
		if err := parseLine(text, &kind, out); err != nil {
			// The last line that the scanner hands over when the reader fails may be
			// cut short. The reader's error is the reason then.
			if errors.Is(sc.Err(), ErrTooBig) {
				return ErrTooBig
			}
			return &ParseError{Line: line, Reason: err.Error()}
		}
		if len(out.Hosts)+len(out.URLs) > max {
			return &ParseError{Line: line, Reason: fmt.Sprintf("the lists hold more than %d entries together", MaxEntries)}
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return &ParseError{Line: line + 1, Reason: fmt.Sprintf("a line is longer than %d bytes", MaxLine)}
		}
		if errors.Is(err, ErrTooBig) {
			return ErrTooBig
		}
		return err
	}
	if len(out.Hosts)+len(out.URLs) == before {
		return &ParseError{Reason: "it has no entries"}
	}
	out.Format = kind
	return nil
}

func parseLine(text string, kind *Format, out *Entries) error {
	if len(text) > MaxLine {
		return fmt.Errorf("a line is longer than %d bytes", MaxLine)
	}
	for i := 0; i < len(text); i++ {
		if c := text[i]; (c < 0x20 && c != '\t' && c != '\r') || c >= 0x7f {
			return errors.New("a byte that is not printable ASCII")
		}
	}
	fields := strings.Fields(text)
	for i, f := range fields {
		// A "#" that starts a word is a comment. One inside a word is not: it
		// is the fragment of a URL.
		if strings.HasPrefix(f, "#") {
			fields = fields[:i]
			break
		}
	}
	if len(fields) == 0 {
		return nil
	}
	var got Format
	switch {
	case len(fields) == 1 && (strings.Contains(fields[0], "://") || strings.Contains(fields[0], "/")):
		got = FormatURLs
	case len(fields) == 1:
		got = FormatDomains
	case hostsAddresses[fields[0]] || machineLine(fields):
		got = FormatHosts
	default:
		return errors.New("it fits no format: a hosts file, a domain a line or a URL a line")
	}
	if *kind == "" {
		*kind = got
	} else if *kind != got {
		return fmt.Errorf("it is a %s list, and this line is %s", *kind, article(got))
	}
	switch got {
	case FormatURLs:
		key, err := NormalizeURL(fields[0])
		if err != nil {
			return err
		}
		out.URLs = append(out.URLs, key)
	case FormatDomains:
		d := strings.TrimPrefix(fields[0], "*.")
		h, err := normalizeListedHost(d)
		if err != nil {
			return err
		}
		out.Hosts = append(out.Hosts, h)
	case FormatHosts:
		for _, name := range fields[1:] {
			n := strings.ToLower(strings.TrimSuffix(name, "."))
			if localNames[n] {
				continue
			}
			h, err := normalizeListedHost(name)
			if err != nil {
				return err
			}
			out.Hosts = append(out.Hosts, h)
		}
	}
	return nil
}

// machineLine reports whether a line is one that a hosts file has for the machine itself, with
// an address that is not one of the four that block: "255.255.255.255 broadcasthost",
// "fe80::1%lo0 localhost", "ff00::0 ip6-localnet". Each name has to be a name of the machine.
// Any other address with a name that is not one is a line that fits no format.
func machineLine(fields []string) bool {
	if _, err := netip.ParseAddr(fields[0]); err != nil {
		return false
	}
	for _, n := range fields[1:] {
		if !localNames[strings.ToLower(strings.TrimSuffix(n, "."))] {
			return false
		}
	}
	return true
}

func article(f Format) string {
	switch f {
	case FormatURLs:
		return "a URL"
	case FormatDomains:
		return "a domain"
	}
	return "a hosts line"
}

// normalizeListedHost is NormalizeHost for a domain that a list names: it also
// needs a dot, and it is not an address.
func normalizeListedHost(s string) (string, error) {
	h, err := NormalizeHost(s)
	if err != nil {
		return "", err
	}
	if !strings.Contains(h, ".") {
		return "", errors.New("a name with no dot, which would cover a whole top level domain")
	}
	if looksLikeAddress(h) {
		return "", errors.New("an IP address where a domain should be")
	}
	return h, nil
}

func looksLikeAddress(h string) bool {
	if _, err := netip.ParseAddr(h); err == nil {
		return true
	}
	// Digits and dots only is read as an address by some resolvers, 1.2.3 and 0x7f.1 included.
	last := h[strings.LastIndexByte(h, '.')+1:]
	if last == "" {
		return false
	}
	if _, err := strconv.ParseUint(last, 0, 64); err == nil {
		return true
	}
	return false
}

// NormalizeHost returns the form in which a host is compared: lower case, with no
// trailing dot. It refuses an empty name, a name over 253 bytes, an empty
// label, a label over 63 bytes, and any character but a letter, a digit, "-", "_"
// and ".". A name that is not ASCII must be written in its punycode form.
func NormalizeHost(s string) (string, error) {
	s = strings.TrimSuffix(s, ".")
	if s == "" || len(s) > 253 {
		return "", errors.New("a host name that is empty or too long")
	}
	b := []byte(s)
	labelLen := 0
	for i, c := range b {
		switch {
		case c >= 'A' && c <= 'Z':
			b[i] = c + 'a' - 'A'
			labelLen++
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
			labelLen++
		case c == '.':
			if labelLen == 0 {
				return "", errors.New("a host name with an empty label")
			}
			labelLen = 0
			continue
		default:
			return "", errors.New("a host name with a character that is not allowed")
		}
		if labelLen > 63 {
			return "", errors.New("a host name with a label over 63 bytes")
		}
	}
	if labelLen == 0 {
		return "", errors.New("a host name with an empty label")
	}
	return string(b), nil
}
