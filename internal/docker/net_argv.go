package docker

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// This file builds the argv of the calls that a launch with [network] makes on
// Docker, and reads what Docker answers, in pure functions. Every flag, option
// and field is one that Docker documents, and the URL is beside it. There is no
// Apple version: a launch with [network] on Apple's runtime stops, and the
// route lock of Apple's runtime is a later task.
//
// References, all read from the Docker documentation's own sources:
//
//   - docker network create (--internal, --subnet, -o/--opt, --label):
//     https://docs.docker.com/reference/cli/docker/network/create/
//   - The bridge driver's options, gateway_mode_ipv4 and gateway_mode_ipv6:
//     https://docs.docker.com/engine/network/drivers/bridge/#options
//   - What each gateway mode does, and that isolated needs --internal and gives the
//     bridge no address, so the host is off the network:
//     https://docs.docker.com/engine/network/port-publishing/#gateway-modes
//   - isolated first appeared in Docker Engine 28.0.0:
//     https://docs.docker.com/engine/release-notes/28/
//   - docker network connect (--ip):
//     https://docs.docker.com/reference/cli/docker/network/connect/
//   - docker run (--dns, --ip, --user, --sysctl, --cap-add, --cap-drop,
//     --security-opt, --read-only, --tmpfs, --memory, --entrypoint, --publish,
//     --network):
//     https://docs.docker.com/reference/cli/docker/container/run/
//   - --network container:<name>, and the flags that it does not take (--dns,
//     --publish, --hostname, --add-host, --mac-address, --expose):
//     https://docs.docker.com/engine/network/#container-networks
//     A container that joins another takes its resolv.conf from it (moby,
//     daemon/container_operations_unix.go, initializeNetworkingPaths), which
//     is why the holder has the --dns and the agent has none.
//   - The server's version, docker version --format '{{.Server.Version}}':
//     https://docs.docker.com/reference/cli/docker/version/#get-the-server-version
//   - What docker network inspect prints (Driver, EnableIPv6, IPAM.Config[].Subnet,
//     Internal, Containers[].IPv4Address, Options): the Network object of the Engine API,
//     https://github.com/moby/moby/blob/master/api/swagger.yaml and the
//     example at https://docs.docker.com/reference/cli/docker/network/inspect/

// The two driver options that make an internal network isolated, in the
// bridge driver's own names, and the value that does it.
const (
	optGatewayModeIPv4 = "com.docker.network.bridge.gateway_mode_ipv4"
	optGatewayModeIPv6 = "com.docker.network.bridge.gateway_mode_ipv6"
	gatewayIsolated    = "isolated"
)

// MinServerMajor and MinServerMinor are the first Docker server that has gateway
// mode isolated: 28.0.
const (
	MinServerMajor = 28
	MinServerMinor = 0
)

// MinServerVersion is the text of the version that [network] needs.
const MinServerVersion = "28.0"

// serverVersionArgs asks the server for its version.
func serverVersionArgs() []string {
	return []string{"version", "--format", "{{.Server.Version}}"}
}

var versionRE = regexp.MustCompile(`^v?(\d+)\.(\d+)`)

// checkServerVersion reads the output of serverVersionArgs and stops, naming
// both versions, when the server is older than 28.0 or says something that is
// not a version. A launch never carries on with a plain internal network:
// without the isolated mode the agent can reach the host.
func checkServerVersion(out []byte) error {
	raw := strings.TrimSpace(string(out))
	m := versionRE.FindStringSubmatch(raw)
	if m == nil {
		return fmt.Errorf("[network] needs Docker %s or later, and the server's version could not be read (it said %q), so ccodolo cannot tell whether the agent's network can be isolated from the host", MinServerVersion, raw)
	}
	major, _ := strconv.Atoi(m[1])
	minor, _ := strconv.Atoi(m[2])
	if major < MinServerMajor || (major == MinServerMajor && minor < MinServerMinor) {
		return fmt.Errorf("[network] needs Docker %s or later, and this server is %s. Older servers cannot give the agent a network that leaves the host off it. Upgrade Docker, or remove [network]", MinServerVersion, raw)
	}
	return nil
}

// insideNetworkName is the network that the agent is on.
func insideNetworkName(id string) string { return SidecarName(RoleNetwork, id) + "-in" }

// outsideNetworkName is the ordinary network that the sidecars reach out on.
func outsideNetworkName(id string) string { return SidecarName(RoleNetwork, id) }

// insideNetworkCreateArgs makes the agent's network: internal, with the
// host off it (gateway mode isolated for IPv4, and for IPv6 as well), and a
// subnet that ccodolo chose, and IPv6 off. `--ipv6` is a boolean flag that "enables or
// disables IPv6 address assignment" (https://docs.docker.com/reference/cli/docker/network/create/),
// and the form `--ipv6=false` is given so that a server whose default is on does
// not put an IPv6 subnet on the network. The documentation says only that IPv4 is on
// by default and IPv6 is turned on with the flag
// (https://docs.docker.com/engine/network/#ip-address-and-hostname), so the version
// from which a server can default to on is not known, and the read back checks it.
// gateway_mode_ipv6 is kept as it is: it has no effect with IPv6 off, and it is the
// isolation of the network if a server turns IPv6 on anyway.
// subnet that ccodolo chose. The labels are the ones that the stale network
// cleanup looks for.
func insideNetworkCreateArgs(id string, subnet netip.Prefix) []string {
	args := []string{
		"network", "create", "--internal",
		"--subnet", subnet.String(),
		"-o", optGatewayModeIPv4 + "=" + gatewayIsolated,
		"-o", optGatewayModeIPv6 + "=" + gatewayIsolated,
		"--ipv6=false",
	}
	args = append(args, sidecarLabels(RoleNetwork, id)...)
	return append(args, insideNetworkName(id))
}

// networkConnectArgs connects a running container to a network, at ip when it
// is not empty.
func networkConnectArgs(network, container, ip string) []string {
	args := []string{"network", "connect"}
	if ip != "" {
		args = append(args, "--ip", ip)
	}
	return append(args, network, container)
}

// networkInspectArgs inspects one network.
func networkInspectArgs(name string) []string {
	return []string{"network", "inspect", name}
}

// allNetworksArgs lists the id of every network, for the subnets in use.
func allNetworksArgs() []string {
	return []string{"network", "ls", "--format", "{{.ID}}"}
}

// netDetail is what a launch reads back about a network.
type netDetail struct {
	Name       string
	Driver     string
	Internal   bool
	EnableIPv6 bool
	Options    map[string]string
	Subnets    []netip.Prefix
	// Members maps a container's name to its IPv4 address on the network.
	Members map[string]netip.Addr
}

// parseNetworkDetails reads `docker network inspect <names>`.
func parseNetworkDetails(out []byte) ([]netDetail, error) {
	var raw []struct {
		Name       string            `json:"Name"`
		Driver     string            `json:"Driver"`
		Internal   bool              `json:"Internal"`
		EnableIPv6 bool              `json:"EnableIPv6"`
		Options    map[string]string `json:"Options"`
		IPAM       struct {
			Config []struct {
				Subnet string `json:"Subnet"`
			} `json:"Config"`
		} `json:"IPAM"`
		Containers map[string]struct {
			Name        string `json:"Name"`
			IPv4Address string `json:"IPv4Address"`
		} `json:"Containers"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("reading the network's details: %w", err)
	}
	details := make([]netDetail, 0, len(raw))
	for _, r := range raw {
		d := netDetail{Name: r.Name, Driver: r.Driver, Internal: r.Internal, EnableIPv6: r.EnableIPv6, Options: r.Options, Members: map[string]netip.Addr{}}
		for _, c := range r.IPAM.Config {
			if p, err := netip.ParsePrefix(c.Subnet); err == nil {
				d.Subnets = append(d.Subnets, p)
			}
		}
		for _, c := range r.Containers {
			if p, err := netip.ParsePrefix(c.IPv4Address); err == nil {
				d.Members[c.Name] = p.Addr()
			} else if a, err := netip.ParseAddr(c.IPv4Address); err == nil {
				d.Members[c.Name] = a
			}
		}
		details = append(details, d)
	}
	return details, nil
}

// describe says what was read, field by field, for a message: one failed run on a
// real server then tells a person exactly what Docker made and what to change.
func (d netDetail) describe() string {
	members := make([]string, 0, len(d.Members))
	for name, a := range d.Members {
		members = append(members, name+"="+a.String())
	}
	slices.Sort(members)
	return fmt.Sprintf("driver %q, internal %v, EnableIPv6 %v, subnets %v, options %v, containers %v",
		d.Driver, d.Internal, d.EnableIPv6, d.Subnets, d.Options, members)
}

// checkIsolated is the read back of the agent's network. The launch asked for an
// internal bridge network with the host left off it (gateway_mode_ipv4 and
// gateway_mode_ipv6 isolated), IPv6 off, and the one IPv4 subnet that it chose.
// What it got is checked field by field, and anything else stops the launch,
// naming the field, what was read and what was wanted: nothing is carried on with,
// because a network that is only internal still gives the host an address that the
// agent can reach.
//
// Two readings are the ones a real server may disagree with. The server may not echo
// gateway_mode_ipv6 when IPv6 is off, because the option has no effect there, so it
// is only checked when it is present. And a server may turn IPv6 on for a new
// bridge network whatever was asked: that stops the launch, because the network
// would have an IPv6 subnet and a host address on it that this code does not
// check. The whole of what was read is in the message either way.
func (d netDetail) checkIsolated(name string, want netip.Prefix) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("the network %s is not what ccodolo asked Docker for, so the agent will not start. "+
			"Asked for: driver bridge, internal, %s=isolated, %s=isolated, IPv6 off (--ipv6=false), the one subnet %s. "+
			"Docker made: %s. The difference: %s",
			name, optGatewayModeIPv4, optGatewayModeIPv6, want, d.describe(), fmt.Sprintf(format, args...))
	}
	switch {
	case d.Driver != "bridge":
		return bad("the driver is %q, and it must be bridge", d.Driver)
	case !d.Internal:
		return bad("Internal is false, so the network has a route out")
	case d.Options[optGatewayModeIPv4] != gatewayIsolated:
		return bad("%s is %q and it must be isolated, or the host has an address on the network that the agent could reach", optGatewayModeIPv4, d.Options[optGatewayModeIPv4])
	case d.EnableIPv6:
		return bad("EnableIPv6 is true although --ipv6=false was given. This server turns IPv6 on for new networks whatever is asked, and the launch does not run on it")
	}
	if v, ok := d.Options[optGatewayModeIPv6]; ok && v != gatewayIsolated {
		return bad("%s is %q and it must be isolated", optGatewayModeIPv6, v)
	}
	if len(d.Subnets) != 1 || d.Subnets[0] != want {
		return bad("the subnets are %v, and it must be the one %s", d.Subnets, want)
	}
	return nil
}

// checkNoneAtFirst says that no container holds the network's first address,
// which the proof treats as the host or the gateway: if a sidecar had it, the
// proof's connection to it would work.
func (d netDetail) checkNoneAtFirst(first netip.Addr) error {
	for name, a := range d.Members {
		if a == first {
			return fmt.Errorf("the container %s has %s, the first address of the agent's network, which ccodolo keeps for the proof that the host is out of reach. Docker made: %s", name, first, d.describe())
		}
	}
	return nil
}

// parseSubnets reads `docker network inspect` for the subnets that are in use.
func parseSubnets(out []byte) ([]netip.Prefix, error) {
	details, err := parseNetworkDetails(out)
	if err != nil {
		return nil, err
	}
	var all []netip.Prefix
	for _, d := range details {
		all = append(all, d.Subnets...)
	}
	return all, nil
}

// holderRunSpec is the holder: a container from the proxy image that owns the
// agent's network when there is a `tcp` entry, so that the agent never needs
// NET_ADMIN. The image has no shell, so it runs the helper, which the image
// holds at /ccodolo-agent. It has the DNS server that the agent will inherit,
// and its lifeline is on its own loopback, which the agent shares.
func holderRunSpec(id, image, network, ip, dns, proxyAddr string, binds []string) SidecarSpec {
	args := []string{
		"forward", "--proxy", proxyAddr,
		"--lifeline", "127.0.0.1:" + strconv.Itoa(HolderLifelinePort),
		"--wait", "30s",
	}
	return SidecarSpec{
		Role: RoleHolder, ID: id, Image: image, Network: network, IP: ip, DNS: dns,
		Entrypoint: helperEntrypoint,
		Args:       append(args, binds...),
		User:       "65532:65532",
		Memory:     holderMemory,
		// A tcp entry may be on a port below 1024, which a user that is not root
		// may bind only with this. It is for the holder's own network, which the
		// agent then shares, and it gives the agent nothing it did not have.
		Sysctls: []string{unprivilegedPortSysctl},
	}
}

// helperEntrypoint is where the sidecar images keep ccodolo-agent. It is
// sidecar.HelperPath, and a test in cmd checks that they agree.
const helperEntrypoint = "/ccodolo-agent"

const (
	// HolderLifelinePort is the lifeline port on the holder's loopback, the
	// same as every sidecar's.
	HolderLifelinePort = 7000

	holderMemory = "64m"

	// unprivilegedPortSysctl lets a user that is not root listen on every
	// port. https://docs.docker.com/reference/cli/docker/container/run/#sysctl
	unprivilegedPortSysctl = "net.ipv4.ip_unprivileged_port_start=0"

	// proxyMemory is the memory limit of the proxy. At the body limit of 8 MiB, 64
	// requests in flight hold 512 MiB before copies, so 1 GiB.
	//
	// What the search for secrets adds, worst case (netpolicy, decide_secrets.go and
	// stream.go), with the arithmetic. It holds a chunk of 64 KiB at a time and never a
	// whole body, so it does not grow with the size of a body:
	//
	//   per request, on the body that is already held: 4 streams (the body and its
	//   three percent decodings), each with a work buffer and an output buffer of
	//   about one chunk, 4 x 2 x 64 KiB = 0.5 MiB, and a `seen` slice of one byte for
	//   each pattern (at most 64 values x about 130 patterns = 8 KiB). 64 requests in
	//   flight = 32 MiB.
	//   unpacking gzip or deflate: at most 4 at once (netpolicy.MaxUnpacking), each a
	//   decompressor of about 0.2 MiB, a read buffer of 64 KiB and its streams, 0.7 MiB:
	//   4 x 0.7 = 3 MiB. The unpacked body, up to 32 MiB, is not held. Before this was
	//   bounded, a request held its unpacked body (32 MiB) and up to three more copies
	//   from decoding, so 64 requests could hold 64 x 4 x 32 MiB = 8 GiB.
	//   the table: at most netpolicy.MaxTableBytes = 96 MiB, and about 0.3 MiB for each
	//   window of 64 bytes, whatever the length of the value. Measured: 22 MiB for 20
	//   credentials (84 windows with their placeholders) and 44 values of 50 KB.
	//
	//   Search total, worst case: 32 + 3 + 96 = 131 MiB, of the 1 GiB. The limit stays.
	//
	// What the bad site and repository lists add (blocklist, task 16). The most that they accept is
	// MaxEntries = 1,000,000 entries, counted as they are read. Measured on Linux arm64 with the most
	// the limits allow (internal/blocklist, memory_test.go, with the default collector and the heap
	// sampled every millisecond, garbage included):
	//   holding the set of 1,000,000 entries: 92 MiB.
	//   a refresh, above the set that it already holds: a peak of 205 to 220 MiB, which is the
	//   parsed lists while they are written (the copy that is there is checked as a stream) and then
	//   the new set, made from the file as a stream, with a collection between them. So 92 + 220
	//   = about 310 MiB at the moment of a swap. The limit was 2,000,000 before this was measured,
	//   which scales to about 620 MiB, and was lowered because that did not leave room.
	//   the first load, at launch, from a fetch: 155 MiB at the peak, on the host, which has no limit.
	//   the first load in the proxy, which reads the copy as a stream into the maps: under that (not measured apart).
	// The git gateway, which has 128 MiB, reads the same copy as a stream and keeps the repositories:
	// 3 MiB at the peak for 500,000 hosts and 100,000 URLs.
	//
	// What the budget adds (task 17): counts for each registered domain and a hash for each header
	// value that was sent, and each costs at least a byte of a budget of 64 KB in all, so at most
	// about 64,000 entries of under 100 bytes. Under 10 MiB (estimated, not measured).
	//
	// One sum, for what the proxy holds apart from the bodies, at the most and at a swap:
	//   search 131 MiB + lists 92 MiB (310 MiB at a swap) + budget 10 MiB = about 235 MiB (450 MiB).
	// That leaves about 790 MiB (570 MiB at a swap) for bodies. iron-proxy holds each body, up to 8
	// MiB, and copies it into the message for the decision service, which copies it again, about 40
	// MiB for each body in flight: so about 19 bodies of the largest size, and 14 at a swap. 64
	// bodies of 8 MiB at once, which is 2.5 GiB with the copies, does not fit in this limit with or
	// without the lists. That was so before task 16, has not been measured, a real npm install never
	// had more than 15 connections open and sent 181 KB, and the limit is not changed here. The
	// lists, at the most they may be, fit beside the search and the typical load. The worst case of
	// 64 large bodies does not fit, and a swap at that moment is one more reason that it does not.
	proxyMemory = "1g"

	proxyLogDir = "/var/log/ccodolo"
)

// addrRunArgs runs the one shot container that adds the listed IP addresses to
// the loopback interface of the holder's network. It is root, and has NET_ADMIN
// and nothing else: every other capability is dropped, it cannot gain any, its
// file system is read only, and it runs one command of ccodolo-agent and exits.
// https://docs.docker.com/reference/cli/docker/container/run/#cap-add
func addrRunArgs(id, image, holder string, addrs []string) []string {
	args := []string{
		"run", "--rm", "--name", SidecarName(RoleAddr, id),
		"--network", "container:" + holder,
	}
	args = append(args, sidecarLabels(RoleAddr, id)...)
	args = append(args,
		"--user", "0:0",
		"--cap-drop", "ALL", "--cap-add", "NET_ADMIN",
		"--security-opt", "no-new-privileges",
		"--read-only", "--memory", holderMemory, "--pids-limit", "64",
		"--entrypoint", helperEntrypoint, image, "addr")
	return append(args, addrs...)
}
