// Package proxywire holds what the host and the proxy sidecar agree on: the
// documents that "ccodolo-proxy load" and "ccodolo-proxy reload" read, their
// replies, and the fixed ports, paths and names. It imports nothing that links
// gRPC, so the host side can build the documents without the proxy.
package proxywire

import (
	"encoding/base64"
	"encoding/json"

	"github.com/skwashd/ccodolo/internal/blocklist"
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
	// Lists names the bad site and repository lists, as a file in the cache directory
	// that the proxy mounts. Nil is none.
	Lists *blocklist.Ref `json:"lists,omitempty"`
	// JudgeKey is the key for the judge, from [secrets] or the environment of the host by the
	// name in [network.judge] key. It is a real value: like the CA key it is never written to a
	// file, argv or the environment, and goes only on the standard input of "load". The proxy
	// sends it to the judge and nowhere else. Nil is no key. In base64 on the wire.
	JudgeKey []byte `json:"judge_key,omitempty"`
	// MaxConnections is [network] max_connections: the most connections open at once
	// through the proxy's listeners for inspected traffic, and for the published
	// ports each. 0 means proxymem.DefaultConns, which is what a document from before
	// the key says. A reload does not change it. CheckConnections says what it may be.
	MaxConnections int `json:"max_connections,omitempty"`
	// Secrets are the secrets of the session: the values of the credentials, and
	// the other values that [secrets] fetched. They are the only part of this
	// document besides CAKey and JudgeKey that is secret. See SecretValue.
	Secrets []SecretValue `json:"secrets,omitempty"`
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
	// Connections says what became of the connections that were open. It is nil
	// from a proxy that does not report it, and the host then cannot say that
	// any connection was closed.
	Connections *ConnectionsReport `json:"connections,omitempty"`
	// Policy is the digest of the policy that is loaded now.
	Policy string `json:"policy,omitempty"`
}

// ConnectionsReport is what a reload did to the connections that were open
// through the proxy's listeners for inspected traffic. A connection is closed
// when the old policy let its host through and the new one does not: a stream,
// a WebSocket or a pooled connection would otherwise go on, because the proxy
// decides a request when it starts and a connection that an upgrade or a long
// response holds open sends no more.
type ConnectionsReport struct {
	// Closed are the hosts whose open connections were closed, with how many.
	Closed []ClosedHost `json:"closed,omitempty"`
	// Unmatched is how many open connections had no server name that could be
	// read, so that nobody knows which host they are for. They were not closed.
	Unmatched int `json:"unmatched,omitempty"`
}

// ClosedHost is the connections of one host that a reload closed.
type ClosedHost struct {
	Host        string `json:"host"`
	Port        int    `json:"port"`
	Connections int    `json:"connections"`
}

// NotLoadedMessage is what a proxy answers to a status or a reload document that
// arrives before its settings. The host reads it to tell a session that is still
// starting from one that has failed.
const NotLoadedMessage = "the proxy has not been given its settings yet"

// KindStatus asks a running proxy what it has loaded. The document is
// {"kind":"status","version":1}, and the command makes it itself, so there
// is nothing on standard input.
const KindStatus = "status"

// StatusReply is what "status" prints.
type StatusReply struct {
	Version int `json:"version"`
	// Policy is the digest of the policy that is loaded, as
	// netpolicy.Policy.Digest gives it.
	Policy string `json:"policy"`
	// Agent is the agent that the loaded policy is for. A session started with
	// --agent has another one than the project's ccodolo.toml names, and a
	// reload has to be built for the session's.
	Agent string `json:"agent"`
	// Focus is the focus of the loaded policy when the session was started with --focus,
	// and empty otherwise. The config files do not hold it, so a reload is built with it.
	SessionFocus string `json:"session_focus,omitempty"`
	// LogFull is true when the log file reached its size limit. Requests are
	// decided as before.
	LogFull bool `json:"log_full,omitempty"`
	// Lists is the version of the bad site and repository lists that are loaded, or empty.
	Lists string `json:"lists,omitempty"`
}

// StatusDocument is the document that "status" sends.
func StatusDocument() []byte {
	b, _ := json.Marshal(struct {
		Kind    string `json:"kind"`
		Version int    `json:"version"`
	}{KindStatus, Version})
	return b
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

// EncodeLoad makes the document for "load" from req and the CA's private key.
// req.CAKey is ignored: the key is given as bytes, so the host can clear them
// (netca.CA.Wipe) and the document after the send, and never has the key as a
// string, which cannot be cleared. Kind and Version are set. The result holds
// the key, so it goes to the standard input of "load" and nowhere else: never a
// file, argv or the environment. The caller clears it after use.
func EncodeLoad(req LoadRequest, caKey []byte) ([]byte, error) {
	wire := struct {
		Kind      string          `json:"kind"`
		Version   int             `json:"version"`
		Project   string          `json:"project"`
		Policy    json.RawMessage `json:"policy"`
		InsideIP  string          `json:"inside_ip"`
		OutsideIP string          `json:"outside_ip,omitempty"`
		Ports     []int           `json:"ports,omitempty"`
		CACert    string          `json:"ca_cert"`
		CAKey     json.RawMessage `json:"ca_key"`
		Lists     *blocklist.Ref  `json:"lists,omitempty"`
		JudgeKey  json.RawMessage `json:"judge_key,omitempty"`
		MaxConns  int             `json:"max_connections,omitempty"`
	}{
		Kind: KindLoad, Version: Version, Project: req.Project, Policy: req.Policy,
		InsideIP: req.InsideIP, OutsideIP: req.OutsideIP, Ports: req.Ports,
		CACert: req.CACert, CAKey: quoteBytes(caKey), Lists: req.Lists,
		JudgeKey: encodeJudgeKey(req.JudgeKey), MaxConns: req.MaxConnections,
	}
	out, err := json.Marshal(wire)
	clear(wire.CAKey)
	clear(wire.JudgeKey)
	return out, err
}

// quoteBytes is b as a JSON string. A key in PEM form is base64, dashes, spaces
// and line feeds, and the line feeds are the only bytes to escape. Any other
// byte that JSON needs escaped makes the document wrong, which the proxy then
// refuses, so it is not allowed through.
func quoteBytes(b []byte) json.RawMessage {
	out := make([]byte, 0, len(b)+len(b)/32+2)
	out = append(out, '"')
	for _, c := range b {
		switch {
		case c == '\n':
			out = append(out, '\\', 'n')
		case c == '\r':
			out = append(out, '\\', 'r')
		case c < 0x20 || c == '"' || c == '\\' || c >= 0x7f:
			out = append(out, '?')
		default:
			out = append(out, c)
		}
	}
	return append(out, '"')
}

// encodeJudgeKey is the key as a JSON string of base64, built by appending to a byte
// slice so that nothing of it is in a string. Nil for no key.
func encodeJudgeKey(key []byte) json.RawMessage {
	if len(key) == 0 {
		return nil
	}
	b := append(make([]byte, 0, base64.StdEncoding.EncodedLen(len(key))+2), '"')
	b = base64.StdEncoding.AppendEncode(b, key)
	return append(b, '"')
}
