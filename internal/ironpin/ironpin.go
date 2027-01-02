// Package ironpin is the one place that says which iron-proxy the proxy
// sidecar carries. The Dockerfile in sidecar/proxy, the checks in
// scripts/verify.sh and the daily updater all read it from here. The versions
// are not in README.md or docs/*.md: a test fails if they are.
//
// iron-proxy is Apache 2.0 licensed, and its source is
// https://github.com/paradigmxyz/iron-proxy (it moved from ironsh/iron-proxy,
// which redirects to it). The proto that the decision service
// speaks is a copy from it: see internal/decisiond/proto/SOURCE.md.
package ironpin

// Version is the release that the sidecar runs, without the leading v.
const Version = "0.65.0"

// Commit is the commit that the release tag points to.
const Commit = "296bde861b9431940d6945ef15b91bd284d97d52"

// Image is the official image of iron-proxy. The project still publishes it on
// Docker Hub as ironsh/iron-proxy: its README and release configuration, at this
// tag and on the main branch, name that, and docker.io/paradigmxyz/iron-proxy
// does not exist. ImageDigest is the digest of its multi
// architecture index at Version. The sidecar's Dockerfile copies the
// program and the CA bundle out of it, and names it by this digest and not by a
// tag, which can be moved.
const (
	Image       = "docker.io/ironsh/iron-proxy"
	ImageDigest = "sha256:f27364d022e255a3454f997679f1d8a0eb103eeac56bd58735e20a46ac9488fe"
)

// ReleaseURL is the directory of the release's files.
const ReleaseURL = "https://github.com/paradigmxyz/iron-proxy/releases/download/v" + Version

// Archive is a file of the release, and the SHA-256 of what it holds.
type Archive struct {
	// Name is the file name, and SHA256 its checksum from checksums.txt, which
	// the release publishes.
	Name   string
	SHA256 string
	// Binary is the SHA-256 of the program inside, which is also the one in the
	// official image for that architecture.
	Binary string
}

// Archives are the Linux archives of the release, by Go architecture name.
var Archives = map[string]Archive{
	"amd64": {
		Name:   "iron-proxy_" + Version + "_linux_amd64.tar.gz",
		SHA256: "85df37d1a916216366e32d519a2771b35025dbceb30314850d1086dc4392962e",
		Binary: "07995297debf6b752f080e7f6eb68cb68c4d323c2c17746911b818de8902bfa3",
	},
	"arm64": {
		Name:   "iron-proxy_" + Version + "_linux_arm64.tar.gz",
		SHA256: "995d37cf04fa5b90e7be872a86dc01b0c3232cf7b224382266bcf3fe888de2bb",
		Binary: "307409d0d55217363b9e0ad692f8b33cfa4be8bc063b7a17f1317848f7669943",
	},
}

// ForwardsBodyRemainder says whether this iron-proxy sends the part of a
// request body beyond max_request_body_bytes on to the server. Release 0.65.0
// does not: it cuts the body there, and the server gets a body that is shorter
// than the one the client sent, with no error. The fix is in the main branch
// (iron-proxy pull request 307, commit 67ce490), after the release, and when a
// release has it this becomes true. A test runs the real binary and fails if
// what it does is not what this says. While it is false, the proxy refuses an
// allowed request whose body may have been cut, so that nothing is cut in
// silence.
const ForwardsBodyRemainder = false
