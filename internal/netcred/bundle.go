package netcred

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// SourceName is the Source of a variable that the launch adds for a credential
// that came from the host's environment, in the list that the agent gets.
const SourceName = "network.credentials"

// Secret is one value that goes to the proxy sidecar.
type Secret struct {
	Name string
	// Value is the real value, as bytes that Wipe clears.
	Value []byte
	// Placeholder is the text that the agent gets in its place. Every secret that
	// the proxy holds has one.
	Placeholder []byte
	// Credential is true for a name in [network.credentials]: Hosts are where the
	// proxy swaps it, and those hosts are pinned. Any other secret is one that
	// [secrets] fetched, and has no hosts of its own: it is swapped at the hosts
	// that the policy's allow names for the user and at the agent's own hosts
	// (netpolicy.SwapPatterns).
	Credential bool
	Hosts      []string
	// Signing is true for AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY when the proxy holds
	// both: iron-proxy signs AWS requests with them, so no swap hosts apply, and the
	// placeholder has the shape of an AWS key. See netpolicy.SigningPatterns.
	Signing bool
}

// Bundle is what the launch works out about the values: which go to the proxy,
// and what the agent holds in place of each. It holds real values, so it is
// wiped when the load document has been sent.
type Bundle struct {
	// Secrets are the credentials, sorted by name, and then the other secrets
	// that [secrets] fetched, sorted by name. The proxy holds every one of them.
	Secrets []Secret
	// Classic are the names of the credentials whose value starts with "ghp_".
	Classic []string
}

// Wipe clears the values. The strings that the secrets came in as, and the
// host's environment, are not touched: they are Go strings and cannot be
// cleared. They are in this process for as long as they were before.
func (b *Bundle) Wipe() {
	if b == nil {
		return
	}
	for i := range b.Secrets {
		clear(b.Secrets[i].Value)
		clear(b.Secrets[i].Placeholder)
	}
}

// Credentials returns the names and hosts of the credentials.
func (b *Bundle) Credentials() map[string][]string {
	out := map[string][]string{}
	for _, s := range b.Secrets {
		if s.Credential {
			out[s.Name] = s.Hosts
		}
	}
	return out
}

// HeldNames are the names of the secrets that [secrets] fetched, that are not
// credentials, that the proxy holds with no hosts of their own, and that it swaps a
// token for. The AWS key pair is held too, but the proxy signs with it: see SigningNames.
func (b *Bundle) HeldNames() []string {
	var out []string
	for _, s := range b.Secrets {
		if !s.Credential && !s.Signing {
			out = append(out, s.Name)
		}
	}
	return out
}

// SigningNames are the names that the proxy signs AWS requests with, or nil.
func (b *Bundle) SigningNames() []string {
	var out []string
	for _, s := range b.Secrets {
		if s.Signing {
			out = append(out, s.Name)
		}
	}
	return out
}

// ErrSessionToken is what AWS_SESSION_TOKEN from [secrets] gets. The proxy signs AWS requests
// with a key ID and a secret access key, and iron-proxy's static signing has no session token,
// so temporary credentials (from SSO or an assumed role) cannot be held.
var ErrSessionToken = errors.New("the proxy cannot hold a session token, because the signing that it does for AWS takes a key ID and a secret access key and has no session token, so temporary credentials (from SSO or an assumed role) cannot be held")

// Collect works out what goes to the proxy.
//
//   - credentials maps each name in [network.credentials] to its hosts.
//   - passthrough are the names in passthrough_vars. Their values stay in the
//     container, are not given to the proxy and are not searched for. They are
//     here only to be compared with the secrets that the proxy holds.
//   - vars are the secrets that were fetched, and getenv reads the host's
//     environment. A credential's value is the secret of that name, and else the
//     host's variable. A name in credentials that has neither is an error, and
//     config.CheckCredentialValues should have said so before this.
//   - Every other fetched secret that has a value is held by the proxy too, with a
//     placeholder in the container in its place. One with a value shorter than
//     MinValueLen cannot have a safe placeholder, so the launch stops, and so it does
//     for AWS_SESSION_TOKEN (ErrSessionToken). AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY
//     are held together, as signing keys, with placeholders in the shape of AWS keys, and
//     one without the other stops the launch. A secret with an empty value has nothing to
//     hold and is left as it is.
//   - A passthrough name whose value is the same as the value of a secret that the
//     proxy holds would hand the agent the real value, so the launch stops.
//
// Errors name variables and never show a value.
func Collect(credentials map[string][]string, passthrough []string, vars []secrets.Var, getenv func(string) string, src Source) (*Bundle, error) {
	values := map[string][]byte{}
	clearValues := func() {
		for _, v := range values {
			clear(v)
		}
	}
	var names []string
	for name := range credentials {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		v, ok := lookup(name, vars, getenv)
		if !ok || v == "" {
			return nil, fmt.Errorf("[network.credentials] %s has no value to swap", name)
		}
		if len(v) < MinValueLen {
			return nil, fmt.Errorf("[network.credentials] %s: %w", name, ErrShort)
		}
		values[name] = []byte(v)
	}
	// The secrets that [secrets] fetched and that are not credentials.
	var heldNames, short, signed []string
	for _, v := range vars {
		if _, isCred := credentials[v.Name]; isCred || v.Value == "" {
			continue
		}
		if slices.Contains(heldNames, v.Name) {
			continue
		}
		switch {
		case v.Name == config.AWSSessionTokenVar:
			signed = append(signed, v.Name)
		case len(v.Value) < MinValueLen:
			short = append(short, v.Name)
		default:
			heldNames = append(heldNames, v.Name)
			values[v.Name] = []byte(v.Value)
		}
	}
	if len(signed) > 0 {
		slices.Sort(signed)
		clearValues()
		return nil, fmt.Errorf("[secrets] has %s: %w. The way out that exists today is to take every AWS_ name that signs (AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN) out of the secrets source and put them in passthrough_vars: the container then holds the real values, as it does without [network], and the proxy gives them no protection. Holding the key pair alone does not help, because AWS refuses a request that is signed with temporary keys and sent without the token. Other AWS names, such as AWS_BEARER_TOKEN_BEDROCK, which is sent as a bearer token, are not stopped",
			strings.Join(signed, ", "), ErrSessionToken)
	}
	// The key pair goes together: the proxy signs with both.
	if hasID, hasSecret := slices.Contains(heldNames, netpolicy.AWSAccessKeyIDName), slices.Contains(heldNames, netpolicy.AWSSecretAccessKeyName); hasID != hasSecret {
		clearValues()
		if hasID {
			return nil, awsPairError(netpolicy.AWSAccessKeyIDName)
		}
		return nil, awsPairError(netpolicy.AWSSecretAccessKeyName)
	}
	if len(short) > 0 {
		slices.Sort(short)
		clearValues()
		return nil, fmt.Errorf("[secrets] has %s, with a value shorter than %d characters. %s too short to be given a replacement token that no other text could be mistaken for, and the real value must not go into the container. If %s not a secret, such as a port or a region, put %s in [environment] and take %s out of the secrets source. Otherwise give it a longer value",
			strings.Join(short, ", "), MinValueLen, pronoun(len(short), "It is", "They are"), pronoun(len(short), "it is", "they are"), pronoun(len(short), "it", "them"), pronoun(len(short), "it", "them"))
	}
	slices.Sort(heldNames)
	// With the key pair held, a session token in the container would be the real one next to a
	// placeholder key, which AWS refuses. Say so here and not at the first call.
	if slices.Contains(heldNames, netpolicy.AWSAccessKeyIDName) && slices.Contains(passthrough, config.AWSSessionTokenVar) && getenv(config.AWSSessionTokenVar) != "" {
		clearValues()
		return nil, fmt.Errorf("[secrets] holds AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, and %s is in passthrough_vars: %w. The token would go with a placeholder key and AWS would refuse it. Take %s out of passthrough_vars, or put all three AWS_ names in passthrough_vars", config.AWSSessionTokenVar, ErrSessionToken, config.AWSSessionTokenVar)
	}
	// A credential is swapped only at its own hosts. Another secret with the same value
	// is swapped at every host that allow names, so the credential's limit would mean
	// nothing. Stop, and name both.
	for _, h := range heldNames {
		for _, c := range names {
			if string(values[c]) == string(values[h]) {
				clearValues()
				return nil, fmt.Errorf("[network.credentials] %s and %s from [secrets] have the same value. %s is swapped only at its own hosts, and %s at every host in allow, so the first limit would mean nothing: remove one of them", c, h, c, h)
			}
		}
	}
	phs, err := Distinct(values, src)
	if err != nil {
		clearValues()
		return nil, err
	}
	// A passthrough value that is also a secret that the proxy holds hands the agent
	// the real value. Stop here, on the host, and name both. The values are compared
	// and never shown. A name that is a credential is stopped by the config, and one
	// that is a fetched secret when the secrets are fetched, so this is for another
	// name with the same value.
	for _, n := range passthrough {
		pv := getenv(n)
		if pv == "" {
			continue
		}
		if _, isCred := credentials[n]; isCred {
			continue
		}
		for _, held := range slices.Sorted(maps.Keys(values)) {
			if held != n && string(values[held]) == pv {
				clearValues()
				return nil, fmt.Errorf("%s is in passthrough_vars and has the same value as %s, which the proxy holds. passthrough_vars puts the real value in the container, which would hand the agent what %s keeps from it: remove one of them", n, held, held)
			}
		}
	}
	b := &Bundle{}
	for _, name := range names {
		b.Secrets = append(b.Secrets, Secret{
			Name: name, Value: values[name], Credential: true, Placeholder: phs[name],
			Hosts: slices.Clone(credentials[name]),
		})
		if IsClassicGitHubToken(values[name]) {
			b.Classic = append(b.Classic, name)
		}
	}
	for _, name := range heldNames {
		b.Secrets = append(b.Secrets, Secret{Name: name, Value: values[name], Placeholder: phs[name], Signing: netpolicy.IsAWSKeyPairName(name)})
	}
	return b, nil
}

func pronoun(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func lookup(name string, vars []secrets.Var, getenv func(string) string) (string, bool) {
	for _, v := range vars {
		if v.Name == name && v.Value != "" {
			return v.Value, true
		}
	}
	if v := getenv(name); v != "" {
		return v, true
	}
	return "", false
}

// AgentVars returns the variables that the agent container gets: vars, with the
// value of each secret that the proxy holds replaced by its placeholder, and a
// variable added for each credential that came from the host's environment. The
// placeholder is not a secret. The real value of a secret that the proxy holds is
// in none of them, whatever it came from, and the result is what is handed to the
// runtime's CLI. A variable with an empty value is left as it is. With nothing held
// it is vars itself.
func (b *Bundle) AgentVars(vars []secrets.Var) []secrets.Var {
	held := map[string]string{}
	for _, s := range b.Secrets {
		held[s.Name] = string(s.Placeholder)
	}
	if len(held) == 0 {
		return vars
	}
	out := make([]secrets.Var, 0, len(vars)+len(held))
	done := map[string]bool{}
	for _, v := range vars {
		if ph, ok := held[v.Name]; ok {
			if done[v.Name] {
				continue
			}
			v.Value = ph
			done[v.Name] = true
		}
		out = append(out, v)
	}
	for _, s := range b.Secrets {
		if s.Credential && !done[s.Name] {
			out = append(out, secrets.Var{Name: s.Name, Value: string(s.Placeholder), Source: SourceName})
		}
	}
	return out
}
