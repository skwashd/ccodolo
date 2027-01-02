// Package proxymem sizes the memory of the proxy sidecar. The default is a
// formula of the proxy's own limits, so changing a limit changes the default,
// and [network] proxy_memory replaces it. It imports nothing heavy, because the
// ccodolo program uses it at launch and the sidecar uses it for its limit on
// connections.
//
//	default = baseline + ceil((connections * cost of one body) / 2)
//
// connections is [network] max_connections, or DefaultConns when it is not set.
// The baseline is what the proxy holds apart from request bodies. The cost of
// one body is what a request body at the body limit takes while it is in
// flight. Half of the connections carrying a full size body at once is the
// maintainer's choice: 64 at once is far more than any real session sends.
package proxymem

import (
	"math"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The most connections open at once through the proxy's listeners for inspected
// traffic is [network] max_connections, and DefaultConns when that is not set.
const (
	// DefaultConns is the limit when the user sets none. proxysidecar.MaxConns is
	// this number.
	DefaultConns = 64
	// MinConns is the least that max_connections may be. A session needs several
	// connections at once to work at all: the model's API, a package manager
	// (one npm install of 160 packages used 15), git, and the servers of mcp. A
	// connection that finds no free slot waits two seconds and is then refused, so
	// a limit under this stalls a tool without a clear cause.
	MinConns = 8
	// MaxConnsLimit is the most that max_connections may be. Each connection may
	// carry a full size body, and half of the connections doing that is what the
	// memory is sized for: at 256 that is about 15 GiB over the baseline, which is
	// more than most machines give a container. A larger number is more often a
	// slip of a digit than a need, and proxy_memory is there for anyone who knows
	// better.
	MaxConnsLimit = 256
)

// Conns is the limit that applies when the user has set configured: DefaultConns
// for 0, which is unset, and configured otherwise.
func Conns(configured int) int {
	if configured == 0 {
		return DefaultConns
	}
	return configured
}

// MiB is one mebibyte.
const MiB = 1 << 20

// The parts of the baseline, in MiB, at the most that the limits allow. Each is
// the worst case of one thing that the proxy keeps while it has no request.
const (
	// SearchMiB is the table that the search for secrets builds from the secrets
	// that the proxy holds, every one that [secrets] fetches and each name in
	// [network.credentials], at most 64: at most netpolicy.MaxTableBytes (96 MiB) and the
	// per request work, 131 MiB in all. The arithmetic is in
	// docs/development/network-controls.md. Counted, with measurements for 20
	// credentials and for 44 values of 50 KB.
	SearchMiB = 131
	// ListsMiB is the bad site and repository lists at their largest, at the
	// moment a refresh swaps the new set in: 92 MiB for the set of 1,000,000
	// entries and 220 MiB for the refresh above it, 310 MiB with rounding.
	// Measured, in internal/blocklist (memory_test.go).
	ListsMiB = 310
	// BudgetMiB is the budget of unknown hosts: about 64,000 entries of under
	// 100 bytes. Estimated, not measured.
	BudgetMiB = 10
	// RuntimeMiB is the proxy program and iron-proxy with no request, and the
	// slack that a Go program keeps after a burst. Measured at rest as 17 and
	// 30 MiB (internal/proxysidecar, TestMeasure_BodyMemory), 47 MiB, rounded
	// up to 50.
	RuntimeMiB = 50

	// BaselineMiB is the sum. A limit under it cannot hold the proxy with its
	// lists, so it is refused.
	BaselineMiB = SearchMiB + ListsMiB + BudgetMiB + RuntimeMiB
)

// BodyCopies is how many times the size of a body that one request holds while
// it is in flight: iron-proxy's copy of the body, the message that carries it
// to the decision service, the decision service's copy and the buffers of the
// copy that goes on to the server, and what the Go collector has not yet
// freed. Measured as 7.2 to 7.3 at 16 and 32 uploads of 8 MiB at once, and 7.3 for the
// step from 4 to 8 uploads of 16 MiB (16 and 32 of 16 MiB were not run), with a real
// iron-proxy and the sidecar (TestMeasure_BodyMemory), and rounded up.
const BodyCopies = 7.5

// BodyMiB is the memory of one request body of BodyLimit bytes in flight, in
// whole MiB. The proxy shows the decision service at most this many bytes of a
// body (netpolicy.DefaultBodyLimit, decisiond.MaxRequestBodyBytes).
func BodyMiB() int64 {
	return int64(math.Ceil(float64(netpolicy.DefaultBodyLimit) * BodyCopies / MiB))
}

// DefaultMiB is the proxy's memory when the config sets neither key, in whole
// MiB, rounded up: the baseline, and half of DefaultConns connections each holding
// a body.
func DefaultMiB() int64 { return MiBFor(DefaultConns) }

// MiBFor is the proxy's memory for a limit of conns connections: the baseline,
// and half of the connections each holding a body, in whole MiB, rounded up.
// conns is not checked here: see proxywire.CheckConnections.
func MiBFor(conns int) int64 {
	return BaselineMiB + int64(math.Ceil(float64(conns)*float64(BodyMiB())/2))
}

// RoomForBodies is how many full size bodies fit at once in a limit of mib MiB,
// above the baseline. It is 0 for a limit that is under the baseline.
func RoomForBodies(mib int64) int64 {
	if mib <= BaselineMiB {
		return 0
	}
	return (mib - BaselineMiB) / BodyMiB()
}
