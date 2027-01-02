package cmd

import (
	"fmt"
	"slices"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitenv"
	"github.com/skwashd/ccodolo/internal/secrets"
)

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
	if cfg.NetworkEnabled() {
		// With [network] on the container does not get the value of a secret or of a
		// credential. It gets a replacement token, which is no address, so the same
		// address as [git] email is refused as well.
		held := append(secrets.Names(secretVars), cfg.Network.CredentialNames()...)
		for _, name := range gitenv.IdentityVars {
			if slices.Contains(held, name) {
				return fmt.Errorf("%s is a secret or is in [network.credentials]. With [network] on, the container gets a replacement token in its place, which is not [git] email, and with signing on the gateway signs only for [git] email, so every commit would be refused. An address is not a secret: take %s out of the secrets source and out of [network.credentials]. ccodolo already gives git the address of [git] email", name, name)
			}
		}
	}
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
