package config

import (
	"slices"
	"strings"
	"testing"
)

func TestBlocklistsMergeIsAUnion(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/a.txt", "https://lists.example.com/b.txt"}}}
	p := &Config{Network: &NetworkConfig{Blocklists: []string{"https://LISTS.example.com/b.txt", "https://lists.example.com/c.txt"}}}
	m := Merge(g, p)
	want := []string{"https://lists.example.com/a.txt", "https://lists.example.com/b.txt", "https://lists.example.com/c.txt"}
	if !slices.Equal(m.Network.Blocklists, want) {
		t.Errorf("blocklists = %q, want %q", m.Network.Blocklists, want)
	}
	for i, o := range []StepOrigin{OriginGlobal, OriginGlobal, OriginProject} {
		if got := m.NetworkListOrigin("blocklists", i); got != o {
			t.Errorf("origin %d = %s, want %s", i, got, o)
		}
	}
	// A project cannot take a global list away: the union is the safe merge.
	m = Merge(g, &Config{Network: &NetworkConfig{Blocklists: []string{}}})
	if len(m.Network.Blocklists) != 2 {
		t.Errorf("an empty project list removed the global ones: %q", m.Network.Blocklists)
	}
}

// blocklists does not turn [network] on, and is not one of the settings that stop a
// launch for lacking unknown.
func TestBlocklistsDoNotTurnNetworkOn(t *testing.T) {
	cfg := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/a.txt"}}}
	if cfg.NetworkEnabled() {
		t.Error("blocklists turned [network] on")
	}
	if err := ValidateMerged(cfg); err != nil {
		t.Errorf("blocklists with no unknown stopped the launch: %v", err)
	}
	// Another setting beside it still does.
	cfg.Network.Allow = []string{"a.example.com"}
	err := ValidateMerged(cfg)
	if err == nil || !strings.Contains(err.Error(), "allow but has no unknown") || strings.Contains(err.Error(), "blocklists") {
		t.Errorf("err = %v", err)
	}
	if got := (*NetworkConfig)(nil).BlocklistSources(); got != nil {
		t.Errorf("nil section: %v", got)
	}
}

func TestBlocklistsAreChecked(t *testing.T) {
	secret := "KEY-IN-A-QUERY"
	for name, tc := range map[string]struct {
		entry string
		ok    bool
	}{
		"https":             {"https://lists.example.com/urls.txt", true},
		"https with a port": {"https://lists.example.com:8443/urls.txt", true},
		"http":              {"http://lists.example.com/urls.txt", false},
		"a user name":       {"https://" + secret + "@lists.example.com/urls.txt", false},
		"a query":           {"https://lists.example.com/urls.txt?key=" + secret, false},
		"a fragment":        {"https://lists.example.com/urls.txt#" + secret, false},
		"ftp":               {"ftp://lists.example.com/urls.txt", false},
		"no host":           {"https:///urls.txt", false},
		"not a URL":         {"lists.example.com/urls.txt", false},
		"a space":           {"https://lists.example.com/a b", false},
		"a bad port":        {"https://lists.example.com:99999/x", false},
		"an empty entry":    {"", false},
	} {
		err := validateNetwork(&NetworkConfig{Blocklists: []string{tc.entry}})
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v", name, err)
		}
		if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "lists.example.com")) {
			t.Errorf("%s: the error shows the value: %v", name, err)
		}
	}
	many := make([]string, 17)
	for i := range many {
		many[i] = "https://lists.example.com/" + string(rune('a'+i)) + ".txt"
	}
	if err := validateNetwork(&NetworkConfig{Blocklists: many}); err == nil || !strings.Contains(err.Error(), "the most is 16") {
		t.Errorf("17 lists: %v", err)
	}
}

func TestBlocklistsLoadAndDump(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/a.txt"}}}
	p := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/b.txt"}}}
	m := Merge(g, p)
	var sb strings.Builder
	if err := WriteAnnotated(&sb, g, p, m); err != nil {
		t.Fatal(err)
	}
	out := sb.String()
	if !strings.Contains(out, "blocklists") || !strings.Contains(out, "a.txt") || !strings.Contains(out, "b.txt") {
		t.Errorf("dump:\n%s", out)
	}
}

// A URL path is case sensitive, so two lists that differ only there are two lists, and the
// scheme and host are not, so two spellings of one list are one.
func TestBlocklistsMergeKeepsPathsApart(t *testing.T) {
	g := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/Bad.txt", "https://lists.example.com/same.txt"}}}
	p := &Config{Network: &NetworkConfig{Blocklists: []string{"https://lists.example.com/bad.txt", "HTTPS://LISTS.Example.com/same.txt", "https://lists.example.com/q.txt/%2F"}}}
	got := Merge(g, p).Network.Blocklists
	want := []string{"https://lists.example.com/Bad.txt", "https://lists.example.com/same.txt", "https://lists.example.com/bad.txt", "https://lists.example.com/q.txt/%2F"}
	if !slices.Equal(got, want) {
		t.Errorf("blocklists = %q, want %q", got, want)
	}
}
