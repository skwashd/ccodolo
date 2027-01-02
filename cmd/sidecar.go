package cmd

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/sidecar"
)

// The sidecar seams, so tests need no container runtime.
var (
	dockerBuildWithHelper = docker.BuildWithHelperAndCA
	sidecarEngine         = func(rt docker.Runtime) sidecar.Engine {
		return sidecar.Engine{Binary: rt.Binary(), Exec: sidecar.OSExec, Progress: os.Stderr}
	}
	sidecarCacheDir = func() (string, error) {
		dir, err := config.GlobalConfigDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(dir, "cache", "sidecar"), nil
	}
)

// sidecarImages resolves the image of each section that is on. A section that
// is off needs none, and with none the image is built exactly as it was before
// sidecars. With both on, the helper comes from the proxy image, and the two
// images must name the same interface (sidecar.Engine.Helper checks).
func sidecarImages(cfg *config.Config) (imgs sidecar.Images, needed bool, err error) {
	if cfg.GitEnabled() {
		image := ""
		if cfg.Git != nil {
			image = cfg.Git.GatewayImage
		}
		ref, err := sidecar.Resolve(image, sidecar.GitGateway)
		if err != nil {
			return imgs, false, fmt.Errorf("[git] gateway_image: %w", err)
		}
		imgs.Gateway = &ref
	}
	if cfg.NetworkEnabled() {
		image := ""
		if cfg.Network != nil {
			image = cfg.Network.ProxyImage
		}
		ref, err := sidecar.Resolve(image, sidecar.Proxy)
		if err != nil {
			return imgs, false, fmt.Errorf("[network] proxy_image: %w", err)
		}
		imgs.Proxy = &ref
	}
	return imgs, imgs.Gateway != nil || imgs.Proxy != nil, nil
}

// buildProjectImage builds the project image. With a sidecar section on it
// first gets the ccodolo-agent program from the sidecar image, which can pull
// it and check it, and then builds with the program in the image. With none on
// it is dockerBuild, and nothing about the image changes.
func buildProjectImage(rt docker.Runtime, cfg *config.Config, project, projectPath string, force bool) (string, error) {
	tag, _, err := buildProjectImageCA(rt, cfg, project, projectPath, force)
	return tag, err
}

// buildProjectImageCA is buildProjectImage, and also returns the certificate of
// the CA that the image trusts, or nil when the image has none. A launch gives
// it to startNetwork, which stops if the CA is another one by then.
func buildProjectImageCA(rt docker.Runtime, cfg *config.Config, project, projectPath string, force bool) (string, []byte, error) {
	imgs, needed, err := sidecarImages(cfg)
	if err != nil {
		return "", nil, err
	}
	if !needed {
		tag, err := dockerBuild(rt, cfg, project, projectPath, force)
		return tag, nil, err
	}
	cache, err := sidecarCacheDir()
	if err != nil {
		return "", nil, err
	}
	for _, ref := range []*sidecar.Ref{imgs.Proxy, imgs.Gateway} {
		if ref != nil && ref.Notice != "" {
			fmt.Fprintln(os.Stderr, "Note:", ref.Notice)
		}
	}
	helper, err := sidecarEngine(rt).Helper(imgs, cache)
	if err != nil {
		return "", nil, err
	}
	caCert := ""
	var trusted []byte
	if imgs.Proxy != nil {
		// The image trusts the project's CA, so the certificate is staged and
		// hashed into the tag. Only the certificate leaves this function: the key
		// is wiped at once, and goes to the proxy at launch.
		ca, err := ensureCA(projectPath)
		if err != nil {
			return "", nil, err
		}
		ca.Wipe()
		trusted = bytes.Clone(ca.CertPEM)
		caCert = filepath.Join(caDir(projectPath), netca.CertFile)
	}
	tag, err := dockerBuildWithHelper(rt, cfg, project, projectPath, force, helper, caCert)
	return tag, trusted, err
}

// caDir is where the project's CA is: sidecar/ca in the project directory, never
// in the repository and never mounted into a container.
func caDir(projectPath string) string {
	return filepath.Join(docker.SidecarDir(projectPath), "ca")
}

// ensureCA returns the project's CA, made if there is none or it is about to
// expire. The caller wipes the key when it is done with it.
var ensureCA = func(projectPath string) (*netca.CA, error) {
	return netca.Ensure(caDir(projectPath), gitNow)
}
