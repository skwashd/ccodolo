package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"sort"
	"strings"
	"time"
)

// fakeDocker is a stand in for a Docker server that keeps state: the networks
// and containers that were made, who is on which network, and the addresses. It
// answers each call that a network session makes, and it refuses the way Docker
// does when something is wrong: a network that still has containers cannot be
// removed, a container cannot join a network of one that is not running, and a
// missing network or container is an error. So a cleanup that goes in the wrong
// order, or leaves something, shows.
type fakeDocker struct {
	version string
	calls   []Invocation
	// stdins are copies of the standard input of each call, in call order.
	stdins [][]byte

	networks   map[string]*fakeNet
	containers map[string]*fakeCtr
	other      []string // the subnets of networks that are not ours
	nextOut    int

	// failFrom, when above zero, makes call number failFrom, and every call
	// after it except a removal, fail. cancelAt cancels the context at that call.
	failFrom, cancelAt int
	cancel             context.CancelFunc
	// alter changes what a network inspect says about the agent's network.
	alter func(n *fakeNet)
	// proxyReply and gatewayReply are what "load" prints.
	proxyReply, gatewayReply string
	// putAtFirst makes a container take the network's first address.
	putAtFirst bool
}

type fakeNet struct {
	name     string
	internal bool
	subnet   string
	opts     map[string]string
	ipv6     bool
	driver   string
	// members maps a container name to its address.
	members map[string]string
}

type fakeCtr struct {
	name    string
	args    []string
	running bool
	nets    map[string]string // network name to address
	joined  string            // the container whose network this one is in
}

func newFakeDocker() *fakeDocker {
	return &fakeDocker{
		version: "28.1.0", networks: map[string]*fakeNet{}, containers: map[string]*fakeCtr{},
		other: []string{"172.17.0.0/16"}, nextOut: 2,
		proxyReply:   `{"version":1,"warnings":["a host is private"],"https_ports":[8443]}`,
		gatewayReply: `{"version":1,"host_key":"ssh-ed25519 AAAAgatewayhostkey","signing_key":"ssh-ed25519 AAAAsigning"}`,
	}
}

func (f *fakeDocker) backend() Backend {
	return Backend{Runtime: RuntimeDocker, Run: f.run, Sleep: func(context.Context, time.Duration) error { return nil }}
}

func flagValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

// kind names a call for the tests: its first words, and for run the container.
func (f *fakeDocker) kind(args []string) string {
	switch {
	case len(args) >= 2 && args[0] == "network":
		return "network " + args[1]
	case len(args) >= 2 && args[0] == "container":
		return "container " + args[1]
	case len(args) > 0 && args[0] == "run":
		if n := flagValue(args, "--name"); n != "" {
			return "run " + n
		}
	}
	if len(args) > 0 {
		return args[0]
	}
	return ""
}

func isRemoval(args []string) bool {
	return (len(args) >= 2 && args[0] == "rm" && args[1] == "--force") || (len(args) >= 2 && args[0] == "network" && args[1] == "rm")
}

func (f *fakeDocker) run(ctx context.Context, inv Invocation) ([]byte, error) {
	f.calls = append(f.calls, inv)
	f.stdins = append(f.stdins, append([]byte(nil), inv.Stdin...))
	n := len(f.calls)
	if f.cancelAt == n && f.cancel != nil {
		f.cancel()
		return nil, ctx.Err()
	}
	if f.failFrom > 0 && n >= f.failFrom && !isRemoval(inv.Args) {
		return nil, &CLIError{What: what(inv.Args), Err: errors.New("exit status 1"), Stderr: "boom"}
	}
	args := inv.Args
	switch {
	case len(args) >= 1 && args[0] == "version":
		return []byte(f.version + "\n"), nil
	case len(args) >= 2 && args[0] == "network" && args[1] == "ls":
		if len(args) > 2 && args[2] == "--format" {
			return []byte("other1\n"), nil
		}
		return nil, nil
	case len(args) >= 2 && args[0] == "network" && args[1] == "create":
		return f.networkCreate(args)
	case len(args) >= 2 && args[0] == "network" && args[1] == "inspect":
		return f.networkInspect(args[2:])
	case len(args) >= 2 && args[0] == "network" && args[1] == "connect":
		return f.networkConnect(args[2:])
	case len(args) >= 2 && args[0] == "network" && args[1] == "rm":
		return f.networkRm(args[2])
	case len(args) >= 1 && args[0] == "run":
		return f.runContainer(args)
	case len(args) >= 2 && args[0] == "container" && args[1] == "inspect":
		return f.containerInspect(args[2])
	case len(args) >= 2 && args[0] == "rm" && args[1] == "--force":
		if c := f.containers[args[2]]; c != nil {
			for nn := range c.nets {
				delete(f.networks[nn].members, c.name)
			}
		}
		delete(f.containers, args[2])
		return nil, nil
	case len(args) >= 1 && args[0] == "exec":
		return f.exec(args)
	}
	return nil, fmt.Errorf("the fake docker does not know %v", args)
}

func (f *fakeDocker) networkCreate(args []string) ([]byte, error) {
	name := args[len(args)-1]
	if f.networks[name] != nil {
		return nil, errors.New("network with name " + name + " already exists")
	}
	n := &fakeNet{name: name, driver: "bridge", opts: map[string]string{}, members: map[string]string{}, subnet: "172.18.0.0/16"}
	for i, a := range args {
		switch a {
		case "--internal":
			n.internal = true
		case "--subnet":
			n.subnet = args[i+1]
		case "-o":
			k, v, _ := strings.Cut(args[i+1], "=")
			n.opts[k] = v
		}
	}
	f.networks[name] = n
	return []byte("id\n"), nil
}

func (f *fakeDocker) networkInspect(names []string) ([]byte, error) {
	var out []map[string]any
	for _, name := range names {
		if name == "other1" {
			out = append(out, map[string]any{"Name": "bridge", "Driver": "bridge", "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": f.other[0]}}}})
			continue
		}
		n := f.networks[name]
		if n == nil {
			return nil, errors.New("Error: No such network: " + name)
		}
		view := *n
		if f.alter != nil && strings.HasSuffix(name, "-in") {
			c := *n
			c.opts = map[string]string{}
			for k, v := range n.opts {
				c.opts[k] = v
			}
			f.alter(&c)
			view = c
		}
		members := map[string]any{}
		for cn, ip := range view.members {
			members["id-"+cn] = map[string]string{"Name": cn, "IPv4Address": ip + "/24"}
		}
		if f.putAtFirst && strings.HasSuffix(name, "-in") {
			p := netip.MustParsePrefix(view.subnet)
			members["id-intruder"] = map[string]string{"Name": "intruder", "IPv4Address": nextAddr(p.Addr()).String() + "/24"}
		}
		out = append(out, map[string]any{
			"Name": view.name, "Driver": view.driver, "Internal": view.internal, "EnableIPv6": view.ipv6,
			"Options": view.opts, "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": view.subnet}}},
			"Containers": members,
		})
	}
	return json.Marshal(out)
}

func nextAddr(a netip.Addr) netip.Addr { return a.Next() }

// address gives container name an address on network n: the one asked for, or
// the next free one from .2, or from .10 on the first network that Docker
// keeps the low ones on.
func (f *fakeDocker) address(n *fakeNet, want string) (string, error) {
	if want != "" {
		for _, ip := range n.members {
			if ip == want {
				return "", errors.New("Address already in use")
			}
		}
		return want, nil
	}
	p := netip.MustParsePrefix(n.subnet)
	a := p.Masked().Addr()
	for range 4 {
		a = a.Next()
	}
	// from .4, which is past the fixed ones
	for {
		taken := false
		for _, ip := range n.members {
			if ip == a.String() {
				taken = true
			}
		}
		if !taken {
			return a.String(), nil
		}
		a = a.Next()
	}
}

func (f *fakeDocker) networkConnect(args []string) ([]byte, error) {
	ip := ""
	if len(args) >= 4 && args[0] == "--ip" {
		ip, args = args[1], args[2:]
	}
	n, c := f.networks[args[0]], f.containers[args[1]]
	if n == nil || c == nil {
		return nil, errors.New("no such network or container")
	}
	addr, err := f.address(n, ip)
	if err != nil {
		return nil, err
	}
	n.members[c.name] = addr
	c.nets[n.name] = addr
	return nil, nil
}

func (f *fakeDocker) networkRm(name string) ([]byte, error) {
	n := f.networks[name]
	if n == nil {
		return nil, errors.New("Error: No such network: " + name)
	}
	if len(n.members) > 0 {
		return nil, errors.New("error while removing network: network " + name + " has active endpoints")
	}
	delete(f.networks, name)
	return nil, nil
}

func (f *fakeDocker) runContainer(args []string) ([]byte, error) {
	name := flagValue(args, "--name")
	if f.containers[name] != nil {
		return nil, errors.New("the container name " + name + " is already in use")
	}
	c := &fakeCtr{name: name, args: args, running: true, nets: map[string]string{}}
	netArg := flagValue(args, "--network")
	switch {
	case strings.HasPrefix(netArg, "container:"):
		other := f.containers[strings.TrimPrefix(netArg, "container:")]
		if other == nil || !other.running {
			return nil, errors.New("cannot join the network of a container that is not running")
		}
		for _, bad := range []string{"--dns", "--publish", "--hostname"} {
			if flagValue(args, bad) != "" {
				return nil, errors.New("conflicting options: " + bad + " and the network mode")
			}
		}
		c.joined = other.name
	default:
		n := f.networks[netArg]
		if n == nil {
			return nil, errors.New("network " + netArg + " not found")
		}
		addr, err := f.address(n, flagValue(args, "--ip"))
		if err != nil {
			return nil, err
		}
		n.members[name] = addr
		c.nets[netArg] = addr
	}
	// A run without -d is the container that adds addresses: it ends.
	detached := false
	for _, a := range args {
		if a == "-d" {
			detached = true
		}
	}
	if !detached {
		if c.nets != nil {
			for nn := range c.nets {
				delete(f.networks[nn].members, name)
			}
		}
		return []byte("added\n"), nil
	}
	f.containers[name] = c
	return []byte("id\n"), nil
}

func (f *fakeDocker) containerInspect(name string) ([]byte, error) {
	c := f.containers[name]
	if c == nil {
		return nil, errors.New("Error: No such container: " + name)
	}
	nets := map[string]any{}
	for nn, ip := range c.nets {
		nets[nn] = map[string]string{"IPAddress": ip}
	}
	return json.Marshal([]map[string]any{{
		"State": map[string]any{"Running": c.running, "Status": "running"}, "NetworkSettings": map[string]any{"Networks": nets},
	}})
}

func (f *fakeDocker) exec(args []string) ([]byte, error) {
	// exec -i NAME BINARY load
	name, binary := args[2], args[3]
	if f.containers[name] == nil {
		return nil, errors.New("no such container")
	}
	switch {
	case strings.Contains(binary, "ccodolo-proxy"):
		return []byte(f.proxyReply), nil
	case strings.Contains(binary, "ccodolo-git-gateway"):
		return []byte(f.gatewayReply), nil
	}
	return nil, errors.New("unknown binary " + binary)
}

// left returns what is still there: the networks and containers, sorted.
func (f *fakeDocker) left() []string {
	var out []string
	for n := range f.networks {
		out = append(out, "network "+n)
	}
	for c := range f.containers {
		out = append(out, "container "+c)
	}
	sort.Strings(out)
	return out
}

// runCalls returns the argv of each call, as strings.
func (f *fakeDocker) argvs() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(c.Args, " "))
	}
	return out
}

func (f *fakeDocker) call(i int) []string { return f.calls[i].Args }
