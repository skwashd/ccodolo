package cmd

import (
	"errors"

	"github.com/skwashd/ccodolo/internal/config"
)

// errNetworkNotReady stops a launch while [network] is read and checked but
// nothing enforces it. A session that ignored the section would look limited
// and not be, so the launch stops: see "Never Fake a Limit" in
// docs/PRODUCT.md. The task that launches the proxy sidecar removes this check.
//
// Secrets are fetched after this stop, so the check that each name in
// [network.credentials] has a value (config.CheckCredentialValues) is not
// wired here. The launch that starts the proxy calls it where it has them.
var errNetworkNotReady = errors.New("[network] is not ready in this version of ccodolo: it is read and checked, but nothing enforces it yet, so the agent would not be limited. " +
	"Set enabled = false in [network], or remove its unknown, to launch without it. --build-only, --exec and `ccodolo dump` still work")

// checkNetworkReady returns errNetworkNotReady when the merged config turns
// [network] on.
func checkNetworkReady(cfg *config.Config) error {
	if cfg.NetworkEnabled() {
		return errNetworkNotReady
	}
	return nil
}
