package proxysidecar

import (
	"net/netip"

	"github.com/skwashd/ccodolo/internal/rawtcp"
)

type rawtcpRecord = rawtcp.Record

type netipAddr = netip.Addr

func mustAddr(s string) netip.Addr { return netip.MustParseAddr(s) }

type rawRecord = rawtcpRecord
