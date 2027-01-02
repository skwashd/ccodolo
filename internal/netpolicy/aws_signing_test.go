package netpolicy_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// AWSSigningHosts is the table of IsAWSSigningHost, which picks the hosts of allow that are signed for. The test in
// internal/proxysidecar (TestIron_AWSSigningHostsAreOnlyTheOnesListed) runs a similar list
// through the real iron-proxy.
var AWSSigningHosts = map[string]bool{
	"amazonaws.com":    true,
	"s3.amazonaws.com": true,
	"bedrock-runtime.us-east-1.amazonaws.com": true,
	"a.b.c.amazonaws.com":                     true,
	"amazonaws.com.cn":                        true,
	"s3.cn-north-1.amazonaws.com.cn":          true,
	"bedrock.us-east-1.api.aws":               true,
	"x.api.aws":                               true,
	"api.aws":                                 false,
	"evilamazonaws.com":                       false,
	"amazonaws.com.evil.test":                 false,
	"s3.amazonaws.com.evil.test":              false,
	"xapi.aws":                                false,
	"evilapi.aws":                             false,
	"amazonaws.co":                            false,
	"example.com":                             false,
	"aws.amazon.com":                          false,
	"amazonaws.com.":                          false,
}

func TestIsAWSSigningHost(t *testing.T) {
	for host, want := range AWSSigningHosts {
		if got := netpolicy.IsAWSSigningHost(host); got != want {
			t.Errorf("%s: %v, want %v", host, got, want)
		}
	}
}

func TestSecretSetHoldsTheAWSPairTogether(t *testing.T) {
	id := netpolicy.SecretInput{Name: "AWS_ACCESS_KEY_ID", Value: []byte("AKIAREALVALUE0123456"), Placeholder: []byte("AKIAPLHOLDERQWERTYUI")}
	secret := netpolicy.SecretInput{Name: "AWS_SECRET_ACCESS_KEY", Value: []byte("REALSECRET+abcdefghijklmnopqrstuvwxyz0123456789ABCD"), Placeholder: []byte("PHSECRETabcdefghijklmnopqrstuvwxyzABCDEFGH")}
	if _, err := netpolicy.NewSecretSet([]netpolicy.SecretInput{id, secret}); err != nil {
		t.Fatalf("the pair: %v", err)
	}
	for _, one := range []netpolicy.SecretInput{id, secret} {
		_, err := netpolicy.NewSecretSet([]netpolicy.SecretInput{one})
		if err == nil || !strings.Contains(err.Error(), one.Name) || strings.Contains(err.Error(), string(one.Value)) {
			t.Errorf("%s alone: %v", one.Name, err)
		}
		if err != nil && !strings.Contains(err.Error(), "AWS_") {
			t.Errorf("the error does not name the missing name: %v", err)
		}
	}
}

// The AWS names are never credentials: a credential is swapped at its own hosts, and these are
// signed with. The set refuses one that is marked as a credential, by name.
func TestSecretSetRefusesAnAWSNameAsACredential(t *testing.T) {
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		_, err := netpolicy.NewSecretSet([]netpolicy.SecretInput{{Name: name, Credential: true, Hosts: []string{"s3.amazonaws.com"}, Value: []byte("REALVALUE0123456789"), Placeholder: []byte("PLACEHOLDER0123456789")}})
		if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "REALVALUE") {
			t.Errorf("%s as a credential: %v", name, err)
		}
	}
}

// The proxy signs only at the AWS names that the user wrote in allow, and their wildcards on an AWS
// domain, with the entry's port (443 when it has none) and never at port 80.
func TestSigningPatterns(t *testing.T) {
	p, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "allow", Allow: []string{
		"s3.us-east-1.amazonaws.com", "sts.amazonaws.com:8443", "plain.amazonaws.com:80", "bedrock.us-east-1.api.aws", "example.com", "*.api.aws", "*.eu-west-1.amazonaws.com", "*.example.org",
	}, Hosts: netpolicy.AgentHosts{Observed: true, Always: []string{"bedrock-runtime.us-east-1.amazonaws.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, pat := range netpolicy.SigningPatterns(&p) {
		got = append(got, pat.String())
	}
	want := []string{"s3.us-east-1.amazonaws.com:443", "sts.amazonaws.com:8443", "bedrock.us-east-1.api.aws:443", "*.api.aws:443", "*.eu-west-1.amazonaws.com:443"}
	slices.Sort(got)
	slices.Sort(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("signing patterns = %v, want %v (not the agent's own host, a wildcard that is not on an AWS domain, a plain HTTP entry or a host that is not AWS)", got, want)
	}
}
