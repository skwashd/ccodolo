package cmd

import (
	"errors"

	"github.com/skwashd/ccodolo/internal/config"
)

// errGitNotReady stops a launch while [git] is read and checked but nothing
// acts on it. A session that ignored the section would look protected and not
// be, so the launch stops: see "Never Fake a Limit" in docs/PRODUCT.md. The
// task that launches the git sidecar removes this check.
var errGitNotReady = errors.New("[git] is not ready in this version of ccodolo: it is read and checked, but nothing enforces it yet. " +
	"Set enabled = false in [git], or remove its key, to launch without it. --build-only, --exec and `ccodolo dump` still work")

// checkGitReady returns errGitNotReady when the merged config turns [git] on.
func checkGitReady(cfg *config.Config) error {
	if cfg.GitEnabled() {
		return errGitNotReady
	}
	return nil
}
