package netpolicy

import (
	"slices"
	"strings"
)

// The two secrets that the proxy signs AWS requests with. When [secrets] fetches
// both, the proxy holds them and iron-proxy's aws_auth transform signs with them,
// instead of the proxy swapping a token in. See docs/network.md.
const (
	AWSAccessKeyIDName     = "AWS_ACCESS_KEY_ID"
	AWSSecretAccessKeyName = "AWS_SECRET_ACCESS_KEY"
	AWSSessionTokenName    = "AWS_SESSION_TOKEN"
)

// IsAWSSigningName reports whether name is one of the three that AWS tools sign with. None of them
// may be a credential: a credential is swapped, and these are signed with or not held.
func IsAWSSigningName(name string) bool {
	return IsAWSKeyPairName(name) || name == AWSSessionTokenName
}

// IsAWSKeyPairName reports whether name is one of the two names that the proxy signs with.
func IsAWSKeyPairName(name string) bool {
	return name == AWSAccessKeyIDName || name == AWSSecretAccessKeyName
}

// SigningPatterns are the hosts that the proxy signs AWS requests for: the names that the user
// wrote in allow (or a preset) that are AWS hosts (IsAWSSigningHost), and the wildcards there on an
// AWS domain (isAWSDomain), such as *.amazonaws.com, each with the entry's port or 443, and none
// for port 80, where nothing is signed. They are fixed at load, like the swap hosts.
//
// A name under amazonaws.com is not always AWS's own: customers run EC2 public names, load
// balancers, API Gateway and S3 website endpoints there, and the server at one reads the access key
// ID in the signature it gets. So a host that only unknown = "allow", the judge or a net allow
// let through is never signed for, and the placeholder is refused there. A wildcard does not name
// the hosts that customers run (AWSCustomerRun), so it is not signed for at one: Pattern.Matches
// says no, and signsAt and signCovers ask it.
func SigningPatterns(p *Policy) []Pattern {
	var out []Pattern
	for _, r := range p.Allow {
		if !userRule(r) {
			continue
		}
		pat := r.patternOf()
		if pat.Wildcard && !isAWSDomain(pat.Host) || !pat.Wildcard && !IsAWSSigningHost(pat.Host) {
			continue
		}
		if pat.Port == 0 {
			pat.Port = 443
		}
		if pat.Port != 80 && !slices.Contains(out, pat) {
			out = append(out, pat)
		}
	}
	return out
}

// signCovers reports whether the user's own rules of p still name host and port as a signing host,
// and deny does not remove it. A reload checks it again: the rules of iron-proxy were made at load
// and cannot be widened, so the placeholder is refused wherever the policy in force now does not
// cover the host. It only ever narrows.
func (p *Policy) signCovers(host string, port int) bool {
	if p.Denied(host, port) {
		return false
	}
	for _, pat := range SigningPatterns(p) {
		if pat.Matches(host, port) {
			return true
		}
	}
	return false
}

// signsAt reports whether the set was given host and port as a signing host at load.
func (s *SecretSet) signsAt(host string, port int) bool {
	for _, p := range s.signing {
		if p.Matches(host, port) {
			return true
		}
	}
	return false
}

// IsAWSSigningHost reports whether host, as the decision service has it (lower case, no port,
// no trailing dot), is one that the proxy signs AWS requests for.
func IsAWSSigningHost(host string) bool {
	for _, apex := range []string{"amazonaws.com", "amazonaws.com.cn"} {
		if host == apex || strings.HasSuffix(host, "."+apex) {
			return true
		}
	}
	return strings.HasSuffix(host, ".api.aws") && len(host) > len(".api.aws")
}

// awsApexes are the domains that AWS serves its own APIs under.
var awsApexes = []string{"amazonaws.com", "amazonaws.com.cn", "api.aws"}

// isAWSDomain reports whether base is one of awsApexes or a name under one: what a wildcard has
// to be on for the proxy to sign at the hosts under it.
func isAWSDomain(base string) bool {
	for _, apex := range awsApexes {
		if base == apex || strings.HasSuffix(base, "."+apex) {
			return true
		}
	}
	return false
}

// awsCustomerLabels are the labels of a name on an AWS domain that mark a server which a customer
// of AWS runs, or whose code is the customer's: EC2 public names, load balancers, API Gateway and
// AppSync. That server reads the request, with the access key ID in its signature. A label that
// starts with s3-website is an S3 website, which serves what anyone put there. The list is the
// well known ones and is not complete.
var awsCustomerLabels = []string{"compute", "compute-1", "elb", "execute-api", "appsync-api", "appsync-realtime-api"}

// AWSCustomerRun reports whether host, on an AWS domain, is one where a customer of AWS runs the
// server. A wildcard in allow does not name such a host, and cannot be on one: write the exact
// name to allow it, and the proxy then signs there too.
func AWSCustomerRun(host string) bool {
	if !isAWSDomain(host) {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if slices.Contains(awsCustomerLabels, label) || strings.HasPrefix(label, "s3-website") {
			return true
		}
	}
	return false
}

// awsSigningScheme is how the Authorization header of a SigV4 request starts.
const awsSigningScheme = "AWS4-HMAC-SHA256 Credential="

// otherAWSName is the one of the two names that name is not.
func otherAWSName(name string) string {
	if name == AWSAccessKeyIDName {
		return AWSSecretAccessKeyName
	}
	return AWSAccessKeyIDName
}

// signingIDOK reports whether the placeholder of the access key ID, found only in headers
// (found lists the lower case names of those headers), is where a signed request carries it:
// the Authorization header, over TLS, to a host that is signed for (named in allow at load, and still
// named and not denied: see SigningPatterns). There must be exactly one
// Authorization value, a SigV4 header that has the raw placeholder once, at the start of the
// credential scope. The search finds the placeholder in every encoded form, so a form that is
// not the raw text, in that header or in another, is refused: what is left of the value when
// the raw text is taken out is searched again, and it must have no form of the placeholder.
func (c *Call) signingIDOK(s *SecretSet, e int32, ph string, found []string) bool {
	if !c.TLS || !s.signsAt(c.Host, c.Port) || !c.State.Policy.signCovers(c.Host, c.Port) || len(found) == 0 {
		return false
	}
	for _, name := range found {
		if name != "authorization" {
			return false
		}
	}
	vals := c.Header["authorization"]
	if len(vals) != 1 {
		return false
	}
	v := vals[0]
	if strings.Count(v, ph) != 1 || !strings.HasPrefix(v, awsSigningScheme+ph+"/") {
		return false
	}
	rest := v[:len(awsSigningScheme)] + v[len(awsSigningScheme)+len(ph):]
	left := map[int32]bool{}
	s.scanBytes([]byte(rest), left)
	return !left[e]
}
