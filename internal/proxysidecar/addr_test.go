package proxysidecar

import (
	"context"
	"fmt"
	"net/netip"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

type rawtcpRecord = rawtcp.Record

type netipAddr = netip.Addr

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

type rawRecord = rawtcpRecord

func lookupTestNames(_ context.Context, h string) ([]netip.Addr, error) {
	ip, ok := testNames[h]
	if !ok {
		return nil, fmt.Errorf("no such host %s", h)
	}
	return []netip.Addr{netip.MustParseAddr(ip)}, nil
}
