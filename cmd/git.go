package cmd

import (
	"errors"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/secrets"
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

// checkGitIdentityEnvironment stops a launch whose [environment] sets
// GIT_COMMITTER_EMAIL to an address other than [git] email, when
// signing is on. The gateway signs only for [git] email, so every commit
// would be refused. The values of [environment] are known before the build,
// so this runs before it. It says nothing about the value.
func checkGitIdentityEnvironment(cfg *config.Config) error {
	if !cfg.GitEnabled() || !cfg.Git.SignOn() {
		return nil
	}
	return gitenv.CheckEnvironment(cfg.Environment, cfg.Git.Email)
}

// checkGitIdentityVars is the same check for passthrough_vars and fetched
// secrets, whose values are known only once the secrets are fetched. hostValue
// returns the host's value of a name, "" when it has none. A value is compared
// and never printed or kept.
func checkGitIdentityVars(cfg *config.Config, secretVars []secrets.Var, hostValue func(string) string) error {
	if !cfg.GitEnabled() || !cfg.Git.SignOn() {
		return nil
	}
	email := cfg.Git.Email
	if err := gitenv.CheckNames("passthrough_vars", cfg.PassthroughVars, func(name string) bool {
		v := hostValue(name)
		return v != "" && v != email
	}); err != nil {
		return err
	}
	return gitenv.CheckNames("a secret", secrets.Names(secretVars), func(name string) bool {
		for _, v := range secretVars {
			if v.Name == name {
				return v.Value != email
			}
		}
		return false
	})
}
