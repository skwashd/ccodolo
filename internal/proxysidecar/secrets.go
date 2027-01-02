package proxysidecar

import (
	"fmt"
	"unsafe"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// swapPlan is what the proxy makes from the secrets of a load document: the set
// that the decision service searches with, the swaps that iron-proxy is
// configured with, and the environment that iron-proxy is started with so that
// it can read the real values.
type swapPlan struct {
	set   *netpolicy.SecretSet
	swaps []Swap
	// env is NAME=value entries, with the real values. The text of each entry is
	// the bytes of buf, so wipe clears it. iron-proxy gets its own copy when it
	// starts, which cannot be cleared from here.
	env  []string
	bufs [][]byte
}

// wipe clears the buffers behind env.
func (p *swapPlan) wipe() {
	for _, b := range p.bufs {
		clear(b)
	}
}

// planSwaps checks the secrets of a load document against the policy, and makes
// the plan. Errors name variables and never show a value. With no secrets the
// plan is empty and its set is nil, so a launch without them behaves as before.
func planSwaps(pol *netpolicy.Policy, secrets []proxywire.SecretValue) (*swapPlan, error) {
	if err := proxywire.CheckSecrets(pol, secrets); err != nil {
		return nil, err
	}
	if len(secrets) == 0 {
		return &swapPlan{}, nil
	}
	hosts := map[string][]string{}
	for _, c := range pol.Credentials {
		hosts[c.Name] = c.Hosts
	}
	byName := map[string]proxywire.SecretValue{}
	var in []netpolicy.SecretInput
	for _, s := range secrets {
		byName[s.Name] = s
		in = append(in, netpolicy.SecretInput{
			Name: s.Name, Value: s.Value, Credential: s.Credential, Placeholder: s.Placeholder, Hosts: hosts[s.Name],
		})
	}
	set, err := netpolicy.NewSecretSet(in)
	if err != nil {
		return nil, fmt.Errorf("the secrets were refused: %w", err)
	}
	p := &swapPlan{set: set}
	// The order of the policy's credentials is the order of the variables, so the
	// same policy always gives the same config.
	for i, c := range pol.Credentials {
		s := byName[c.Name]
		name := SwapVar(i)
		buf := make([]byte, 0, len(name)+1+len(s.Value))
		buf = append(buf, name...)
		buf = append(buf, '=')
		buf = append(buf, s.Value...)
		p.bufs = append(p.bufs, buf)
		p.env = append(p.env, unsafe.String(&buf[0], len(buf)))
		p.swaps = append(p.swaps, Swap{Var: name, Placeholder: string(s.Placeholder), Hosts: c.Hosts})
	}
	return p, nil
}
