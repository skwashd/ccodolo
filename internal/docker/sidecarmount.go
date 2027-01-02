package docker

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
)

// SidecarSubdir is the directory of a project that holds what the sidecars
// write and keep: logs, and later the CA and caches. The agent container never
// has any of it.
const SidecarSubdir = "sidecar"

// SidecarDir returns the project's sidecar directory on the host.
func SidecarDir(projectPath string) string {
	return filepath.Join(projectPath, SidecarSubdir)
}

// checkSidecarMount refuses a volume whose host path contains the project's
// sidecar directory or is inside it. Symbolic links are resolved first, on the
// part of each path that exists, so a link cannot name it in disguise. The
// sidecar directory may not exist yet: a volume that contains its parent still
// contains it once the launch makes it.
func checkSidecarMount(projectPath, hostPath, entry string) error {
	sidecar := resolveExisting(SidecarDir(projectPath))
	vol := resolveExisting(hostPath)
	fold := runtime.GOOS == "darwin" || runtime.GOOS == "windows"
	if pathWithin(vol, sidecar, fold) || pathWithin(sidecar, vol, fold) {
		return fmt.Errorf("volume host path %q contains or is inside the project's sidecar directory, %s. That directory holds what the sidecars keep, such as their logs, and the agent must never see it. Mount another path", entry, SidecarDir(projectPath))
	}
	return nil
}

// resolveExisting resolves the symbolic links in the longest prefix of p that
// exists, and appends the rest as it is.
func resolveExisting(p string) string {
	p = filepath.Clean(p)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(p)
		if parent == p {
			return filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// pathWithin reports whether child is parent or below it. fold compares
// without regard to case, for the file systems that do.
func pathWithin(parent, child string, fold bool) bool {
	if fold {
		parent, child = strings.ToLower(parent), strings.ToLower(child)
	}
	rel, err := filepath.Rel(parent, child)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// sidecarsInUse reports whether the check applies: a sidecar section is on, or
// the project already has a sidecar directory. A launch that has never used a
// sidecar is not changed, so a volume that happens to contain the project's
// directory keeps working.
func sidecarsInUse(cfg *config.Config, projectPath string) bool {
	if cfg.GitEnabled() || cfg.NetworkEnabled() {
		return true
	}
	info, err := os.Stat(SidecarDir(projectPath))
	return err == nil && info.IsDir()
}
