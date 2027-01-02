package proxywire

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// SecretValue is one secret in the load document. It holds a real value, so
// like the CA key it is never written to a file, argv or the environment: the
// document goes on the standard input of "load", built from byte slices that
// the host clears afterwards.
//
// A credential is a name in [network.credentials]. Its hosts are in the policy,
// and only there, and they are pinned to it. Every other secret is a value that
// [secrets] fetched: the proxy holds it, the agent has a placeholder in its
// place, and the proxy swaps it at the hosts that the user allowed and at the agent's own hosts
// (netpolicy.SwapPatterns). The values of passthrough_vars are not here: the
// agent holds the real ones and the proxy does not look for them.
type SecretValue struct {
	Name       string `json:"name"`
	Credential bool   `json:"credential,omitempty"`
	// Value is the real value, in base64 on the wire.
	Value []byte `json:"value"`
	// Placeholder is what the agent holds in its place. It is not secret. Every secret
	// has one.
	Placeholder []byte `json:"placeholder,omitempty"`
}

// EncodeLoadSecrets is EncodeLoad with the secrets of the session. With none it
// is EncodeLoad. The values go into the document through base64 appended to a
// byte slice, so nothing of them is in a string, but the document is as
// clearable as the CA's key is: json.Marshal of the rest copies through its own
// buffer. The caller clears the result.
func EncodeLoadSecrets(req LoadRequest, caKey []byte, secrets []SecretValue) ([]byte, error) {
	if len(secrets) == 0 {
		return EncodeLoad(req, caKey)
	}
	wire := struct {
		Kind      string          `json:"kind"`
		Version   int             `json:"version"`
		Project   string          `json:"project"`
		Policy    json.RawMessage `json:"policy"`
		InsideIP  string          `json:"inside_ip"`
		OutsideIP string          `json:"outside_ip,omitempty"`
		Ports     []int           `json:"ports,omitempty"`
		CACert    string          `json:"ca_cert"`
		CAKey     json.RawMessage `json:"ca_key"`
		Lists     *blocklist.Ref  `json:"lists,omitempty"`
		JudgeKey  json.RawMessage `json:"judge_key,omitempty"`
		MaxConns  int             `json:"max_connections,omitempty"`
		Secrets   json.RawMessage `json:"secrets"`
	}{
		Kind: KindLoad, Version: Version, Project: req.Project, Policy: req.Policy,
		InsideIP: req.InsideIP, OutsideIP: req.OutsideIP, Ports: req.Ports,
		CACert: req.CACert, CAKey: quoteBytes(caKey), Lists: req.Lists, Secrets: encodeSecrets(secrets),
		JudgeKey: encodeJudgeKey(req.JudgeKey), MaxConns: req.MaxConnections,
	}
	out, err := json.Marshal(wire)
	clear(wire.CAKey)
	clear(wire.Secrets)
	clear(wire.JudgeKey)
	return out, err
}

func encodeSecrets(vals []SecretValue) json.RawMessage {
	b := []byte{'['}
	for i, v := range vals {
		if i > 0 {
			b = append(b, ',')
		}
		name, _ := json.Marshal(v.Name)
		b = append(b, `{"name":`...)
		b = append(b, name...)
		if v.Credential {
			b = append(b, `,"credential":true`...)
		}
		b = append(b, `,"value":"`...)
		b = base64.StdEncoding.AppendEncode(b, v.Value)
		b = append(b, '"')
		if len(v.Placeholder) > 0 {
			b = append(b, `,"placeholder":"`...)
			b = base64.StdEncoding.AppendEncode(b, v.Placeholder)
			b = append(b, '"')
		}
		b = append(b, '}')
	}
	return append(b, ']')
}

// Clear clears the values of a list of secrets.
func Clear(secrets []SecretValue) {
	for i := range secrets {
		clear(secrets[i].Value)
		clear(secrets[i].Placeholder)
	}
}

// CheckSecrets is the refusals of "load" that depend on the policy and the
// names of the secrets, and not on a value: every secret has a placeholder,
// every credential of the policy has a secret of that name, and no secret says
// it is a credential that the policy does not list. It names variables only. The proxy
// calls it when it loads, and the host calls it before the sidecars start.
func CheckSecrets(pol *netpolicy.Policy, secrets []SecretValue) error {
	creds := map[string]bool{}
	seen := map[string]bool{}
	for _, s := range secrets {
		if s.Name == "" {
			return errors.New("a secret has no name")
		}
		if seen[s.Name] {
			return fmt.Errorf("the secret %s is in the settings twice", s.Name)
		}
		seen[s.Name] = true
		if s.Credential && netpolicy.IsAWSSigningName(s.Name) {
			return fmt.Errorf("the secret %s is marked as a credential, and a credential is swapped: the AWS names are signed with and are never credentials", s.Name)
		}
		if len(s.Placeholder) == 0 {
			return fmt.Errorf("the secret %s has no placeholder, and the agent must not be given the real value", s.Name)
		}
		if s.Credential {
			creds[s.Name] = true
		}
	}
	// The two AWS names go together: the proxy signs with the pair or not at all.
	if seen[netpolicy.AWSAccessKeyIDName] != seen[netpolicy.AWSSecretAccessKeyName] {
		missing := netpolicy.AWSSecretAccessKeyName
		if seen[netpolicy.AWSSecretAccessKeyName] {
			missing = netpolicy.AWSAccessKeyIDName
		}
		return fmt.Errorf("the settings have one of the AWS names that the proxy signs with and not %s", missing)
	}
	var names []string
	for _, c := range pol.Credentials {
		names = append(names, c.Name)
		if netpolicy.IsAWSSigningName(c.Name) {
			return fmt.Errorf("the policy has a credential %s, and the AWS names are signed with and are never credentials", c.Name)
		}
		if !creds[c.Name] {
			return fmt.Errorf("the policy has a credential %s, and the settings have no value for it", c.Name)
		}
		for _, h := range c.Hosts {
			if !pol.AllowsHost(h) {
				return fmt.Errorf("the credential %s goes to %s, which is not in allow, so the request that carries it would be refused", c.Name, h)
			}
		}
	}
	for name := range creds {
		if !slices.Contains(names, name) {
			return fmt.Errorf("the settings have a credential %s that the policy does not list", name)
		}
	}
	return nil
}
