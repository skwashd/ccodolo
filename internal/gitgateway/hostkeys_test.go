package gitgateway

import (
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitrules"
)

// The forges that config calls known are the ones whose keys ship, and the
// other way round. If they differ, a host that config trusts has no key, or a
// key ships that nothing uses.
func TestShippedKeysAndKnownForgesAgree(t *testing.T) {
	keys, err := ShippedHostKeys()
	if err != nil {
		t.Fatal(err)
	}
	var hosts []string
	for h, ks := range keys {
		hosts = append(hosts, h)
		if len(ks) == 0 {
			t.Errorf("%s has no key", h)
		}
		if !config.KnownForge(h) {
			t.Errorf("a key ships for %s, which config.KnownForge does not know", h)
		}
	}
	sort.Strings(hosts)
	known := gitrules.KnownForges()
	sort.Strings(known)
	if !slices.Equal(hosts, known) {
		t.Errorf("shipped keys are for %v, known forges are %v", hosts, known)
	}
	for _, h := range known {
		if !config.KnownForge(h) {
			t.Errorf("config.KnownForge(%q) is false", h)
		}
	}
}

func TestEveryShippedKeyHasASource(t *testing.T) {
	var current string
	sources := map[string]bool{}
	for _, line := range strings.Split(knownHosts, "\n") {
		switch {
		case strings.HasPrefix(line, "# "):
			name, _, _ := strings.Cut(strings.TrimPrefix(line, "# "), ":")
			current = name
			sources[name] = strings.Contains(line, "https://")
		case line != "":
			if host, _, _ := strings.Cut(line, " "); host != current {
				t.Errorf("key for %s sits under the source of %q", host, current)
			}
		}
	}
	for _, h := range gitrules.KnownForges() {
		if !sources[h] {
			t.Errorf("%s has no source URL in known_hosts.txt", h)
		}
	}
}

func TestHostKeyAlgorithmsAreThePinnedTypes(t *testing.T) {
	keys, _ := ShippedHostKeys()
	got := hostKeyAlgorithms(keys["github.com"])
	for _, want := range []string{"ssh-ed25519", "ecdsa-sha2-nistp256", "rsa-sha2-512", "rsa-sha2-256"} {
		if !slices.Contains(got, want) {
			t.Errorf("algorithms %v lack %s", got, want)
		}
	}
	if slices.Contains(got, "ssh-rsa") {
		t.Errorf("algorithms %v offer SHA-1 RSA", got)
	}
}
