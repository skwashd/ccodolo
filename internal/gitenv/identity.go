package gitenv

import (
	"fmt"
	"slices"
)

// IdentityVars are the variables that can change the committer address of a
// commit made with user.email set. With signing on, the gateway signs only for
// the configured email, so a different value would make every commit be
// refused. EMAIL is not here: git reads it only when user.email is not
// configured, and the launch always sets user.email. A test runs real git to
// show both.
var IdentityVars = []string{"GIT_COMMITTER_EMAIL"}

// CheckEnvironment checks the [environment] table, whose values are known
// before the build. It errors for an identity variable set to another
// address. The error names the variable and never the value.
func CheckEnvironment(environment map[string]string, email string) error {
	for _, name := range IdentityVars {
		if v, ok := environment[name]; ok && v != email {
			return conflict("[environment]", name)
		}
	}
	return nil
}

// CheckNames checks names from passthrough_vars or from secrets, whose
// values are known only once the secrets are fetched. differs says whether
// the value of a name is not email. It is the caller's, so no value is read
// here and none can reach an error. A name the host has no value for is not a
// conflict, and differs reports it as false.
func CheckNames(source string, names []string, differs func(name string) bool) error {
	for _, name := range IdentityVars {
		if slices.Contains(names, name) && differs(name) {
			return conflict(source, name)
		}
	}
	return nil
}

func conflict(source, name string) error {
	return fmt.Errorf("%s sets %s to an address other than [git] email. With signing on, the gateway signs only for [git] email, so every commit would be refused. Remove it, or set it to the same address", source, name)
}
