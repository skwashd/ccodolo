package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/netproof"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// A launch with [network] on Apple's runtime. It is behind a stop (cmd/network.go,
// appleNetworkVerified) until a person has run scripts/verify.sh apple on a Mac,
// and nothing here has run on one.
//
// Apple's runtime is not Docker's, and this file is built around what it has.
// Every flag and field is one of these, all read from the sources of
// github.com/apple/container at tag 1.2.0, the oldest release that ccodolo runs
// with (MinAppleVersion), and checked again at 1.8.0:
//
//   - docs/command-reference.md, "container run": --network (repeatable, in the
//     source: `networks: [String]`), --cap-add, --cap-drop, --publish, --user,
//     --workdir, --entrypoint, --dns, --label, --name.
//     https://github.com/apple/container/blob/1.2.0/docs/command-reference.md
//   - "container exec": --user, --interactive. Same file.
//   - "container network create": --internal, --label, --subnet. "network
//     inspect", "network delete", "network list". Same file.
//   - A network made with --internal has mode hostOnly, one made without has nat
//     (Sources/ContainerCommands/Network/NetworkCreate.swift, and NetworkMode in
//     Sources/ContainerResource/Network/NetworkMode.swift).
//   - `container network inspect` prints NetworkResource: configuration.name,
//     configuration.mode, and status.ipv4Subnet and status.ipv4Gateway
//     (Sources/ContainerResource/Network/NetworkResource.swift, NetworkStatus.swift).
//   - Only the first network of a container gets a default route: IsolatedInterface
//     Strategy and RuntimeService set ipv4Gateway for interface index 0 only
//     (Sources/Services/RuntimeLinux/Server/IsolatedInterfaceStrategy.swift).
//   - --cap-drop ALL with --cap-add leaves exactly the added capabilities, in either
//     order (RuntimeService.effectiveCapabilities, same directory).
//
// What Apple's runtime does not have, and what this code does about it:
//
//   - No `network connect`. A container cannot join a network after it starts, so a
//     sidecar is started on both networks at once, the outside one first
//     (SidecarSpec.Networks).
//   - No --ip. Every address is what the runtime gave, read with `container inspect`
//     after the container runs. There is no address plan, no "first address kept
//     for the proof" and no fixed agent address. The proof's first address is the
//     inside network's gateway, which is the Mac, and is what the lock has to cut off.
//   - No way to leave the Mac off a network. That is why the agent's container
//     locks its own routes (embedded/scripts/lock.sh).
//   - No read back of "isolated". The read back checks what exists: the mode of each
//     network, and that it has a subnet and a gateway.
//   - No --sysctl, so the proxy is given NET_BIND_SERVICE as a user that is not root. That
//     does NOT work: Apple's runtime sets no ambient capabilities, so the user loses the
//     capability when its program starts, and iron-proxy was refused port 53 (a person's run
//     of scripts/verify.sh apple, container 1.8.0). /proc/sys is read only there, so the proxy
//     cannot set the sysctl itself as root either. So ccodolo-proxy carries a file capability
//     in the image (sidecar/proxy/Dockerfile), permitted only, which the kernel honours
//     because the flag keeps NET_BIND_SERVICE in the bounding set and the runtime sets no
//     no_new_privs. ccodolo-proxy raises it for ports 80 and 443 and hands it to iron-proxy
//     for port 53. A person's run of scripts/verify.sh apple passed that way. One check of
//     it has not run (a tcp entry by IP address): docs/development/testing.md, The Apple
//     Runtime Checklist. The launch stays stopped.
//   - No holder. A tcp entry's IP address is added to lo by the lock, and its
//     forwarder starts from the lock as coder.
//   - No --subnet choice. The runtime picks the agent's subnet. A listed address in
//     it is not a problem: an address on lo is local and wins.

// LockSpec is what lock.sh is told. It is built from the addresses that the
// runtime gave the sidecars, so it can only be made once they run.
type LockSpec struct {
	// Sidecars are the addresses of every sidecar that the agent may reach.
	Sidecars []string
	// TCPIPs are the IP addresses of the tcp entries, which the lock adds to lo.
	TCPIPs []string
	// Binds are "address:port=number" for the forwarder of the tcp entries, and
	// ForwardProxy is the proxy's address and port that it connects to.
	Binds        []string
	ForwardProxy string
}

// lowPorts reports whether any tcp entry listens below 1024. The forwarder of the tcp
// entries is coder, and may listen there only with NET_BIND_SERVICE: the container gets
// that capability (lockContainerArgs) and the lock hands it to the forwarder alone.
func (l LockSpec) lowPorts() bool {
	for _, b := range l.Binds {
		addr, _, _ := strings.Cut(b, "=")
		if _, port, err := net.SplitHostPort(addr); err == nil {
			if n, err := strconv.Atoi(port); err == nil && n < 1024 {
				return true
			}
		}
	}
	return false
}

// args are the arguments of lock.sh after its path, ending with the command it
// runs as coder in workdir.
func (l LockSpec) args(workdir string, command []string) []string {
	var a []string
	for _, s := range l.Sidecars {
		a = append(a, "--sidecar", s)
	}
	for _, ip := range l.TCPIPs {
		a = append(a, "--tcp-ip", ip)
	}
	if l.lowPorts() {
		a = append(a, "--low-ports")
	}
	if len(l.Binds) > 0 {
		a = append(a, "--forward-proxy", l.ForwardProxy)
		for _, b := range l.Binds {
			a = append(a, "--bind", b)
		}
	}
	a = append(a, "--workdir", workdir, "--")
	return append(a, command...)
}

// lockEntrypoint is where the image keeps lock.sh (embedded/Dockerfile.tmpl).
const lockEntrypoint = "/etc/ccodolo/lock.sh"

// lockContainerArgs are the flags of the agent's container that the lock needs:
// root, and exactly NET_ADMIN, SETUID, SETGID and SETPCAP, with the lock as its
// entrypoint. --cap-drop ALL is already in hardeningArgs. The start in / is
// runArgs's: without its other capabilities, root cannot open the project.
//
// With a tcp entry on a port below 1024 (lowPorts) there is a fifth,
// NET_BIND_SERVICE. Docker lets coder listen there with a sysctl, and /proc/sys
// is read only in every container of Apple's runtime (a person's run of
// scripts/verify.sh apple: the lock could not write it). The lock gives the
// capability to the forwarder of the tcp entries and to nothing else: the agent
// and every exec still end with every set empty.
func lockContainerArgs(lowPorts bool) []string {
	args := []string{"--user", "root"}
	caps := []string{"NET_ADMIN", "SETUID", "SETGID", "SETPCAP"}
	if lowPorts {
		caps = append(caps, "NET_BIND_SERVICE")
	}
	for _, c := range caps {
		args = append(args, "--cap-add", c)
	}
	return append(args, "--entrypoint", lockEntrypoint)
}

// lockUnsafeNames are the variables that change what a program does when it
// starts, or how a shell starts. The lock runs as root, and a value of one of
// these in [environment], passthrough_vars or a secret would reach it. A launch
// refuses them in this mode, whatever the lock does about them itself.
var lockUnsafeNames = []string{
	"GLIBC_TUNABLES", "GCONV_PATH", "LOCPATH", "NLSPATH", "HOSTALIASES",
	"ENV", "BASH_ENV", "SHELLOPTS", "BASHOPTS", "IFS", "CDPATH", "PS4", "PROMPT_COMMAND",
}

// lockUnsafeName reports whether name is one of them, or an LD_ variable of the
// dynamic loader.
func lockUnsafeName(name string) bool {
	return strings.HasPrefix(name, "LD_") || slices.Contains(lockUnsafeNames, name)
}

// checkLockEnvironment refuses a variable that could change what runs as root in
// the container. Names only: a value is never read.
func checkLockEnvironment(names []string) error {
	var bad []string
	for _, n := range names {
		if lockUnsafeName(n) {
			bad = append(bad, n)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	slices.Sort(bad)
	return fmt.Errorf("%s cannot be set with [network] on Apple's runtime: the agent's container starts as root to lock its routes, and these variables change how a program starts, so a value of one could change what runs as root. Remove %s from [environment], passthrough_vars and [secrets]",
		strings.Join(bad, ", "), strings.Join(bad, ", "))
}

// --- the networks ---

// appleInsideNetworkCreateArgs makes the agent's network. --internal is "host only":
// it has no way out to the internet, and it still has the Mac on it, which is
// what the lock is for. The runtime picks the subnet.
func appleInsideNetworkCreateArgs(id string) []string {
	args := []string{"network", "create", "--internal"}
	args = append(args, sidecarLabels(RoleNetwork, id)...)
	return append(args, insideNetworkName(id))
}

// appleNet is what `container network inspect` says about a network.
type appleNet struct {
	Name string
	// Mode is "nat" or "hostOnly".
	Mode    string
	Subnet  netip.Prefix
	Gateway netip.Addr
}

// parseAppleNetworkDetails reads `container network inspect <names>`.
func parseAppleNetworkDetails(out []byte) ([]appleNet, error) {
	var raw []struct {
		ID            string `json:"id"`
		Configuration struct {
			Name string `json:"name"`
			Mode string `json:"mode"`
		} `json:"configuration"`
		Status struct {
			IPv4Subnet  string `json:"ipv4Subnet"`
			IPv4Gateway string `json:"ipv4Gateway"`
		} `json:"status"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return nil, fmt.Errorf("reading the network's details: %w", err)
	}
	nets := make([]appleNet, 0, len(raw))
	for _, r := range raw {
		n := appleNet{Name: r.Configuration.Name, Mode: r.Configuration.Mode}
		if n.Name == "" {
			n.Name = r.ID
		}
		if p, err := netip.ParsePrefix(r.Status.IPv4Subnet); err == nil {
			n.Subnet = p
		}
		if a, err := netip.ParseAddr(r.Status.IPv4Gateway); err == nil {
			n.Gateway = a
		}
		nets = append(nets, n)
	}
	return nets, nil
}

func (n appleNet) describe() string {
	return fmt.Sprintf("name %q, mode %q, subnet %v, gateway %v", n.Name, n.Mode, n.Subnet, n.Gateway)
}

// check says whether the network is what was asked for: the mode (hostOnly for the
// agent's network and nat for the outside one), and an address for the Mac on it,
// which is the first address of the agent's network and is what the proof tries to
// reach.
func (n appleNet) check(want, mode string) error {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("the network %s is not what ccodolo asked Apple's runtime for, so the agent will not start. Asked for: mode %s with a subnet and a gateway. Apple's runtime made: %s. The difference: %s",
			want, mode, n.describe(), fmt.Sprintf(format, args...))
	}
	switch {
	case n.Name != want:
		return bad("the name is %q", n.Name)
	case !strings.EqualFold(n.Mode, mode):
		return bad("the mode is %q and it must be %s", n.Mode, mode)
	case !n.Subnet.IsValid() || !n.Gateway.IsValid():
		return bad("it has no IPv4 subnet or gateway")
	case !n.Subnet.Contains(n.Gateway):
		return bad("the gateway is not in the subnet")
	}
	return nil
}

// --- the session ---

// appleProxyCap is meant to let the proxy, which is not root, listen on ports 53, 80 and 443.
// Docker does it with a sysctl, which Apple's runtime has no flag for. On its own the capability
// is not enough there: see the list above. It keeps the capability in the bounding set, which
// the file capability on ccodolo-proxy in the proxy's image needs.
const appleProxyCap = "NET_BIND_SERVICE"

// startNetworkApple is StartNetwork for Apple's runtime. In this order, removing
// everything it made on a failure and on Ctrl+C:
//
//  1. Make the outside network, an ordinary one, and the agent's network, which is
//     internal. Read both back.
//  2. Start the proxy on both at once, the outside one first, with the published
//     ports, read its two addresses, and send it its settings.
//  3. With [git], the same for the gateway.
//  4. Work out what the lock needs from the addresses that exist.
//
// There is no holder, and no fixed address: see the top of this file.
func (b Backend) startNetworkApple(ctx context.Context, spec NetSessionSpec) (*NetSession, error) {
	if spec.LoadProxy == nil {
		return nil, errors.New("no settings for the proxy")
	}
	s := &NetSession{
		b: b, ID: spec.ID,
		Inside: insideNetworkName(spec.ID), Outside: outsideNetworkName(spec.ID),
		Proxy:     SidecarName(RoleProxy, spec.ID),
		Published: len(spec.Ports) > 0,
	}
	if spec.GatewayImage != "" {
		s.Gateway = SidecarName(RoleGitGateway, spec.ID)
	}
	targets, err := netproof.PublicTargets(spec.TCPIPs)
	if err != nil {
		return nil, err
	}
	s.ProofTargets = targets

	fail := func(err error) (*NetSession, error) {
		_ = s.Stop()
		return nil, err
	}

	// 1. The networks.
	if _, err := b.call(ctx, networkCreateArgs(b.Runtime, spec.ID), nil); err != nil {
		return fail(fmt.Errorf("creating the session network: %w", err))
	}
	if _, err := b.call(ctx, appleInsideNetworkCreateArgs(spec.ID), nil); err != nil {
		return fail(fmt.Errorf("creating the agent's network: %w", err))
	}
	if err := s.readBackApple(ctx); err != nil {
		return fail(err)
	}
	if err := s.checkTCPAddresses(spec.TCPIPs); err != nil {
		return fail(err)
	}

	// 2. The proxy. It is on the outside network first, which gets its default route
	// and the published ports, and on the agent's network from the start.
	proxySpec := SidecarSpec{
		Role: RoleProxy, ID: spec.ID, Project: spec.Project, Image: spec.ProxyImage,
		Networks: []string{s.Outside, s.Inside},
		Args:     []string{"-log-dir", proxyLogDir, "-session", spec.ID},
		Mounts:   []SidecarMount{{Host: spec.LogDir, Container: proxyLogDir}},
		CapAdd:   []string{appleProxyCap},
		Memory:   spec.proxyMemoryArg(),
		Publish:  publishArgs(spec.Ports),
	}
	proxySpec.addLists(spec.CacheDir)
	if err := b.StartSidecar(ctx, proxySpec); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if s.ProxyOutside, err = b.SidecarAddress(ctx, s.Proxy, s.Outside); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if s.ProxyInside, err = b.SidecarAddress(ctx, s.Proxy, s.Inside); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if err := s.loadProxy(ctx, spec); err != nil {
		return fail(err)
	}

	// 3. The gateway.
	if s.Gateway != "" {
		gw := gatewayStartSpec(spec.ID, spec.Project, spec.GatewayImage, s.Outside, spec.LogDir, spec.CacheDir)
		gw.Networks = []string{s.Outside, s.Inside}
		if err := b.StartSidecar(ctx, gw); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if _, err := b.SidecarAddress(ctx, s.Gateway, s.Outside); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if s.GatewayInside, err = b.SidecarAddress(ctx, s.Gateway, s.Inside); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if s.GitReply, err = b.loadGateway(ctx, s.Gateway, spec.GitDoc); err != nil {
			return fail(err)
		}
	}

	// 4. The lock. The agent's address is not known, and the sidecars do not need it:
	// the proxy forwards a published port to the address that the lifeline came from.
	lock, err := s.lockSpecFrom(spec)
	if err != nil {
		return fail(err)
	}
	s.Lock = lock
	if err := s.readBackApple(ctx); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return s, nil
}

// readBackApple reads both networks from the runtime, checks them, and keeps the
// agent's subnet and the Mac's address on it.
func (s *NetSession) readBackApple(ctx context.Context) error {
	for _, c := range []struct{ name, mode, what string }{
		{s.Inside, "hostOnly", "the agent's network"},
		{s.Outside, "nat", "the session network"},
	} {
		out, err := s.b.call(ctx, networkInspectArgs(c.name), nil)
		if err != nil {
			return fmt.Errorf("reading back %s: %w", c.what, err)
		}
		nets, err := parseAppleNetworkDetails(out)
		if err != nil {
			return err
		}
		if len(nets) != 1 {
			return fmt.Errorf("reading back %s: want one network, got %d", c.what, len(nets))
		}
		if err := nets[0].check(c.name, c.mode); err != nil {
			return err
		}
		if c.name == s.Inside {
			s.Subnet, s.First = nets[0].Subnet, nets[0].Gateway
		} else {
			s.OutsideSubnet = nets[0].Subnet
		}
	}
	return nil
}

// checkTCPAddresses refuses a tcp entry whose IP address could not work here, before any
// sidecar is started. The lock puts each listed address on lo, so the agent's connection
// reaches the forwarder, and the proxy connects to the real host from its own networks. That
// only works if the address means the same on both sides:
//
//   - The first address of the agent's network is the Mac. The lock cuts it off, and the
//     proof tries it and must fail. Listing it would put it on lo, so the proof would reach
//     the forwarder, or never test the Mac at all.
//   - Any other address inside the subnet of the agent's network or of the session network
//     is on a network that the proxy is on. The proxy would look for the real host on that
//     network, where it is not, and not where it really is. The runtime chooses these
//     subnets and ccodolo cannot choose another, so the address cannot be used.
//
// An address elsewhere is the real host's, reached through the outside network's NAT. Whether
// that works is on the Mac checklist.
func (s *NetSession) checkTCPAddresses(ips []netip.Addr) error {
	for _, ip := range ips {
		switch {
		case ip == s.First:
			return fmt.Errorf("the tcp entry %s is the Mac's address on the agent's network (%s), and cannot be listed: the lock cuts that address off, and the proof checks that it is cut off", ip, s.Subnet)
		case s.Subnet.Contains(ip):
			return fmt.Errorf("the tcp entry %s is inside %s, the subnet that Apple's runtime chose for the agent's network. The proxy would look for the host on that network and not where it is. List a name, or an address outside it, and try again: the runtime picks another subnet for the next session", ip, s.Subnet)
		case s.OutsideSubnet.Contains(ip):
			return fmt.Errorf("the tcp entry %s is inside %s, the subnet that Apple's runtime chose for the proxy's outside network. The proxy would look for the host on that network and not where it is. List a name, or an address outside it, and try again: the runtime picks another subnet for the next session", ip, s.OutsideSubnet)
		}
	}
	return nil
}

// lockSpecFrom is what the lock is told, from the addresses that exist. A sidecar
// at the Mac's address, or at the address of a tcp entry, would make the lock cut
// off or shadow the wrong thing, so either stops the launch.
func (s *NetSession) lockSpecFrom(spec NetSessionSpec) (*LockSpec, error) {
	l := &LockSpec{Sidecars: []string{s.ProxyInside}}
	if s.Gateway != "" {
		l.Sidecars = append(l.Sidecars, s.GatewayInside)
	}
	for _, sc := range l.Sidecars {
		a, err := netip.ParseAddr(sc)
		if err != nil {
			return nil, fmt.Errorf("a sidecar has the address %q on the agent's network, which is not an IPv4 address", sc)
		}
		if a == s.First {
			return nil, fmt.Errorf("a sidecar has %s on the agent's network, which is the Mac's address, and the lock would cut it off", sc)
		}
		for _, ip := range spec.TCPIPs {
			if a == ip {
				return nil, fmt.Errorf("a sidecar has %s on the agent's network, which a tcp entry lists, and the lock would put on the loopback interface. A sidecar's address cannot be listed", sc)
			}
		}
	}
	l.TCPIPs = slices.Clone(spec.Layout.Addresses)
	for _, bind := range spec.Layout.Binds {
		l.Binds = append(l.Binds, bind.Listen+"="+strconv.Itoa(bind.Number))
	}
	if len(l.Binds) > 0 {
		l.ForwardProxy = net.JoinHostPort(s.ProxyInside, strconv.Itoa(proxywire.RawTCPPort))
	}
	return l, nil
}

// appleRunExtras is RunExtras for Apple's runtime. The agent joins the agent's
// network with the proxy as its DNS server, publishes nothing, and starts through
// the lock. It takes no address of its own: there is no --ip.
func (s *NetSession) appleRunExtras(token string) *RunExtras {
	life := []string{net.JoinHostPort(s.ProxyInside, strconv.Itoa(proxywire.LifelinePort))}
	if s.Gateway != "" {
		life = append(life, net.JoinHostPort(s.GatewayInside, strconv.Itoa(gitwire.LifelinePort)))
	}
	if s.Lock != nil && len(s.Lock.Binds) > 0 {
		// The forwarder of the tcp entries, which the lock starts, listens here once every
		// bind is up. hold connects before the agent starts, so the agent never starts first,
		// and the forwarder ends when the container does. It is the holder's mechanism.
		life = append(life, net.JoinHostPort("127.0.0.1", strconv.Itoa(HolderLifelinePort)))
	}
	x := &RunExtras{
		Env: []string{
			"CCODOLO_LIFELINE=" + strings.Join(life, " "),
			netproof.EnvVar + "=" + s.First.String(),
			netproof.TargetsEnvVar + "=" + strings.Join(s.ProofTargets, " "),
		},
		NoPublish: true,
		Network:   s.Inside,
		DNS:       s.ProxyInside,
		Lock:      s.Lock,
	}
	if s.Gateway != "" {
		x.Env = append(x.Env,
			"CCODOLO_GIT_GATEWAY="+net.JoinHostPort(s.GatewayInside, strconv.Itoa(gitwire.SSHPort)),
			"CCODOLO_GIT_HOST="+s.GitReply.HostKey)
		x.Secrets = []secrets.Var{{Name: GitSessionVar, Value: token}}
	}
	return x
}

// lockEnvironmentNames are the names of every variable that the container will be
// given, for checkLockEnvironment: [environment], passthrough_vars, the secrets,
// and the NAME=value entries that ccodolo adds.
func lockEnvironmentNames(cfg *config.Config, secretNames []string, extras *RunExtras) []string {
	var names []string
	for k := range cfg.Environment {
		names = append(names, k)
	}
	names = append(names, cfg.PassthroughVars...)
	names = append(names, secretNames...)
	if extras != nil {
		for _, e := range extras.Env {
			name, _, _ := strings.Cut(e, "=")
			names = append(names, name)
		}
	}
	return names
}

// LockContainerArgs are the flags that the route lock needs on the agent's
// container, for scripts/verify/netsession, which starts an agent the way a launch
// would. runArgs adds the same ones.
func (s *NetSession) LockContainerArgs() []string {
	return lockContainerArgs(s.Lock != nil && s.Lock.lowPorts())
}

// LockArgs are the arguments of lock.sh after the image, up to and including the
// "--" before the command, for the same program.
func (s *NetSession) LockArgs(workdir string) []string {
	if s.Lock == nil {
		return nil
	}
	return s.Lock.args(workdir, nil)
}
