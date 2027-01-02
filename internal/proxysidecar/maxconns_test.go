package proxysidecar

import (
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/proxymem"
)

// The limit on connections is the one the load document carries, for the listeners of
// inspected traffic and for the published ports, and a document with none (one from before
// the key) gets the default. A reload does not change it.
func TestSidecar_MaxConnectionsFromTheLoadDocument(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  int
		want int
	}{
		{"none", 0, proxymem.DefaultConns},
		{"the default written out", 64, 64},
		{"the least", proxymem.MinConns, proxymem.MinConns},
		{"16", 16, 16},
		{"the most", proxymem.MaxConnsLimit, proxymem.MaxConnsLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startSidecar(t, sidecarOpts{allow: []string{"up.test"}, maxConns: tc.set, published: []int{freeTCPPort(t)}})
			s.mustLoad()
			s.p.mu.Lock()
			slots, pub := cap(s.p.slots), cap(s.p.pubSlots)
			s.p.mu.Unlock()
			if slots != tc.want || pub != tc.want {
				t.Errorf("slots %d and published slots %d, want %d", slots, pub, tc.want)
			}
			// A reload keeps the listeners and the limit.
			if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"up.test", "other.test"}})); err != nil {
				t.Fatal(err)
			}
			s.p.mu.Lock()
			slots = cap(s.p.slots)
			s.p.mu.Unlock()
			if slots != tc.want {
				t.Errorf("after a reload: %d slots, want %d", slots, tc.want)
			}
		})
	}
}

// A limit out of range is refused at load, before anything starts, and the message says what the key is.
func TestSidecar_LoadRefusesAnOutOfRangeLimit(t *testing.T) {
	for _, n := range []int{-1, 1, proxymem.MinConns - 1, proxymem.MaxConnsLimit + 1, 100000} {
		s := startSidecar(t, sidecarOpts{allow: []string{"up.test"}, maxConns: n, noIron: true})
		if s.loadEr == nil {
			t.Errorf("%d: the load was accepted", n)
			continue
		}
		if !strings.Contains(s.loadEr.Error(), "max_connections") {
			t.Errorf("%d: the error is %q", n, s.loadEr)
		}
	}
}
