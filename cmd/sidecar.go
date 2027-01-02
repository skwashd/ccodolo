package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/sidecar"
)

// The sidecar seams, so tests need no container runtime.
var (
	dockerBuildWithHelper = docker.BuildWithHelper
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
// sidecars. Only [git] can be on today: the [network] section adds its own
// block here, with Proxy.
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
	return imgs, imgs.Gateway != nil || imgs.Proxy != nil, nil
}

// buildProjectImage builds the project image. With a sidecar section on it
// first gets the ccodolo-agent program from the sidecar image, which can pull
// it and check it, and then builds with the program in the image. With none on
// it is dockerBuild, and nothing about the image changes.
func buildProjectImage(rt docker.Runtime, cfg *config.Config, project, projectPath string, force bool) (string, error) {
	imgs, needed, err := sidecarImages(cfg)
	if err != nil {
		return "", err
	}
	if !needed {
		return dockerBuild(rt, cfg, project, projectPath, force)
	}
	cache, err := sidecarCacheDir()
	if err != nil {
		return "", err
	}
	for _, ref := range []*sidecar.Ref{imgs.Proxy, imgs.Gateway} {
		if ref != nil && ref.Notice != "" {
			fmt.Fprintln(os.Stderr, "Note:", ref.Notice)
		}
	}
	helper, err := sidecarEngine(rt).Helper(imgs, cache)
	if err != nil {
		return "", err
	}
	return dockerBuildWithHelper(rt, cfg, project, projectPath, force, helper)
}
