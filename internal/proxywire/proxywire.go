// Package proxywire holds what the host and the proxy sidecar agree on: the
// documents that "ccodolo-proxy load" and "ccodolo-proxy reload" read, their
// replies, and the fixed ports, paths and names. It imports nothing that links
// gRPC, so the host side can build the documents without the proxy.
package proxywire

import (
	"encoding/json"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// Version is the interface version. The proxy image carries it in the label
// ccodolo.interface, and both sides refuse a document or a reply with another.
const Version = 1

// The kinds of document. The two commands check the kind of what they read, so
// a reload can never be taken for a load.
const (
	KindLoad   = "load"
	KindReload = "reload"
)

// The ports the proxy listens on, on its inside address.
const (
	DNSPort      = 53
	HTTPPort     = 80
	HTTPSPort    = 443
	LifelinePort = 7000
	// RawTCPPort is where the forwarders send an entry number.
	RawTCPPort = rawtcp.Port
	// MetricsPort is iron-proxy's metrics, on loopback in the proxy's container.
	MetricsPort = 9090
	// InternalHTTPPort and InternalHTTPSPort are where iron-proxy itself listens,
	// on loopback. The proxy's own listeners on the inside address pass to
	// them, and that is where the limit on connections is.
	InternalHTTPPort  = 7080
	InternalHTTPSPort = 7443
)

// Paths in the proxy container. The Dockerfile in sidecar/proxy must agree: a
// test checks it.
const (
	BinaryPath    = "/usr/local/bin/ccodolo-proxy"
	IronProxyPath = "/usr/local/bin/iron-proxy"
	// RunDir holds the control socket, the decision socket, the CA and the
	// config of iron-proxy. It is a tmpfs, owned by the user the proxy runs as.
	RunDir             = "/run/ccodolo"
	SocketPath         = RunDir + "/proxy.sock"
	DecisionSocketPath = RunDir + "/decision.sock"
)

// ReservedPorts are the ports that the proxy uses, in its own container. A
// published port may not be one of them.
func ReservedPorts() []int {
	return []int{DNSPort, HTTPPort, HTTPSPort, LifelinePort, RawTCPPort, MetricsPort, InternalHTTPPort, InternalHTTPSPort}
}

// LoadRequest is the document on the standard input of "load". It holds the
// private key of the CA, so it is never written to a file, argv or the
// environment.
type LoadRequest struct {
	Kind    string `json:"kind"`
	Version int    `json:"version"`
	// Project names the project in the text of a refusal.
	Project string `json:"project"`
	// Policy is netpolicy.Policy.Marshal. Its tcp entries, in order, are the
	// entries that the forwarders number from 1.
	Policy json.RawMessage `json:"policy"`
	// InsideIP is the proxy's address on the network that the agent is on. It
	// is where every listener except the published ports is, and the address
	// that DNS gives every name.
	InsideIP string `json:"inside_ip"`
	// OutsideIP is the proxy's address on the network that the published ports
	// are reached from. Empty means every address.
	OutsideIP string `json:"outside_ip,omitempty"`
	// Ports are the published ports. Each is passed to the same port of the
	// agent container, whose address is that of the lifeline.
	Ports []int `json:"ports,omitempty"`
	// CACert and CAKey are the PEM of the CA, from netca.
	CACert string `json:"ca_cert"`
	CAKey  string `json:"ca_key"`
}

// LoadReply is what "load" prints once the proxy is ready for traffic.
type LoadReply struct {
	Version int `json:"version"`
	// Warnings are for the launch to print.
	Warnings []string `json:"warnings,omitempty"`
	// PrivateHosts are the "host:port" entries of allow that resolved to a
	// private address and were let through to it.
	PrivateHosts []string `json:"private_hosts,omitempty"`
	// HTTPSPorts are the ports other than 443 that inspected traffic is
	// accepted on.
	HTTPSPorts []int `json:"https_ports,omitempty"`
}

// ReloadRequest is the document on the standard input of "reload". It carries
// the policy only, and no secret. The listeners, the tcp entries and the
// private hosts do not change, and a policy that needs them to is refused.
type ReloadRequest struct {
	Kind    string          `json:"kind"`
	Version int             `json:"version"`
	Policy  json.RawMessage `json:"policy"`
}

// ReloadReply is what "reload" prints.
type ReloadReply struct {
	Version  int      `json:"version"`
	Warnings []string `json:"warnings,omitempty"`
}

// TCPEntries are the entries of tcp in a policy, in the order of their
// numbers. The forwarder's layout, the DNS records and the proxy's table all
// come from this one list.
func TCPEntries(p *netpolicy.Policy) []rawtcp.Entry {
	out := make([]rawtcp.Entry, len(p.TCP))
	for i, r := range p.TCP {
		out[i] = rawtcp.Entry(r)
	}
	return out
}

// ExtraHTTPSPorts are the ports of allow, other than 443 and 80, that the
// proxy has to accept inspected traffic on. Sorted.
func ExtraHTTPSPorts(p *netpolicy.Policy) []int {
	seen := map[int]bool{}
	var out []int
	for _, r := range p.Allow {
		if r.Port != 0 && r.Port != 443 && r.Port != 80 && !seen[r.Port] {
			seen[r.Port] = true
			out = append(out, r.Port)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}
