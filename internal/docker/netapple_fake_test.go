package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// fakeApple is a stand in for Apple's `container` CLI that keeps state: the
// networks and containers that were made, who is on which network in what order,
// and the addresses. It is written from Apple's command reference and Codable
// types at tags 1.2.0 to 1.8.0, and not recorded on a Mac. What it refuses is
// what Apple's CLI refuses or lacks:
//
//   - an option that `container run` does not list in the reference, such as --ip,
//     --sysctl, --security-opt or --pids-limit (each is Docker's);
//   - `network connect`, which does not exist;
//   - removing a network that has a container on it.
type fakeApple struct {
	calls  []Invocation
	stdins [][]byte

	networks   map[string]*appleFakeNet
	containers map[string]*appleFakeCtr
	nextSubnet int

	proxyReply, gatewayReply string

	// modeOf changes the mode that `network inspect` reports for a network.
	modeOf map[string]string
	// noGateway makes `network inspect` leave out the gateway.
	noGateway bool
	// proxyAtGateway gives the proxy the gateway's address on the agent's network.
	proxyAtGateway bool

	failFrom, cancelAt int
	cancel             context.CancelFunc
}

type appleFakeNet struct {
	name    string
	mode    string
	subnet  string // "192.168.65.0/24"
	base    string // "192.168.65"
	gateway string
	members map[string]string
	next    int
}

type appleFakeCtr struct {
	name    string
	args    []string
	running bool
	nets    []string // in the order of --network
	addrs   map[string]string
}

func newFakeApple() *fakeApple {
	return &fakeApple{
		networks: map[string]*appleFakeNet{}, containers: map[string]*appleFakeCtr{},
		nextSubnet:   65,
		proxyReply:   `{"version":1,"warnings":["a host is private"],"https_ports":[8443]}`,
		gatewayReply: `{"version":1,"host_key":"ssh-ed25519 AAAAgatewayhostkey","signing_key":"ssh-ed25519 AAAAsigning"}`,
	}
}

func (f *fakeApple) backend() Backend {
	return Backend{Runtime: RuntimeApple, Run: f.run, Sleep: func(context.Context, time.Duration) error { return nil }}
}

// appleRunFlags are the options of `container run` in the command reference at tag
// 1.2.0 and at 1.8.0 (the later ones add more), and whether each takes a value.
// https://github.com/apple/container/blob/1.2.0/docs/command-reference.md#container-run
var appleRunFlags = map[string]bool{
	"-e": true, "--env": true, "--env-file": true, "--gid": true, "-i": false, "--interactive": false,
	"-t": false, "--tty": false, "-it": false, "-u": true, "--user": true, "--uid": true, "--ulimit": true,
	"-w": true, "--workdir": true, "--cwd": true,
	"-c": true, "--cpus": true, "-m": true, "--memory": true,
	"-a": true, "--arch": true, "--cap-add": true, "--cap-drop": true, "--cidfile": true,
	"-d": false, "--detach": false, "--dns": true, "--dns-domain": true, "--dns-option": true, "--dns-search": true,
	"--entrypoint": true, "--init": false, "--init-image": true, "-k": true, "--kernel": true,
	"-l": true, "--label": true, "--mount": true, "--name": true, "--network": true, "--no-dns": false,
	"--os": true, "-p": true, "--publish": true, "--platform": true, "--publish-socket": true,
	"--read-only": false, "--rm": false, "--remove": false, "--rosetta": false, "--runtime": true,
	"--ssh": false, "--shm-size": true, "--tmpfs": true, "-v": true, "--volume": true, "--virtualization": false,
	"--scheme": true, "--progress": true, "--max-concurrent-downloads": true,
}

func (f *fakeApple) isRemoval(args []string) bool {
	return (len(args) >= 2 && args[0] == "delete" && args[1] == "--force") ||
		(len(args) >= 2 && args[0] == "network" && args[1] == "delete") ||
		(len(args) >= 1 && args[0] == "stop")
}

func (f *fakeApple) run(ctx context.Context, inv Invocation) ([]byte, error) {
	f.calls = append(f.calls, inv)
	f.stdins = append(f.stdins, append([]byte(nil), inv.Stdin...))
	n := len(f.calls)
	if f.cancelAt == n && f.cancel != nil {
		f.cancel()
		return nil, ctx.Err()
	}
	if f.failFrom > 0 && n >= f.failFrom && !f.isRemoval(inv.Args) {
		return nil, &CLIError{What: what(inv.Args), Err: errors.New("exit status 1"), Stderr: "boom"}
	}
	a := inv.Args
	switch {
	case len(a) >= 2 && a[0] == "network" && a[1] == "create":
		return f.networkCreate(a[2:])
	case len(a) >= 2 && a[0] == "network" && a[1] == "inspect":
		return f.networkInspect(a[2:])
	case len(a) >= 2 && a[0] == "network" && a[1] == "delete":
		return f.networkDelete(a[2])
	case len(a) >= 1 && a[0] == "run":
		return f.runContainer(a[1:])
	case len(a) >= 1 && a[0] == "inspect":
		return f.inspect(a[1])
	case len(a) >= 1 && a[0] == "stop":
		if c := f.containers[a[1]]; c != nil {
			c.running = false
		}
		return nil, nil
	case len(a) >= 2 && a[0] == "delete" && a[1] == "--force":
		if c := f.containers[a[2]]; c != nil {
			for _, nn := range c.nets {
				delete(f.networks[nn].members, c.name)
			}
		}
		delete(f.containers, a[2])
		return nil, nil
	case len(a) >= 1 && a[0] == "exec":
		return f.exec(a)
	}
	return nil, fmt.Errorf("Error: unknown subcommand or option in %v", a)
}

func (f *fakeApple) networkCreate(a []string) ([]byte, error) {
	name := a[len(a)-1]
	if f.networks[name] != nil {
		return nil, errors.New("network " + name + " already exists")
	}
	n := &appleFakeNet{name: name, mode: "nat", members: map[string]string{}, next: 2}
	for i := 0; i < len(a)-1; i++ {
		switch a[i] {
		case "--internal":
			n.mode = "hostOnly"
		case "--label":
			i++
		case "--subnet", "--subnet-v6", "--option", "--plugin":
			i++
		default:
			return nil, errors.New("Error: Unknown option '" + a[i] + "'")
		}
	}
	n.base = fmt.Sprintf("192.168.%d", f.nextSubnet)
	f.nextSubnet++
	n.subnet, n.gateway = n.base+".0/24", n.base+".1"
	f.networks[name] = n
	return []byte(name + "\n"), nil
}

func (f *fakeApple) networkInspect(names []string) ([]byte, error) {
	var out []map[string]any
	for _, name := range names {
		n := f.networks[name]
		if n == nil {
			return nil, errors.New("Error: notFound: \"network not found: " + name + "\"")
		}
		mode := n.mode
		if m, ok := f.modeOf[name]; ok {
			mode = m
		}
		status := map[string]any{"ipv4Subnet": n.subnet, "ipv4Gateway": n.gateway}
		if f.noGateway {
			delete(status, "ipv4Gateway")
		}
		out = append(out, map[string]any{
			"id":            name,
			"configuration": map[string]any{"name": name, "mode": mode, "plugin": "container-network-vmnet", "labels": map[string]string{}},
			"status":        status,
		})
	}
	return json.Marshal(out)
}

func (f *fakeApple) networkDelete(name string) ([]byte, error) {
	n := f.networks[name]
	if n == nil {
		return nil, errors.New("Error: notFound: \"network not found: " + name + "\"")
	}
	if len(n.members) > 0 {
		return nil, errors.New("Error: network " + name + " is in use by a container")
	}
	delete(f.networks, name)
	return nil, nil
}

func (f *fakeApple) runContainer(a []string) ([]byte, error) {
	c := &appleFakeCtr{args: a, running: true, addrs: map[string]string{}}
	i := 0
	for ; i < len(a); i++ {
		if !strings.HasPrefix(a[i], "-") {
			break
		}
		takes, known := appleRunFlags[a[i]]
		if !known {
			return nil, errors.New("Error: Unknown option '" + a[i] + "'")
		}
		if takes {
			if i+1 >= len(a) {
				return nil, errors.New("Error: Missing value for '" + a[i] + "'")
			}
			switch a[i] {
			case "--name":
				c.name = a[i+1]
			case "--network":
				c.nets = append(c.nets, a[i+1])
			}
			i++
		}
	}
	if c.name == "" {
		return nil, errors.New("the fake wants --name")
	}
	if f.containers[c.name] != nil {
		return nil, errors.New("container " + c.name + " already exists")
	}
	for _, nn := range c.nets {
		n := f.networks[nn]
		if n == nil {
			return nil, errors.New("Error: notFound: \"network not found: " + nn + "\"")
		}
		addr := fmt.Sprintf("%s.%d", n.base, n.next)
		if f.proxyAtGateway && strings.Contains(c.name, "-proxy-") && n.mode == "hostOnly" {
			addr = n.gateway
		} else {
			n.next++
		}
		n.members[c.name] = addr
		c.addrs[nn] = addr
	}
	f.containers[c.name] = c
	return []byte(c.name + "\n"), nil
}

func (f *fakeApple) inspect(name string) ([]byte, error) {
	c := f.containers[name]
	if c == nil {
		return nil, errors.New("Error: notFound: \"container not found: " + name + "\"")
	}
	var nets []map[string]string
	for _, nn := range c.nets {
		n := f.networks[nn]
		nets = append(nets, map[string]string{
			"network": nn, "hostname": name, "ipv4Address": c.addrs[nn] + "/24", "ipv4Gateway": n.gateway,
		})
	}
	state := "running"
	if !c.running {
		state = "stopped"
	}
	return json.Marshal([]map[string]any{{
		"id": name, "configuration": map[string]any{"id": name},
		"status": map[string]any{"state": state, "networks": nets},
	}})
}

func (f *fakeApple) exec(a []string) ([]byte, error) {
	// exec -i NAME BINARY load, with no --user: a sidecar is not the agent's container.
	if slices.Contains(a, "--user") {
		return nil, errors.New("the load of a sidecar names no user")
	}
	name, binary := a[2], a[3]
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

// left returns what is still there.
func (f *fakeApple) left() []string {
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

func (f *fakeApple) argvs() []string {
	var out []string
	for _, c := range f.calls {
		out = append(out, strings.Join(c.Args, " "))
	}
	return out
}
