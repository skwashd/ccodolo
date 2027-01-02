package netcred

import (
	"fmt"
	"maps"
	"slices"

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
	// Credential is true for a name in [network.credentials]. Placeholder is the
	// text that the agent gets, and Hosts are where the proxy swaps it.
	Credential  bool
	Placeholder []byte
	Hosts       []string
}

// Bundle is what the launch works out about the values: which go to the proxy,
// and what the agent holds in place of the credentials. It holds real values,
// so it is wiped when the load document has been sent.
type Bundle struct {
	// Secrets are the credentials, sorted by name, and then the values that were
	// passed in, sorted by name. Values under MinValueLen are not in it.
	Secrets []Secret
	// Ignored are the names of the passed in values that were too short to
	// search for.
	Ignored []string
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

// Collect works out what goes to the proxy.
//
//   - credentials maps each name in [network.credentials] to its hosts.
//   - passthrough are the names in passthrough_vars.
//   - vars are the secrets that were fetched, and getenv reads the host's
//     environment. A credential's value is the secret of that name, and else the
//     host's variable. A name in credentials that has neither is an error, and
//     config.CheckCredentialValues should have said so before this.
//   - The values that go in alongside are every secret that is not a credential,
//     and every name in passthrough that is set and is not a credential.
//
// Errors name a variable and never show a value.
func Collect(credentials map[string][]string, passthrough []string, vars []secrets.Var, getenv func(string) string, src Source) (*Bundle, error) {
	values := map[string][]byte{}
	var names []string
	for name := range credentials {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		v, ok := lookup(name, vars, getenv)
		if !ok || v == "" {
			return nil, fmt.Errorf("%s has no value to swap", name)
		}
		if len(v) < MinValueLen {
			return nil, fmt.Errorf("%s: %w", name, ErrShort)
		}
		values[name] = []byte(v)
	}
	phs, err := Distinct(values, src)
	if err != nil {
		for _, v := range values {
			clear(v)
		}
		return nil, err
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
	// The values that were passed in.
	passed := map[string]string{}
	for _, v := range vars {
		if _, isCred := credentials[v.Name]; !isCred && v.Value != "" {
			passed[v.Name] = v.Value
		}
	}
	for _, name := range passthrough {
		if _, isCred := credentials[name]; isCred {
			continue
		}
		if v := getenv(name); v != "" {
			passed[name] = v
		}
	}
	// A credential and a passed in value with the same bytes contradict each other:
	// one asks for a placeholder and the other hands the agent the real value. Stop
	// here, on the host, and name both. The values are compared and never shown.
	for _, n := range slices.Sorted(maps.Keys(passed)) {
		for _, c := range names {
			if string(values[c]) == passed[n] {
				for _, v := range values {
					clear(v)
				}
				return nil, fmt.Errorf("%s is in [network.credentials] and %s is passed through with the same value. One would give the agent a placeholder and the other the real value: remove one of them", c, n)
			}
		}
	}
	pnames := make([]string, 0, len(passed))
	for n := range passed {
		pnames = append(pnames, n)
	}
	slices.Sort(pnames)
	for _, n := range pnames {
		if len(passed[n]) < MinValueLen {
			b.Ignored = append(b.Ignored, n)
			continue
		}
		b.Secrets = append(b.Secrets, Secret{Name: n, Value: []byte(passed[n])})
	}
	return b, nil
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
// value of each credential replaced by its placeholder, and a variable added for
// each credential that came from the host's environment. The placeholder is
// not a secret. The real value of a credential is in none of them, whatever it
// came from, and the result is what is handed to the runtime's CLI. With no
// credentials it is vars itself.
func (b *Bundle) AgentVars(vars []secrets.Var) []secrets.Var {
	creds := map[string]string{}
	for _, s := range b.Secrets {
		if s.Credential {
			creds[s.Name] = string(s.Placeholder)
		}
	}
	if len(creds) == 0 {
		return vars
	}
	out := make([]secrets.Var, 0, len(vars)+len(creds))
	done := map[string]bool{}
	for _, v := range vars {
		if ph, ok := creds[v.Name]; ok {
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

// PassedNames are the names of the values that were passed in and are searched
// for: not the credentials, and not the ones that were too short.
func (b *Bundle) PassedNames() []string {
	var out []string
	for _, s := range b.Secrets {
		if !s.Credential {
			out = append(out, s.Name)
		}
	}
	return out
}
