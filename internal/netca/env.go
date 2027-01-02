package netca

import (
	"fmt"
	"sort"
)

// BundlePath is where the system certificate bundle is in the project image,
// after update-ca-certificates has added the CA.
const BundlePath = "/etc/ssl/certs/ca-certificates.crt"

// bundleVars are the variables that point a tool at the bundle. Most tools
// read the system store, and these are for the ones that do not.
var bundleVars = []string{
	"AWS_CA_BUNDLE",       // needed: the AWS CLI failed without it
	"NODE_EXTRA_CA_CERTS", // needed by the official Node build
	"SSL_CERT_FILE",
	"CURL_CA_BUNDLE",
	"GIT_SSL_CAINFO",
	"PIP_CERT",
	"REQUESTS_CA_BUNDLE",
	"CARGO_HTTP_CAINFO",
	"npm_config_cafile",
}

// Vars lists the names of the nine variables.
func Vars() []string { return append([]string(nil), bundleVars...) }

// CertEnv returns the variables to set in the agent container, all to
// BundlePath, and one warning for each that the user set in [environment]
// already. The user's value wins, and is left out of the result. It is pure: it
// reads nothing from the process.
func CertEnv(environment map[string]string) (vars map[string]string, warnings []string) {
	vars = make(map[string]string, len(bundleVars))
	for _, name := range bundleVars {
		if _, set := environment[name]; set {
			warnings = append(warnings, fmt.Sprintf("[environment] sets %s, so ccodolo leaves it alone. If it does not name a bundle that holds the proxy's CA (%s), tools that read it will refuse the proxy's certificates", name, BundlePath))
			continue
		}
		vars[name] = BundlePath
	}
	sort.Strings(warnings)
	return vars, warnings
}
