// Package gitwire holds what the host and the git gateway agree on: the
// document that "ccodolo-git-gateway load" reads, its reply, and the fixed
// ports, paths and names. It imports nothing but the standard library, so the
// host side can build the document without the SSH server.
package gitwire

// Version is the interface version. The gateway image carries it in the label
// ccodolo.interface, and both sides refuse a document or a reply with another.
const Version = 1

const (
	// SSHPort is where the agent's SSH connections arrive.
	SSHPort = 2222
	// LifelinePort is where the agent container holds its connection.
	LifelinePort = 7000
	// SocketPath is the control socket inside the gateway container.
	SocketPath = RunDir + "/gateway.sock"
	// BinaryPath is where the gateway image keeps the program, and
	// RunDir the directory that holds the socket. The Dockerfile in
	// sidecar/git-gateway must agree: a test checks it.
	BinaryPath = "/usr/local/bin/ccodolo-git-gateway"
	RunDir     = "/run/ccodolo"
	// SignHost is the host name that means "sign something". It never opens
	// a connection to a forge.
	SignHost = "ccodolo-sign.invalid"
)

// TokenLine is what the agent's ProxyCommand writes before the SSH handshake:
// the session token, the host and the port, each followed by one space and
// the last by a line feed:
//
//	<session token> <host> <port>\n
//
// MaxTokenLine is the most the gateway reads for it.
const MaxTokenLine = 512

// MinTokenLength is the shortest session token the gateway accepts. A token
// is printable ASCII with no space.
const MinTokenLength = 32

// LoadRequest is the document on the standard input of "load". It holds the
// private key, so it is never written to a file, argv or the environment.
type LoadRequest struct {
	// Version must be Version.
	Version int `json:"version"`
	// Token is the random session token. The agent's ProxyCommand sends it.
	Token string `json:"token"`
	// PrivateKey is the key that signs in to the forge, as an OpenSSH or PEM
	// private key with no passphrase.
	PrivateKey string `json:"private_key"`
	// SigningKey is an optional second key for signing commits. Empty means
	// PrivateKey signs.
	SigningKey string `json:"signing_key,omitempty"`
	// Sign says whether the gateway may sign. Signing is not built yet.
	Sign bool `json:"sign"`
	// Email is the address on the agent's commits. The gateway signs only
	// for it.
	Email string `json:"email,omitempty"`
	// Hosts are the forges the agent may reach.
	Hosts []Host `json:"hosts"`
}

// Host is one [[git.hosts]] entry after the merge.
type Host struct {
	// Host is a host name or IP address, and Port its SSH port (0 means 22).
	Host string `json:"host"`
	Port int    `json:"port,omitempty"`
	// HostKey pins the host, as "<type> <base64>". It is needed for any host
	// that is not a known forge on port 22, and replaces the shipped keys
	// when it is set.
	HostKey string `json:"host_key,omitempty"`
	// Push and Fetch are repository names. A repository in Push can also be
	// fetched. Public allows fetching any public repository.
	Push   []string `json:"push,omitempty"`
	Fetch  []string `json:"fetch,omitempty"`
	Public bool     `json:"public,omitempty"`
}

// LoadReply is what "load" prints.
type LoadReply struct {
	Version int `json:"version"`
	// HostKey is the public key of this gateway session, as one
	// authorized_keys style line. The agent trusts it for every host.
	HostKey string `json:"host_key"`
	// SigningKey is the public key that signs, empty when Sign is false.
	SigningKey string `json:"signing_key,omitempty"`
}
