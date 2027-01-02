package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"slices"
	"sort"
	"strconv"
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
	// others are the subnets of networks that are not ours, as ids "other1"...
	others []string

	// dropAfterLs removes that network right after the next `network ls`, as when
	// another launch ends between the listing and the inspect.
	dropAfterLs string
	// raceOnce makes another launch take the subnet that is asked for first.
	raceOnce bool
	// raceAlways makes every explicit subnet overlap.
	raceAlways bool
	// inspectErr makes `network inspect` of other1 fail with this message.
	inspectErr string
	// ipv6 is what the server does for a new bridge network: "" is off, "default"
	// turns IPv6 on unless --ipv6=false is given, and "always" turns it on whatever
	// is asked.
	ipv6 string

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
	subnet6  string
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
		others:       []string{"172.17.0.0/16"},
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
			var ids []string
			for i := range f.others {
				ids = append(ids, "other"+strconv.Itoa(i+1))
			}
			ids = append(ids, slices.Sorted(maps.Keys(f.networks))...)
			if f.dropAfterLs != "" {
				defer func() { delete(f.networks, f.dropAfterLs); f.dropAfterLs = "" }()
			}
			return []byte(strings.Join(ids, "\n") + "\n"), nil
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

// defaultPools is Docker's built-in default-address-pools, which a network made
// with no --subnet takes its subnet from: the first free block of the pool's
// size, in this order.
// https://docs.docker.com/engine/network/#subnet-allocation
var defaultPools = []struct {
	base netip.Prefix
	size int
}{
	{netip.MustParsePrefix("172.17.0.0/16"), 16}, {netip.MustParsePrefix("172.18.0.0/16"), 16},
	{netip.MustParsePrefix("172.19.0.0/16"), 16}, {netip.MustParsePrefix("172.20.0.0/14"), 16},
	{netip.MustParsePrefix("172.24.0.0/14"), 16}, {netip.MustParsePrefix("172.28.0.0/14"), 16},
	{netip.MustParsePrefix("192.168.0.0/16"), 20},
}

// subnetsInUse lists every subnet of every network, ours and not ours.
func (f *fakeDocker) subnetsInUse() []netip.Prefix {
	var out []netip.Prefix
	for _, o := range f.others {
		out = append(out, netip.MustParsePrefix(o))
	}
	for _, n := range f.networks {
		out = append(out, netip.MustParsePrefix(n.subnet))
	}
	return out
}

// allocate gives a network with no --subnet the first free block of the default
// pools, as Docker does. It can be any block of 172.17.0.0/12 or 192.168.0.0/16,
// which is why a subnet chosen before it exists can be taken by it.
func (f *fakeDocker) allocate() (string, error) {
	used := f.subnetsInUse()
	for _, p := range defaultPools {
		step := uint32(1) << (32 - p.size)
		base := p.base.Masked().Addr().As4()
		start := uint32(base[0])<<24 | uint32(base[1])<<16 | uint32(base[2])<<8 | uint32(base[3])
		count := uint32(1) << (p.size - p.base.Bits())
		for i := range count {
			v := start + i*step
			cand := netip.PrefixFrom(netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}), p.size)
			free := true
			for _, u := range used {
				if cand.Overlaps(u) {
					free = false
				}
			}
			if free {
				return cand.String(), nil
			}
		}
	}
	return "", errors.New("all predefined address pools have been fully subnetted")
}

// errOverlap is what Docker says to a --subnet that overlaps another network's.
// moby, daemon/libnetwork/ipamapi/contract.go (ErrPoolOverlap).
const errOverlap = "Error response from daemon: invalid pool request: Pool overlaps with other one on this address space"

func (f *fakeDocker) networkCreate(args []string) ([]byte, error) {
	name := args[len(args)-1]
	if f.networks[name] != nil {
		return nil, errors.New("network with name " + name + " already exists")
	}
	n := &fakeNet{name: name, driver: "bridge", opts: map[string]string{}, members: map[string]string{}}
	explicit, ipv6Flag := "", ""
	for i, a := range args {
		switch {
		case a == "--internal":
			n.internal = true
		case a == "--subnet":
			explicit = args[i+1]
		case a == "-o":
			k, v, _ := strings.Cut(args[i+1], "=")
			n.opts[k] = v
		case strings.HasPrefix(a, "--ipv6"):
			ipv6Flag = a
		}
	}
	switch f.ipv6 {
	case "always":
		n.ipv6 = true
	case "default":
		n.ipv6 = ipv6Flag != "--ipv6=false"
	default:
		n.ipv6 = ipv6Flag == "--ipv6" || ipv6Flag == "--ipv6=true"
	}
	if n.ipv6 {
		n.subnet6 = "fd00:" + strconv.Itoa(len(f.networks)+1) + "::/64" // a ULA: https://docs.docker.com/engine/daemon/ipv6/#dynamic-ipv6-subnet-allocation
	}
	if explicit != "" {
		if f.raceAlways {
			return nil, errors.New(errOverlap)
		}
		if f.raceOnce {
			f.raceOnce = false
			f.others = append(f.others, explicit) // another launch made it a moment ago
		}
		p, err := netip.ParsePrefix(explicit)
		if err != nil {
			return nil, errors.New("invalid subnet " + explicit)
		}
		for _, u := range f.subnetsInUse() {
			if p.Overlaps(u) {
				return nil, errors.New(errOverlap)
			}
		}
		n.subnet = explicit
	} else {
		s, err := f.allocate()
		if err != nil {
			return nil, err
		}
		n.subnet = s
	}
	f.networks[name] = n
	return []byte("id\n"), nil
}

func (f *fakeDocker) networkInspect(names []string) ([]byte, error) {
	var out []map[string]any
	for _, name := range names {
		if i, ok := strings.CutPrefix(name, "other"); ok {
			k, _ := strconv.Atoi(i)
			if k >= 1 && k <= len(f.others) {
				if f.inspectErr != "" && k == 1 {
					return nil, errors.New(f.inspectErr)
				}
				out = append(out, map[string]any{"Name": "bridge" + i, "Driver": "bridge", "IPAM": map[string]any{"Config": []map[string]string{{"Subnet": f.others[k-1]}}}})
				continue
			}
		}
		n := f.networks[name]
		if n == nil {
			return nil, errors.New("Error response from daemon: network " + name + " not found") // moby, daemon/libnetwork/error.go (ErrNoSuchNetwork)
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
			"Options": view.opts, "IPAM": map[string]any{"Config": view.ipam()},
			"Containers": members,
		})
	}
	return json.Marshal(out)
}

func nextAddr(a netip.Addr) netip.Addr { return a.Next() }

// address gives a container an address on network n: the one asked for, or the
// lowest free one after the gateway, which keeps the first, as Docker does
// (https://docs.docker.com/engine/network/drivers/bridge/ shows the gateway at
// 172.18.0.1 and the first containers at .2, .3 and .4).
func (f *fakeDocker) address(n *fakeNet, want string) (string, error) {
	taken := map[string]bool{}
	for _, ip := range n.members {
		taken[ip] = true
	}
	if want != "" {
		if taken[want] {
			return "", errors.New("Address already in use")
		}
		return want, nil
	}
	a := netip.MustParsePrefix(n.subnet).Masked().Addr().Next() // the gateway
	for {
		a = a.Next()
		if !taken[a.String()] {
			return a.String(), nil
		}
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

// ipam is the IPAM.Config of a network: its IPv4 subnet, and its IPv6 one when
// IPv6 is on.
func (n fakeNet) ipam() []map[string]string {
	cfg := []map[string]string{{"Subnet": n.subnet}}
	if n.subnet6 != "" {
		cfg = append(cfg, map[string]string{"Subnet": n.subnet6})
	}
	return cfg
}
