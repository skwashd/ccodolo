// Package decisiond is the gRPC server that iron-proxy asks whether to allow
// each request. The decision itself is netpolicy.Decide: this package only
// carries it over the wire, with the time limit and the refusal on any error.
//
// Only sidecar/proxy imports this package. ccodolo itself does not, so the
// gRPC library stays out of its binary.
package decisiond

//go:generate ./proto/generate.sh
