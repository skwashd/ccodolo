// Package sidecar works out which sidecar image a launch uses, pulls it when it
// is missing, checks that this ccodolo can use it, and takes the ccodolo-agent
// program out of it for the project image. The runtime is reached only through
// the Exec seam, with the argv built by pure functions.
package sidecar

import (
	"fmt"
	"regexp"
	"runtime/debug"
	"strings"
)

// The names of the two images. They are also the names of the repositories
// under docker.io/skwashd/, and the local tags of scripts/build-sidecars.sh.
const (
	GitGateway = "ccodolo-git-gateway"
	Proxy      = "ccodolo-proxy"
)

// DefaultRegistry is where the default images are.
const DefaultRegistry = "docker.io/skwashd"

// DevTag is the tag of a development build's images.
const DevTag = "dev"

// BuildScript is what a development build points to when its image is missing.
const BuildScript = "scripts/build-sidecars.sh"

// Release says which images this build of ccodolo goes with.
type Release struct {
	// Version is the release, without a leading "v". Empty means a
	// development build.
	Version string
	// Digests maps an image name to the sha256 digest that was released with
	// this version. A go install build has none.
	Digests map[string]string
}

// The release sets these with -ldflags. A go install build sets neither.
var (
	// Version is set when ccodolo is built from a release.
	Version string
	// GitGatewayDigest and ProxyDigest are the digests, as "sha256:...".
	GitGatewayDigest string
	ProxyDigest      string
)

// releaseVersion is a module version that names a release. A build from a
// checkout has "(devel)" or a pseudo version with +dirty, and is not one.
var releaseVersion = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// Current returns the release of this binary. A version from -ldflags wins.
// Without it, the module version of a go install build is used, and a build
// from a checkout, which has none, is a development build.
func Current() Release {
	r := Release{Version: strings.TrimPrefix(Version, "v")}
	if r.Version == "dev" {
		r.Version = ""
	}
	if r.Version == "" {
		if info, ok := debug.ReadBuildInfo(); ok {
			if v := info.Main.Version; releaseVersion.MatchString(v) {
				r.Version = strings.TrimPrefix(v, "v")
			}
		}
	}
	r.Digests = map[string]string{}
	if GitGatewayDigest != "" {
		r.Digests[GitGateway] = GitGatewayDigest
	}
	if ProxyDigest != "" {
		r.Digests[Proxy] = ProxyDigest
	}
	return r
}

// Ref is the image a launch uses.
type Ref struct {
	// Image is the reference to hand to the runtime.
	Image string
	// Local means the image comes from the local store and is never pulled:
	// a development build's own image.
	Local bool
	// Checked means the runtime enforces a digest that this release was built
	// with, so the contents are known to be the released ones.
	Checked bool
	// Notice is a line to print once when the launch uses this image, or "".
	Notice string
}

// Resolve works out the image for the sidecar called name, from the configured
// image key (empty when unset) and this build's release. It is pure.
func Resolve(configured, name string) (Ref, error) {
	return ResolveFor(Current(), configured, name)
}

// ResolveFor is Resolve for a given release.
func ResolveFor(rel Release, configured, name string) (Ref, error) {
	repo, tag, digest := split(configured)
	if configured == "" {
		repo = DefaultRegistry + "/" + name
	}
	if repo == "" || strings.ContainsAny(configured, " \t\n") {
		return Ref{}, fmt.Errorf("%q is not an image reference", configured)
	}

	// A tag or a digest is taken as it is: the user rebuilt or scanned the
	// image, or pinned a release.
	if tag != "" || digest != "" {
		return Ref{
			Image:  configured,
			Notice: fmt.Sprintf("Using %s as configured: ccodolo cannot check its contents. It must have the label ccodolo.interface.", configured),
		}, nil
	}

	switch {
	case rel.Version == "":
		// A development build never pulls: the image is the one that
		// scripts/build-sidecars.sh made.
		local := repo
		if configured == "" {
			local = name
		}
		return Ref{Image: local + ":" + DevTag, Local: true}, nil
	case rel.Digests[name] != "":
		return Ref{Image: repo + ":" + rel.Version + "@" + rel.Digests[name], Checked: true}, nil
	default:
		return Ref{
			Image:  repo + ":" + rel.Version,
			Notice: fmt.Sprintf("Using %s: this build of ccodolo has no digest to check it against.", repo+":"+rel.Version),
		}, nil
	}
}

// split breaks a reference into repository, tag and digest. A colon in the
// registry part, as in registry.example.com:5000/name, is a port and not a tag.
func split(ref string) (repo, tag, digest string) {
	repo = ref
	if i := strings.Index(repo, "@"); i >= 0 {
		repo, digest = repo[:i], repo[i+1:]
	}
	slash := strings.LastIndex(repo, "/")
	if i := strings.LastIndex(repo, ":"); i > slash {
		repo, tag = repo[:i], repo[i+1:]
	}
	return repo, tag, digest
}
