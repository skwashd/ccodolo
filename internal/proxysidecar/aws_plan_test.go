package proxysidecar

import (
	"net/netip"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// The AWS pair is signed with and not swapped: the config has an aws_auth transform after the
// secrets transform, with the two variables and the hosts of netpolicy.SigningPatterns, and
// iron-proxy reads the real values from its environment like any other.
func TestConfigGoldenAWSSigning(t *testing.T) {
	p := ConfigParams{
		InsideIP: netip.MustParseAddr("10.77.0.2"), Ports: DefaultPorts(),
		CACert: "/run/ccodolo/ca.crt", CAKey: "/run/ccodolo/ca.key", DecisionSocket: "/run/ccodolo/decision.sock",
		Swaps: []Swap{{Var: SwapVar(2), Placeholder: "PLACEHOLDER-npm-GGGGHHHHIIII", Patterns: []netpolicy.Pattern{{Host: "registry.npmjs.org", Port: 443}}}},
		AWS:   &AWSSign{KeyIDVar: SwapVar(0), SecretVar: SwapVar(1), Patterns: []netpolicy.Pattern{{Host: "s3.us-east-1.amazonaws.com", Port: 443}, {Host: "sts.amazonaws.com", Port: 8443}}},
	}
	b, err := BuildConfig(p).Marshal()
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "iron-proxy-aws.json", b)
	s := string(b)
	// The order is the decision service, the swap, and then the signing.
	g, sw, aw := strings.Index(s, `"name": "grpc"`), strings.Index(s, `"name": "secrets"`), strings.Index(s, `"name": "aws_auth"`)
	if g < 0 || g >= sw || sw >= aw {
		t.Errorf("the order of the transforms is wrong: grpc %d, secrets %d, aws_auth %d", g, sw, aw)
	}
	// The rules are the exact hosts, each with its port, and no wildcard.
	awCfg := s[strings.Index(s, `"name": "aws_auth"`):]
	for _, want := range []string{`"host": "s3.us-east-1.amazonaws.com"`, `"host": "sts.amazonaws.com"`, "8443"} {
		if !strings.Contains(awCfg, want) {
			t.Errorf("no rule with %s", want)
		}
	}
	if strings.Contains(awCfg, "*") || strings.Contains(awCfg, "?") {
		t.Error("a wildcard in the aws_auth rules")
	}
	// With no host, there is no transform.
	p.AWS = &AWSSign{KeyIDVar: SwapVar(0), SecretVar: SwapVar(1)}
	if b, _ = BuildConfig(p).Marshal(); strings.Contains(string(b), "aws_auth") {
		t.Error("aws_auth with no host to sign for")
	}
	// Without the pair there is no aws_auth.
	p.AWS = nil
	b, _ = BuildConfig(p).Marshal()
	if strings.Contains(string(b), "aws_auth") {
		t.Error("aws_auth without the pair")
	}
}

func awsSecrets() []proxywire.SecretValue {
	return []proxywire.SecretValue{
		{Name: "NPM_TOKEN", Value: []byte("real-npm-0123456789"), Placeholder: []byte("placeholder-npm-QWERTYUI")},
		{Name: "AWS_ACCESS_KEY_ID", Value: []byte("AKIAREALVALUE0123456"), Placeholder: []byte("AKIAPLHOLDERQWERTYUI")},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: []byte("REALSECRET+abcdefghijklmnopqrstuvwxyz0123456789ABCD"), Placeholder: []byte("PHSECRETabcdefghijklmnopqrstuvwxyzABCDEFGH")},
	}
}

func TestPlanSwapsSignsWithTheAWSPairAndSwapsNothingForIt(t *testing.T) {
	pol, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"registry.npmjs.org", "s3.us-east-1.amazonaws.com"}, Hosts: netpolicy.AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := planSwaps(&pol, awsSecrets())
	if err != nil {
		t.Fatal(err)
	}
	defer plan.wipe()
	if plan.aws == nil || plan.aws.KeyIDVar != SwapVar(0) || plan.aws.SecretVar != SwapVar(1) {
		t.Fatalf("aws = %+v", plan.aws)
	}
	// One swap, for the npm token, with the third variable.
	if len(plan.swaps) != 1 || plan.swaps[0].Var != SwapVar(2) || len(plan.env) != 3 {
		t.Fatalf("%d swaps %+v, %d variables", len(plan.swaps), plan.swaps, len(plan.env))
	}
	if !strings.HasPrefix(plan.env[0], SwapVar(0)+"=AKIAREAL") || !strings.HasPrefix(plan.env[1], SwapVar(1)+"=REALSECRET") {
		t.Error("the variables are not the key ID and the secret access key")
	}
	if plan.set.Len() != 3 {
		t.Errorf("the set searches for %d secrets", plan.set.Len())
	}
	if len(plan.aws.Patterns) != 1 || plan.aws.Patterns[0] != (netpolicy.Pattern{Host: "s3.us-east-1.amazonaws.com", Port: 443}) {
		t.Errorf("signing hosts = %+v", plan.aws.Patterns)
	}
	// With only the pair, and nowhere to swap, the config still signs.
	plan2, err := planSwaps(&pol, awsSecrets()[1:])
	if err != nil {
		t.Fatal(err)
	}
	defer plan2.wipe()
	if plan2.aws == nil || len(plan2.swaps) != 0 {
		t.Errorf("only the pair: aws %+v, %d swaps", plan2.aws, len(plan2.swaps))
	}
	// An AWS host that allow does not name, a wildcard host and a host with no AWS name are not
	// signing hosts: with none, nothing is signed, the values are not given to iron-proxy, and the
	// placeholders are still refused.
	noAWS, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "allow", Allow: []string{"registry.npmjs.org", "example.com"}, Hosts: netpolicy.AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	plan3, err := planSwaps(&noAWS, awsSecrets())
	if err != nil {
		t.Fatal(err)
	}
	defer plan3.wipe()
	if plan3.aws != nil || len(plan3.env) != 1 || plan3.set.Len() != 3 {
		t.Errorf("no signing host: aws %+v, %d variables, %d searched", plan3.aws, len(plan3.env), plan3.set.Len())
	}
	// One of the pair is refused, by name.
	_, err = planSwaps(&pol, awsSecrets()[:2])
	if err == nil || !strings.Contains(err.Error(), "AWS_SECRET_ACCESS_KEY") || strings.Contains(err.Error(), "REALSECRET") || strings.Contains(err.Error(), "AKIAREAL") {
		t.Errorf("one of the pair: %v", err)
	}
	// The sidecar does not take a pair that the host would not.
	if err := proxywire.CheckSecrets(&pol, awsSecrets()[:2]); err == nil || !strings.Contains(err.Error(), "AWS_SECRET_ACCESS_KEY") {
		t.Errorf("CheckSecrets with one of the pair: %v", err)
	}
}

// A load document that marks an AWS name as a credential, or a policy that lists one, is refused
// by the sidecar itself, and not only by the host's config check.
func TestCheckSecretsRefusesAnAWSNameAsACredential(t *testing.T) {
	pol, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: []string{"s3.us-east-1.amazonaws.com"}, Hosts: netpolicy.AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		secrets := append(awsSecrets()[1:], proxywire.SecretValue{Name: "AWS_SESSION_TOKEN", Value: []byte("session-token-0123456789"), Placeholder: []byte("placeholder-session-QWERT")})
		for i := range secrets {
			if secrets[i].Name == name {
				secrets[i].Credential = true
			}
		}
		for _, check := range []func() error{
			func() error { return proxywire.CheckSecrets(&pol, secrets) },
			func() error { _, err := planSwaps(&pol, secrets); return err },
		} {
			if err := check(); err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "REALSECRET") || strings.Contains(err.Error(), "AKIAREAL") {
				t.Errorf("%s marked as a credential: %v", name, err)
			}
		}
	}
	// A policy that lists one as a credential.
	for _, name := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN"} {
		bad := pol
		bad.Credentials = []netpolicy.Credential{{Name: name, Hosts: []string{"s3.us-east-1.amazonaws.com"}}}
		if err := proxywire.CheckSecrets(&bad, awsSecrets()[1:]); err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("a policy credential %s: %v", name, err)
		}
	}
}
