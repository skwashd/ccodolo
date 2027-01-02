package netpolicy

import (
	"strings"
	"testing"
)

func TestParseAllowAccepts(t *testing.T) {
	for in, want := range map[string]string{
		"docs.example.com":         "docs.example.com",
		"Docs.Example.COM":         "docs.example.com",
		"docs.example.com.":        "docs.example.com",
		"api.example.com:8443":     "api.example.com:8443",
		"*.example.com":            "*.example.com",
		"*.Example.com.":           "*.example.com",
		"*.example.com:8443":       "*.example.com:8443",
		"@github":                  "@github",
		"bücher.example":           "xn--bcher-kva.example",
		"BÜCHER.example:8443":      "xn--bcher-kva.example:8443",
		"xn--bcher-kva.example":    "xn--bcher-kva.example",
		"localhost":                "localhost",
		"a-b.example.com":          "a-b.example.com",
		"api.123.example.com":      "api.123.example.com",
		"*.eu.example.co.uk":       "*.eu.example.co.uk",
		"*.example.s3.amazon.test": "*.example.s3.amazon.test",
	} {
		e, err := ParseAllow(in)
		if err != nil {
			t.Errorf("ParseAllow(%q): %v", in, err)
			continue
		}
		if e.String() != want {
			t.Errorf("ParseAllow(%q) = %q, want %q", in, e.String(), want)
		}
	}
}

func TestParseAllowRefuses(t *testing.T) {
	for in, why := range map[string]string{
		"":                                      "empty",
		"*":                                     "every host",
		"*.com":                                 "public suffix",
		"*.co.uk":                               "public suffix",
		"*.github.io":                           "public suffix",
		"*.compute-1.amazonaws.com":             "customers of AWS",
		"*.execute-api.us-east-1.amazonaws.com": "customers of AWS",
		"*.elb.amazonaws.com":                   "customers of AWS",
		"*.cloudfront.net":                      "wildcard on",
		"*.intranet":                            "public suffix",
		"foo.*.example.com":                     "first part",
		"*example.com":                          "first part",
		"**.example.com":                        "first part",
		"https://example.com":                   "scheme",
		"example.com/path":                      "path",
		"example.com/":                          "path",
		"example.com?x":                         "query",
		"user@example.com":                      "user name",
		"10.0.0.5":                              "tcp",
		"10.0.0.5:443":                          "tcp",
		"127.1":                                 "tcp",
		"2130706433":                            "tcp",
		"0x7f.1":                                "tcp",
		"0x7f000001":                            "tcp",
		"host.123":                              "tcp",
		"[::1]":                                 "IPv6",
		"::1":                                   "IPv6",
		"[::1]:443":                             "IPv6",
		"example.com:0":                         "port",
		"example.com:99999":                     "port",
		"example.com:08080":                     "port",
		"example.com:+80":                       "port",
		"example.com:abc":                       "port",
		"example.com:":                          "port",
		":443":                                  "host name",
		"@nope":                                 "no such preset",
		"@":                                     "preset",
		"@github:443":                           "preset",
		"@*":                                    "preset",
		"@GitHub":                               "no such preset",
		"example .com":                          "space",
		"exa_mple.com":                          "valid host name",
		"-a.example.com":                        "valid host name",
		"a..example.com":                        "valid host name",
		"example.com..":                         "valid host name",
		strings.Repeat("a", 64) + ".com":        "valid host name",
	} {
		_, err := ParseAllow(in)
		if err == nil {
			t.Errorf("ParseAllow(%q) was accepted, want an error about %q", in, why)
			continue
		}
		if !strings.Contains(err.Error(), why) {
			t.Errorf("ParseAllow(%q) = %v, want it to mention %q", in, err, why)
		}
	}
}

func TestParseTCP(t *testing.T) {
	for in, want := range map[string]string{
		"db.example.com:5432":   "db.example.com:5432",
		"DB.Example.com.:5432":  "db.example.com:5432",
		"10.20.0.15:5432":       "10.20.0.15:5432",
		"10.20.0.15:443":        "10.20.0.15:443",
		"10.20.0.15:80":         "10.20.0.15:80",
		"192.168.1.1:3306":      "192.168.1.1:3306",
		"bücher.example:5432":   "xn--bcher-kva.example:5432",
		"db.example.com:443443": "",
	} {
		e, err := ParseTCP(in)
		if want == "" {
			if err == nil {
				t.Errorf("ParseTCP(%q) was accepted", in)
			}
			continue
		}
		if err != nil || e.String() != want {
			t.Errorf("ParseTCP(%q) = %q, %v, want %q", in, e, err, want)
		}
	}
	ip, _ := ParseTCP("10.20.0.15:5432")
	name, _ := ParseTCP("db.example.com:5432")
	if !ip.IP || name.IP {
		t.Errorf("IP flags: %v %v", ip, name)
	}
	for in, why := range map[string]string{
		"db.example.com":                  "needs a port",
		"db.example.com:22":               "git gateway",
		"10.0.0.5:22":                     "git gateway",
		"db.example.com:53":               "DNS",
		"10.0.0.5:53":                     "DNS",
		"db.example.com:443":              "allow inspects",
		"db.example.com:80":               "allow inspects",
		"127.0.0.1:5432":                  "loopback",
		"169.254.169.254:80":              "link local",
		"169.254.170.2:80":                "link local",
		"224.0.0.1:5000":                  "not one that a program",
		"0.0.0.0:5432":                    "not one that a program",
		"0.1.2.3:5432":                    "not one that a program",
		"255.255.255.255:5000":            "not one that a program",
		"168.63.129.16:80":                "metadata",
		"100.100.100.200:80":              "metadata",
		"192.0.0.192:80":                  "metadata",
		"[::1]:5432":                      "IPv6",
		"::1":                             "IPv6",
		"fd00::1:5432":                    "IPv6",
		"10.0.0.0/24:5432":                "path",
		"10.0.0.0/24":                     "path",
		"*.example.com:5432":              "wildcard",
		"@github:5432":                    "preset",
		"127.1:5432":                      "read as addresses",
		"2130706433:5432":                 "read as addresses",
		"0x7f.1:5432":                     "read as addresses",
		"010.0.0.5:5432":                  "read as addresses",
		"db.example.com:0":                "port",
		"https://db.example.com:5432":     "scheme",
		"db.example.com:5432/x":           "path",
		"user:pass@db.example.com:5432":   "user name",
		"db.example.com:65536":            "port",
		"db.example.com:-1":               "port",
		"db.example.com:5432:5432":        "IPv6",
		"db example.com:5432":             "space",
		"":                                "empty",
		strings.Repeat("a.", 130) + ":80": "too long",
	} {
		_, err := ParseTCP(in)
		if err == nil {
			t.Errorf("ParseTCP(%q) was accepted, want an error about %q", in, why)
			continue
		}
		if !strings.Contains(err.Error(), why) {
			t.Errorf("ParseTCP(%q) = %v, want it to mention %q", in, err, why)
		}
	}
}

func TestParseDenyTakesWhatAllowTakesAndIPv4(t *testing.T) {
	for _, in := range []string{"gist.github.com", "*.evil.example.com", "@github", "example.com:8443", "10.20.0.15", "10.20.0.15:5432"} {
		if _, err := ParseDeny(in); err != nil {
			t.Errorf("ParseDeny(%q): %v", in, err)
		}
	}
	for _, in := range []string{"*", "*.com", "::1", "127.1", "2130706433", "https://x.example.com", "10.0.0.0/8"} {
		if _, err := ParseDeny(in); err == nil {
			t.Errorf("ParseDeny(%q) was accepted", in)
		}
	}
	// allow still refuses an address.
	if _, err := ParseAllow("10.20.0.15"); err == nil {
		t.Error("allow accepted an IP address")
	}
}

func TestParseCredentialHost(t *testing.T) {
	if h, err := ParseCredentialHost("API.GitHub.com."); err != nil || h != "api.github.com" {
		t.Errorf("got %q, %v", h, err)
	}
	for _, in := range []string{"", "*.github.com", "@github", "github.com:443", "10.0.0.5", "127.1", "https://github.com", "github.com/x", "a@github.com"} {
		if _, err := ParseCredentialHost(in); err == nil {
			t.Errorf("ParseCredentialHost(%q) was accepted", in)
		}
	}
}

// An error never repeats an entry that could hold a secret: a pasted URL
// with a password, a token in a query, or a long value.
func TestErrorsNeverShowSecrets(t *testing.T) {
	for _, in := range []string{
		"https://user:s3cretpass@example.com/path",
		"s3cr3ttoken@example.com",
		"example.com/?token=s3cr3ttoken",
		"example.com#s3cr3ttoken",
		"s3cr3ttoken=abc.example.com",
		strings.Repeat("s3cr3ttoken", 20) + ".com",
	} {
		for name, parse := range map[string]func(string) error{
			"allow":      func(s string) error { _, err := ParseAllow(s); return err },
			"deny":       func(s string) error { _, err := ParseDeny(s); return err },
			"tcp":        func(s string) error { _, err := ParseTCP(s + ":5432"); return err },
			"credential": func(s string) error { _, err := ParseCredentialHost(s); return err },
		} {
			err := parse(in)
			if err == nil {
				t.Errorf("%s %q was accepted", name, in)
				continue
			}
			if strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("%s: the error shows part of the value: %v", name, err)
			}
		}
	}
}

func TestNormalizeHost(t *testing.T) {
	for in, want := range map[string]string{"Example.COM": "example.com", "example.com.": "example.com", "BÜCHER.de": "xn--bcher-kva.de"} {
		if got, err := NormalizeHost(in); err != nil || got != want {
			t.Errorf("NormalizeHost(%q) = %q, %v, want %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", ".", "a..b", "exa mple.com", "a_b.com"} {
		if _, err := NormalizeHost(in); err == nil {
			t.Errorf("NormalizeHost(%q) was accepted", in)
		}
	}
}

func TestAddressLike(t *testing.T) {
	for _, h := range []string{"10.0.0.5", "127.1", "2130706433", "0x7f.1", "0x7f000001", "017700000001", "0X7F.1", "host.123", "1", "::1", "10.1.2", "0.0.0.0.0", "0300.0250.0.1"} {
		if !AddressLike(h) {
			t.Errorf("%q should be address like", h)
		}
	}
	for _, h := range []string{"github.com", "a1.example.com", "123.example.com", "x0x.example.com", "localhost", "example.co1", "example.0x1", "api.0x.org", "0xacme.example.com", "host.123x", "1.2.3.4.5.com", "08.example.com", "0x.example.com"} {
		if AddressLike(h) {
			t.Errorf("%q should not be address like", h)
		}
	}
}

func TestPatternMatching(t *testing.T) {
	p := func(s string) Pattern {
		e, err := ParseAllow(s)
		if err != nil {
			t.Fatal(err)
		}
		return e.Pattern
	}
	type c struct {
		host string
		port int
		want bool
	}
	for pat, cases := range map[string][]c{
		"example.com":      {{"example.com", 443, true}, {"example.com", 80, true}, {"example.com", 8443, false}, {"www.example.com", 443, false}, {"badexample.com", 443, false}},
		"example.com:8443": {{"example.com", 8443, true}, {"example.com", 443, false}},
		"*.example.com":    {{"a.example.com", 443, true}, {"a.b.example.com", 443, true}, {"example.com", 443, false}, {"badexample.com", 443, false}, {"a.example.com", 22, false}},
	} {
		for _, k := range cases {
			if got := p(pat).Matches(k.host, k.port); got != k.want {
				t.Errorf("%s matches %s:%d = %v, want %v", pat, k.host, k.port, got, k.want)
			}
		}
	}
	// A deny with no port is for every port.
	d := p("example.com")
	if !d.MatchesDeny("example.com", 5432) || d.MatchesDeny("other.com", 5432) {
		t.Error("a deny with no port should match every port of its host")
	}
	if dp := p("example.com:8443"); !dp.MatchesDeny("example.com", 8443) || dp.MatchesDeny("example.com", 443) {
		t.Error("a deny with a port should match that port only")
	}
}

func TestCovers(t *testing.T) {
	p := func(host string, wildcard bool, port int) Pattern {
		return Pattern{Host: host, Wildcard: wildcard, Port: port}
	}
	for name, c := range map[string]struct {
		deny, x Pattern
		want    bool
	}{
		"same host":                 {p("a.com", false, 0), p("a.com", false, 0), true},
		"deny host covers port":     {p("a.com", false, 0), p("a.com", false, 5432), true},
		"deny port, x no port":      {p("a.com", false, 443), p("a.com", false, 0), false},
		"deny port, same port":      {p("a.com", false, 5432), p("a.com", false, 5432), true},
		"deny port, other port":     {p("a.com", false, 5432), p("a.com", false, 6000), false},
		"wildcard covers sub":       {p("a.com", true, 0), p("x.a.com", false, 0), true},
		"wildcard not apex":         {p("a.com", true, 0), p("a.com", false, 0), false},
		"wildcard covers wildcard":  {p("a.com", true, 0), p("a.com", true, 0), true},
		"wildcard covers deeper":    {p("a.com", true, 0), p("b.a.com", true, 0), true},
		"exact not wildcard":        {p("x.a.com", false, 0), p("a.com", true, 0), false},
		"other host":                {p("a.com", false, 0), p("b.com", false, 0), false},
		"suffix is not a subdomain": {p("a.com", true, 0), p("bada.com", false, 0), false},
	} {
		if got := c.deny.Covers(c.x); got != c.want {
			t.Errorf("%s: Covers = %v, want %v", name, got, c.want)
		}
	}
}

func TestPresetsHaveNoSharedHosting(t *testing.T) {
	for _, name := range PresetNames() {
		hosts := PresetHosts(name)
		if len(hosts) == 0 {
			t.Errorf("@%s is empty", name)
		}
		for i, h := range hosts {
			if n, err := NormalizeHost(h); err != nil || n != h {
				t.Errorf("@%s host %q is not in its normal form", name, h)
			}
			if i > 0 && hosts[i-1] >= h {
				t.Errorf("@%s hosts are not sorted and unique at %q", name, h)
			}
			if _, err := ParseAllow(h); err != nil {
				t.Errorf("@%s host %q is not a valid allow entry: %v", name, h, err)
			}
			for _, d := range SharedHosting() {
				if h == d || strings.HasSuffix(h, "."+d) {
					t.Errorf("@%s has %s, a shared hosting domain (%s)", name, h, d)
				}
			}
			if h == "gist.github.com" {
				t.Errorf("@%s has %s, which anyone can publish to", name, h)
			}
		}
	}
	for _, want := range []string{"github", "gitlab", "bitbucket", "npm", "pypi", "go", "crates", "debian"} {
		if len(PresetHosts(want)) == 0 {
			t.Errorf("preset @%s is missing", want)
		}
	}
}

// A wildcard on any shared hosting domain, or below one, is refused. amazonaws.com is the
// exception: see TestWildcardOnAWS.
func TestWildcardOnSharedHostingRefused(t *testing.T) {
	for _, d := range SharedHosting() {
		if d == "amazonaws.com" {
			continue
		}
		for _, in := range []string{"*." + d, "*.sub." + d} {
			if _, err := ParseAllow(in); err == nil {
				t.Errorf("%s was accepted", in)
			}
		}
		// The exact host is the user's choice.
		if _, err := ParseAllow("mybucket." + d); err != nil {
			t.Errorf("an exact host on %s was refused: %v", d, err)
		}
	}
}

func TestPresetsUnknownAndNames(t *testing.T) {
	if PresetHosts("nope") != nil {
		t.Error("an unknown preset should have no hosts")
	}
	hosts := PresetHosts("github")
	hosts[0] = "changed"
	if PresetHosts("github")[0] == "changed" {
		t.Error("PresetHosts returned the preset's own slice")
	}
}

// An entry is repeated in an error only when it looks like a host name, so a
// value pasted into the wrong place is not printed, and a plain mistake is
// still named.
func TestShownOnlyHostLikeEntries(t *testing.T) {
	for _, in := range []string{"ghp_abc123", "ghp_live-token-value", "AKIA:SECRET", "a b", "x=y.example.com", strings.Repeat("a", 101)} {
		for name, err := range map[string]error{
			"allow": func() error { _, err := ParseAllow(in); return err }(),
			"tcp":   func() error { _, err := ParseTCP(in + ":5432"); return err }(),
		} {
			if err == nil {
				t.Errorf("%s %q accepted", name, in)
				continue
			}
			if strings.Contains(err.Error(), "ghp_") || strings.Contains(err.Error(), "AKIA") || strings.Contains(err.Error(), "x=y") {
				t.Errorf("%s: the error shows the value: %v", name, err)
			}
		}
	}
	_, err := ParseAllow("docs.example.com/path")
	if err == nil || !strings.Contains(err.Error(), "leave off the path") || !strings.Contains(err.Error(), "not shown") {
		t.Errorf("a mistyped host: %v", err)
	}
	// A host name that is wrong in a way that is still a host name is shown.
	if _, err := ParseAllow("*.com"); err == nil || !strings.Contains(err.Error(), `"*.com"`) {
		t.Errorf("error = %v", err)
	}
	if _, err := ParseAllow("@nope"); err == nil || !strings.Contains(err.Error(), `"@nope"`) {
		t.Errorf("error = %v", err)
	}
}

// A wildcard on an AWS domain is accepted, by the maintainer's choice, and it does not name the
// hosts where customers of AWS run the server. An exact entry does, and deny matches them all.
func TestWildcardOnAWS(t *testing.T) {
	for _, in := range []string{"*.amazonaws.com", "*.us-east-1.amazonaws.com", "*.s3.us-east-1.amazonaws.com", "*.amazonaws.com.cn", "*.api.aws"} {
		if _, err := ParseAllow(in); err != nil {
			t.Errorf("%s was refused: %v", in, err)
		}
	}
	w, err := ParseAllow("*.amazonaws.com")
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]bool{
		"s3.us-east-1.amazonaws.com":                           true,
		"mybucket.s3.us-east-1.amazonaws.com":                  true,
		"sts.amazonaws.com":                                    true,
		"bedrock-runtime.us-east-1.amazonaws.com":              true,
		"ec2-203-0-113-9.compute-1.amazonaws.com":              false,
		"ec2-203-0-113-9.ap-southeast-2.compute.amazonaws.com": false,
		"my-lb-1234.us-east-1.elb.amazonaws.com":               false,
		"my-lb-1234.elb.us-east-2.amazonaws.com":               false,
		"abc123.execute-api.us-east-1.amazonaws.com":           false,
		"abc123.appsync-api.us-east-1.amazonaws.com":           false,
		"site.s3-website-us-east-1.amazonaws.com":              false,
		"site.s3-website.us-east-2.amazonaws.com":              false,
		"amazonaws.com":           false,
		"amazonaws.com.evil.test": false,
	} {
		if got := w.Pattern.Matches(host, 443); got != want {
			t.Errorf("*.amazonaws.com names %s: %v, want %v", host, got, want)
		}
	}
	if !w.Pattern.MatchesDeny("ec2-203-0-113-9.compute-1.amazonaws.com", 443) {
		t.Error("as an entry of deny, the wildcard does not match a customer's host")
	}
	exact, err := ParseAllow("abc123.execute-api.us-east-1.amazonaws.com")
	if err != nil || !exact.Pattern.Matches("abc123.execute-api.us-east-1.amazonaws.com", 443) {
		t.Errorf("an exact customer host: %v", err)
	}
	// A wildcard that is not on an AWS domain is not changed by the labels.
	other, err := ParseAllow("*.example.com")
	if err != nil || !other.Pattern.Matches("a.compute.example.com", 443) {
		t.Errorf("a wildcard on another domain: %v", err)
	}
}
