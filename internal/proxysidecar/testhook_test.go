package proxysidecar

import (
	"net/netip"
	"testing"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// The tests reach a Go test server on loopback through the carve out, so loopback
// is let through here. Everything else, metadata included, stays refused. A test
// of the real rule calls realBadAddress.
func init() {
	badAddress = func(a netip.Addr) string {
		if a.Unmap().IsLoopback() {
			return ""
		}
		return rawtcp.BadAddress(a)
	}
}

func realBadAddress(t *testing.T) {
	t.Helper()
	old := badAddress
	badAddress = rawtcp.BadAddress
	t.Cleanup(func() { badAddress = old })
}
