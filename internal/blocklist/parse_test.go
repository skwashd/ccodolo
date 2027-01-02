package blocklist

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestParseEachFormat(t *testing.T) {
	for name, tc := range map[string]struct {
		in     string
		format Format
		hosts  []string
		urls   []string
	}{
		"hosts file": {
			in: "# Title\n\n127.0.0.1 localhost\n127.0.0.1\tlocalhost.localdomain\n::1 ip6-localhost ip6-loopback\n0.0.0.0 0.0.0.0\n" +
				"0.0.0.0 Bad.Example.com\n0.0.0.0 a.example.net b.example.net # two on a line\n:: v6.example.org.\r\n",
			format: FormatHosts,
			hosts:  []string{"bad.example.com", "a.example.net", "b.example.net", "v6.example.org"},
		},
		"domains": {
			in:     "\ufeff# a comment\nEvil.Example.com\n  spaced.example.org  \n*.wild.example.net\n! no, that is not a comment\n"[:len("\ufeff# a comment\nEvil.Example.com\n  spaced.example.org  \n*.wild.example.net\n")],
			format: FormatDomains,
			hosts:  []string{"evil.example.com", "spaced.example.org", "wild.example.net"},
		},
		"urls": {
			in: "# header\nhttps://Host.Example.com/a/b.exe\nhttp://host.example.com:8080/x?y=1#frag\nexample.org/repo.sh\n" +
				"https://github.com/acme/bad\ngithub.com/acme/bad2.git\n",
			format: FormatURLs,
			urls:   []string{"host.example.com/a/b.exe", "host.example.com:8080/x?y=1", "example.org/repo.sh", "github.com/acme/bad", "github.com/acme/bad2.git"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			e, err := Parse(strings.NewReader(tc.in))
			if err != nil {
				t.Fatal(err)
			}
			if e.Format != tc.format || !slices.Equal(e.Hosts, tc.hosts) || !slices.Equal(e.URLs, tc.urls) {
				t.Errorf("got %s %q %q", e.Format, e.Hosts, e.URLs)
			}
		})
	}
}

// A list that is not understood is refused with a line number and a fixed
// reason, and never with the line.
func TestParseRefusesWhatItDoesNotUnderstand(t *testing.T) {
	secret := "SECRET-TEXT-IN-A-LINE"
	for name, in := range map[string]string{
		"a page of HTML":                  "<!DOCTYPE html>\n<html><body>" + secret + "</body></html>\n",
		"one bad line in a hosts file":    "0.0.0.0 a.example.com\n10.0.0.1 " + secret + ".example.com\n",
		"a hosts line in a domain list":   "a.example.com\n0.0.0.0 b.example.com\n",
		"a domain in a URL list":          "https://a.example.com/x\nb.example.com\n",
		"a name with no dot":              "com\n",
		"an address as a domain":          "192.0.2.7\n",
		"a short address as a domain":     "10.1\n",
		"a hex address as a domain":       "0x7f.1\n",
		"an ftp URL":                      "ftp://a.example.com/x\n",
		"a user name in a URL":            "https://user:" + secret + "@a.example.com/x\n",
		"an address in brackets":          "https://[::1]/x\n",
		"a port that is not one":          "https://a.example.com:99999/x\n",
		"a name that is not ASCII":        "bücher.example.com\n",
		"a control byte":                  "a.example.com\x01\n",
		"a space in a domain list":        "a.example.com b.example.com\n",
		"an adblock rule":                 "||a.example.com^\n",
		"an empty label":                  "a..example.com\n",
		"a label over 63 bytes":           strings.Repeat("a", 64) + ".example.com\n",
		"no entries, only comments":       "# nothing here\n\n",
		"nothing at all":                  "",
		"only the names of the machine":   "127.0.0.1 localhost\n::1 ip6-localhost\n",
		"a line that is too long":         "https://a.example.com/" + strings.Repeat("x", MaxLine) + "\n",
		"a URL with a bad host":           "https://a_b.example.com:80:90/x\n",
		"a URL whose host has a slash":    "https:///x\n",
		"an address that is not a block":  "8.8.8.8 a.example.com\n",
		"a URL entry after a hosts entry": "0.0.0.0 a.example.com\nhttps://a.example.com/x\n",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Parse(strings.NewReader(in))
			var pe *ParseError
			if !errors.As(err, &pe) {
				t.Fatalf("err = %v, want a *ParseError", err)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "example.com") {
				t.Errorf("the error repeats the list: %v", err)
			}
		})
	}
}

func TestParseErrorNamesTheLine(t *testing.T) {
	_, err := Parse(strings.NewReader("a.example.com\nb.example.com\n<html>\n"))
	var pe *ParseError
	if !errors.As(err, &pe) || pe.Line != 3 {
		t.Fatalf("err = %v", err)
	}
}

// The limit is on what is read. A reader that never ends is stopped at the limit, and
// not after it has been held.
func TestParseStopsAtTheLimitWhileReading(t *testing.T) {
	r := &endless{}
	_, err := Parse(r)
	if !errors.Is(err, ErrTooBig) {
		t.Fatalf("err = %v, want ErrTooBig", err)
	}
	if r.read > MaxBytes+(1<<20) {
		t.Errorf("read %d bytes, which is more than the limit by a good margin", r.read)
	}
}

type endless struct{ read int64 }

func (e *endless) Read(p []byte) (int, error) {
	line := []byte("# " + strings.Repeat("c", 100) + "\n")
	for i := range p {
		p[i] = line[(int(e.read)+i)%len(line)]
	}
	n := len(p)
	e.read += int64(n)
	return n, nil
}

func TestParseOneBytePastTheLimit(t *testing.T) {
	// A list of exactly MaxBytes is fine, and one more byte is too big.
	line := "# " + strings.Repeat("c", 100) + "\n"
	body := "a.example.com\n" + strings.Repeat(line, (MaxBytes-14)/len(line))
	pad := MaxBytes - len(body)
	body += "#" + strings.Repeat("x", pad-2) + "\n"
	if len(body) != MaxBytes {
		t.Fatalf("test list is %d bytes", len(body))
	}
	if _, err := Parse(strings.NewReader(body)); err != nil {
		t.Fatalf("a list of exactly the limit: %v", err)
	}
	if _, err := Parse(strings.NewReader(body + "b")); !errors.Is(err, ErrTooBig) {
		t.Fatalf("one byte over: %v", err)
	}
}

// A list is read from the network, so nothing in it may panic the parser, and what it
// accepts has to be in the form that the rest of the code compares.
func FuzzParse(f *testing.F) {
	for _, s := range []string{"a.example.com\n", "0.0.0.0 a.example.com\n", "https://a.example.com/x?y=%41#z\n", "\ufeff# c\n*.a.example.com\r\n", "::1 localhost\n", "a b c\n", "%%%\n", "example.com/redirect?u=http://evil.test/x\n", "a.test?u=ftp://b.test/\n", "a.test#x://y\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		e, err := Parse(strings.NewReader(in))
		if err != nil {
			return
		}
		for _, h := range e.Hosts {
			if n, err := NormalizeHost(h); err != nil || n != h {
				t.Fatalf("host %q was accepted and is not normalised", h)
			}
		}
		for _, u := range e.URLs {
			if k, err := Key(true, u); err != nil || k != u {
				t.Fatalf("URL key %q was accepted and is not stable: %q, %v", u, k, err)
			}
		}
	})
}

// A real hosts file gives the machine's own names an address that is not one of the four that
// block. They are skipped, and an address with any other name is a line that fits no format.
func TestParseMachineLines(t *testing.T) {
	ok := "127.0.0.1 localhost\n255.255.255.255 broadcasthost\n::1 localhost\nfe80::1%lo0 localhost\nff00::0 ip6-localnet\nff02::3 ip6-allhosts\n0.0.0.0 bad.example.com\n"
	e, err := Parse(strings.NewReader(ok))
	if err != nil || !slices.Equal(e.Hosts, []string{"bad.example.com"}) {
		t.Fatalf("%v %v", e.Hosts, err)
	}
	for _, bad := range []string{"255.255.255.255 evil.example.com\n", "10.0.0.1 localhost evil.example.com\n", "fe80::1%lo0 evil.example.com\n"} {
		if _, err := Parse(strings.NewReader("0.0.0.0 a.example.com\n" + bad)); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// "://" in a path or a query is text. A list with such a line is a good list.
func TestParseTakesSchemeMarkersInPathsAndQueries(t *testing.T) {
	e, err := Parse(strings.NewReader("example.com/redirect?u=http://evil.test/x\nother.test?u=ftp://x.test/y#http://z\nhttps://a.test/p/https://b.test/q\n"))
	want := []string{"example.com/redirect?u=http://evil.test/x", "other.test/?u=ftp://x.test/y", "a.test/p/https://b.test/q"}
	if err != nil || !slices.Equal(e.URLs, want) {
		t.Fatalf("%q, %v", e.URLs, err)
	}
	// A scheme that is not http or https, before the host, is still refused.
	if _, err := Parse(strings.NewReader("ftp://a.test/x\n")); err == nil {
		t.Error("ftp was accepted")
	}
}
