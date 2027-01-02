package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"

	"github.com/skwashd/ccodolo/internal/gitwire"
	"github.com/skwashd/ccodolo/internal/netproof"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// PortMap is one entry of ports: a port on the host's loopback address, passed
// to a port of the agent.
type PortMap struct{ Host, Container int }

// NetSessionSpec is what a launch with [network] on gives StartNetwork.
type NetSessionSpec struct {
	// ID is the session id, from NewSessionID.
	ID string
	// Project is the project's name, for the label on the proxy and the gateway.
	Project string
	// ProxyImage is the proxy image, already resolved, pulled and checked. The
	// holder and the container that adds addresses run from it as well.
	ProxyImage string
	// ProxyMemory is the --memory value of the proxy: [network] proxy_memory, as ProxyMemory
	// reads it. Empty means the memory that the formula gives for MaxConnections.
	ProxyMemory string
	// MaxConnections is [network] max_connections, 0 when it is not set. It sets the proxy's
	// memory when ProxyMemory is empty. The proxy is given it in the load document too.
	MaxConnections int
	// GatewayImage is the git gateway image, or empty when [git] is off.
	GatewayImage string
	// LogDir is the project's sidecar/logs directory, which the proxy and the
	// gateway write their logs to. It is the only mount of either.
	LogDir string
	// CacheDir is the project's sidecar/cache directory. The proxy has it writable, because
	// it refreshes the bad site and repository lists, and the gateway has it read only. It
	// holds nothing but copies of lists. Empty means no lists: no extra argument or mount.
	CacheDir string
	// TCPIPs are the IP addresses among the tcp entries: the agent's subnet
	// is chosen so that none is in it.
	TCPIPs []netip.Addr
	// Layout is where each tcp entry lives in the agent's network. Any bind
	// makes a holder, and any address is added to its loopback interface.
	Layout rawtcp.Layout
	// Ports are the published ports. The proxy publishes them, because a port
	// cannot be published from a container that is only on an internal network,
	// and the agent, which is, publishes none.
	Ports []PortMap
	// LoadProxy makes the document that the proxy's "load" reads, from the
	// proxy's address on the two networks. It holds the CA's private key, so
	// StartNetwork clears what it returns once it has been sent.
	LoadProxy func(insideIP, outsideIP string) ([]byte, error)
	// ProxyAddHosts are the --add-host values of the proxy: "host.docker.internal=host-gateway"
	// when the judge's URL names that host, so the proxy's own call reaches the host on Linux.
	// It is the proxy's only. The agent has an isolated network and no route to the host, and
	// the holder and the container that adds addresses are given nothing.
	ProxyAddHosts []string
	// GitDoc is the document that the gateway's "load" reads, with the key. The
	// caller makes it and clears it after StartNetwork returns. Nil when [git]
	// is off.
	GitDoc []byte
}

// NetSession is a running proxy sidecar, with a git gateway and a holder when
// they are on, and the two networks that they are on.
type NetSession struct {
	b Backend
	// ID is the session id.
	ID string
	// Inside is the agent's network, which is internal and has the host off
	// it. Outside is the ordinary network that the sidecars reach out on.
	Inside, Outside string
	// Proxy, Gateway and Holder are the names of the containers. Gateway and
	// Holder are empty when there is none.
	Proxy, Gateway, Holder string
	// Subnet is the agent's network, and First its first address, which
	// nothing holds: the agent's proof connects to it and must fail.
	Subnet netip.Prefix
	// OutsideSubnet is the subnet of the outside network, which only Apple's runtime reads: it
	// chooses the subnet, and a tcp address in it cannot be listed.
	OutsideSubnet netip.Prefix
	First         netip.Addr
	// ProxyInside, ProxyOutside and GatewayInside are the sidecars' addresses.
	ProxyInside, ProxyOutside, GatewayInside string
	// ProofTargets are the public addresses of the agent's proof, none of them one that a
	// tcp entry puts on the loopback interface. Agent is the address that the agent takes
	// on the agent's network when it has no holder.
	ProofTargets []string
	Agent        string
	// ProxyReply is what the proxy's "load" said, and GitReply the gateway's.
	ProxyReply proxywire.LoadReply
	GitReply   gitwire.LoadReply
	// Published says whether the proxy publishes the agent's ports, which
	// the agent's own argv must then leave out.
	Published bool
	// Lock is the route lock of the agent's container, on Apple's runtime. Nil on
	// Docker, which has the host off the agent's network instead.
	Lock *LockSpec

	once sync.Once
	err  error
}

// StartNetwork makes the session of a launch with [network] on Docker, in this
// order, and when it returns an error everything it made is gone, on a failure
// and on Ctrl+C alike:
//
//  1. Read the server's version, and stop unless it is 28.0 or later.
//  2. Choose the agent's subnet and make the two networks. Read the agent's
//     network back, and stop unless it is internal, a bridge, isolated, and has
//     the subnet that was asked for.
//  3. Start the proxy on the outside network with its published ports, connect
//     it to the inside network at a fixed address, and send it its settings.
//  4. With [git], start the gateway the same way and send it its settings.
//  5. With a tcp entry, start the holder on the inside network, and run the one
//     shot container that adds the listed IP addresses to its loopback
//     interface. The holder's forwarder listens when they are there, and opens
//     the lifeline that the agent waits for when it does.
//  6. Read the inside network back again, and stop if anything holds its first
//     address.
//
// Apple's runtime has its own, startNetworkApple, which makes no fixed addresses and
// has no holder: see net_apple.go.
func (b Backend) StartNetwork(ctx context.Context, spec NetSessionSpec) (*NetSession, error) {
	if b.Runtime == RuntimeApple {
		return b.startNetworkApple(ctx, spec)
	}
	if b.Runtime != RuntimeDocker {
		return nil, fmt.Errorf("[network] is not ready on the %s runtime", b.Runtime)
	}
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
	if len(spec.Layout.Binds) > 0 {
		s.Holder = SidecarName(RoleHolder, spec.ID)
	}

	// 1. The server's version. Nothing is made yet, so a stop here leaves
	// nothing behind.
	out, err := b.call(ctx, serverVersionArgs(), nil)
	if err != nil {
		return nil, fmt.Errorf("reading the Docker server's version: %w", err)
	}
	if err := checkServerVersion(out); err != nil {
		return nil, err
	}
	targets, err := netproof.PublicTargets(spec.TCPIPs)
	if err != nil {
		return nil, err
	}
	s.ProofTargets = targets

	// From here a failure removes whatever was made. A cancel can land after
	// the runtime made something but before it answered, so every step that
	// makes anything is followed by the same removal.
	fail := func(err error) (*NetSession, error) {
		_ = s.Stop()
		return nil, err
	}

	// 2. The networks. The outside one takes a subnet from Docker's default pools, which can
	// be any /16 of 172.17.0.0/12 or a block of 192.168.0.0/16 (https://docs.docker.com/engine/network/#subnet-allocation),
	// so it is made first, and the agent's subnet is chosen after it exists, from every subnet
	// that is in use. Another launch can still take the choice in the meantime: Docker then
	// refuses the subnet, and the choice is made again.
	if _, err := b.call(ctx, networkCreateArgs(b.Runtime, spec.ID), nil); err != nil {
		return fail(fmt.Errorf("creating the session network: %w", err))
	}
	var addrs insideAddresses
	for attempt := 0; ; attempt++ {
		used, err := b.usedSubnets(ctx)
		if err != nil {
			return fail(err)
		}
		salt := spec.ID
		if attempt > 0 {
			salt += "#" + strconv.Itoa(attempt)
		}
		subnet, err := ChooseInsideSubnet(salt, spec.TCPIPs, used)
		if err != nil {
			return fail(err)
		}
		if addrs, err = insideAddressesOf(subnet); err != nil {
			return fail(err)
		}
		s.Subnet, s.First, s.Agent = subnet, addrs.First, addrs.Agent.String()
		_, err = b.call(ctx, insideNetworkCreateArgs(spec.ID, subnet), nil)
		if err == nil {
			break
		}
		if !isPoolOverlap(err) || attempt+1 >= subnetAttempts {
			return fail(fmt.Errorf("creating the agent's network: %w", err))
		}
	}
	if err := s.readBackInside(ctx, false); err != nil {
		return fail(err)
	}

	// 3. The proxy.
	proxySpec := SidecarSpec{
		Role: RoleProxy, ID: spec.ID, Project: spec.Project, Image: spec.ProxyImage, Network: s.Outside,
		Args:    []string{"-log-dir", proxyLogDir, "-session", spec.ID},
		Mounts:  []SidecarMount{{Host: spec.LogDir, Container: proxyLogDir}},
		Tmpfs:   []SidecarTmpfs{{Path: proxywire.RunDir, UID: sidecarUID, GID: sidecarUID, Mode: "0700", NoSize: true}},
		User:    "65532:65532",
		Memory:  spec.proxyMemoryArg(),
		Sysctls: []string{unprivilegedPortSysctl},
		Publish: publishArgs(spec.Ports), AddHosts: spec.ProxyAddHosts,
	}
	proxySpec.addLists(spec.CacheDir)
	if err := b.StartSidecar(ctx, proxySpec); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if _, err := b.call(ctx, networkConnectArgs(s.Inside, s.Proxy, addrs.Proxy.String()), nil); err != nil {
		return fail(fmt.Errorf("connecting the proxy to the agent's network: %w", err))
	}
	if s.ProxyOutside, err = b.SidecarAddress(ctx, s.Proxy, s.Outside); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if s.ProxyInside, err = b.SidecarAddress(ctx, s.Proxy, s.Inside); err != nil {
		return fail(fmt.Errorf("starting the proxy: %w", err))
	}
	if s.ProxyInside != addrs.Proxy.String() {
		return fail(fmt.Errorf("the proxy has %s on the agent's network, and ccodolo asked for %s", s.ProxyInside, addrs.Proxy))
	}
	if err := s.loadProxy(ctx, spec); err != nil {
		return fail(err)
	}

	// 4. The gateway: on the outside network, to reach the forge, and on the
	// inside network, so that the agent can reach it.
	if s.Gateway != "" {
		if err := b.StartSidecar(ctx, gatewayStartSpec(spec.ID, spec.Project, spec.GatewayImage, s.Outside, spec.LogDir, spec.CacheDir)); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if _, err := b.call(ctx, networkConnectArgs(s.Inside, s.Gateway, addrs.Gateway.String()), nil); err != nil {
			return fail(fmt.Errorf("connecting the git gateway to the agent's network: %w", err))
		}
		if _, err := b.SidecarAddress(ctx, s.Gateway, s.Outside); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if s.GatewayInside, err = b.SidecarAddress(ctx, s.Gateway, s.Inside); err != nil {
			return fail(fmt.Errorf("starting the git gateway: %w", err))
		}
		if s.GatewayInside != addrs.Gateway.String() {
			return fail(fmt.Errorf("the git gateway has %s on the agent's network, and ccodolo asked for %s", s.GatewayInside, addrs.Gateway))
		}
		if s.GitReply, err = b.loadGateway(ctx, s.Gateway, spec.GitDoc); err != nil {
			return fail(err)
		}
	}

	// 5. The holder, with a tcp entry.
	if s.Holder != "" {
		binds := make([]string, len(spec.Layout.Binds))
		for i, bind := range spec.Layout.Binds {
			binds[i] = bind.Listen + "=" + strconv.Itoa(bind.Number)
		}
		proxyAddr := net.JoinHostPort(s.ProxyInside, strconv.Itoa(proxywire.RawTCPPort))
		if err := b.StartSidecar(ctx, holderRunSpec(spec.ID, spec.ProxyImage, s.Inside, addrs.Holder.String(), s.ProxyInside, proxyAddr, binds)); err != nil {
			return fail(fmt.Errorf("starting the holder: %w", err))
		}
		hold, err := b.SidecarAddress(ctx, s.Holder, s.Inside)
		if err != nil {
			return fail(fmt.Errorf("starting the holder: %w", err))
		}
		if hold != addrs.Holder.String() {
			return fail(fmt.Errorf("the holder has %s on the agent's network, and ccodolo asked for %s", hold, addrs.Holder))
		}
		if len(spec.Layout.Addresses) > 0 {
			if _, err := b.call(ctx, addrRunArgs(spec.ID, spec.ProxyImage, s.Holder, spec.Layout.Addresses), nil); err != nil {
				return fail(fmt.Errorf("adding the tcp addresses to the agent's network: %w", err))
			}
		}
	}

	// 6. Read the agent's network back once more, now that its members are on it.
	if err := s.readBackInside(ctx, true); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	return s, nil
}

// loadProxy sends the proxy its settings, which hold the CA's key, and reads its
// reply. The document is cleared as soon as it has been sent.
func (s *NetSession) loadProxy(ctx context.Context, spec NetSessionSpec) error {
	doc, err := spec.LoadProxy(s.ProxyInside, s.ProxyOutside)
	if err != nil {
		return fmt.Errorf("making the proxy's settings: %w", err)
	}
	reply, err := s.b.Load(ctx, s.Proxy, proxywire.BinaryPath, doc)
	clear(doc)
	if err != nil {
		return fmt.Errorf("sending the proxy its settings: %w", err)
	}
	if err := json.Unmarshal(reply, &s.ProxyReply); err != nil {
		return errors.New("the proxy's answer could not be read")
	}
	if s.ProxyReply.Version != proxywire.Version {
		return fmt.Errorf("the proxy speaks interface version %d and this ccodolo speaks %d. Use a proxy image from the same release", s.ProxyReply.Version, proxywire.Version)
	}
	return nil
}

// readBackInside reads the agent's network from the server and checks it. With
// members it also checks that nothing is at the first address.
func (s *NetSession) readBackInside(ctx context.Context, members bool) error {
	out, err := s.b.call(ctx, networkInspectArgs(s.Inside), nil)
	if err != nil {
		return fmt.Errorf("reading back the agent's network: %w", err)
	}
	details, err := parseNetworkDetails(out)
	if err != nil {
		return err
	}
	if len(details) != 1 {
		return fmt.Errorf("reading back the agent's network: want one network, got %d", len(details))
	}
	if err := details[0].checkIsolated(s.Inside, s.Subnet); err != nil {
		return err
	}
	if members {
		return details[0].checkNoneAtFirst(s.First)
	}
	return nil
}

// usedSubnets lists the subnets of every network, so the agent's does not
// overlap one.
func (b Backend) usedSubnets(ctx context.Context) ([]netip.Prefix, error) {
	out, err := b.call(ctx, allNetworksArgs(), nil)
	if err != nil {
		return nil, fmt.Errorf("listing Docker's networks: %w", err)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	// One at a time: `docker network inspect a b` exits non zero when any one is gone,
	// and another launch can end between the listing and the reading. A network that
	// is gone has no subnet in use, so it is skipped. Any other error stops the launch.
	var all []netip.Prefix
	for _, id := range ids {
		out, err := b.call(ctx, networkInspectArgs(id), nil)
		if err != nil {
			if ctx.Err() == nil && isNoSuchNetwork(err) {
				continue
			}
			return nil, fmt.Errorf("reading Docker's network %s: %w", id, err)
		}
		subnets, err := parseSubnets(out)
		if err != nil {
			return nil, err
		}
		all = append(all, subnets...)
	}
	return all, nil
}

// subnetAttempts bounds how often the agent's subnet is chosen again after Docker
// refuses it for overlapping another network.
const subnetAttempts = 5

// isPoolOverlap reports Docker's refusal of a subnet that overlaps another network's:
// "Pool overlaps with other one on this address space" (moby,
// daemon/libnetwork/ipamapi/contract.go, ErrPoolOverlap).
func isPoolOverlap(err error) bool {
	return err != nil && strings.Contains(err.Error(), "Pool overlaps with other one on this address space")
}

// isNoSuchNetwork reports that a network is gone: the daemon says "network X not
// found" (moby, daemon/libnetwork/error.go, ErrNoSuchNetwork) and the client says "No such
// network: X".
func isNoSuchNetwork(err error) bool {
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "no such network") || (strings.Contains(m, "network ") && strings.Contains(m, " not found"))
}

func publishArgs(ports []PortMap) []string {
	out := make([]string, len(ports))
	for i, p := range ports {
		out[i] = fmt.Sprintf("127.0.0.1:%d:%d", p.Host, p.Container)
	}
	return out
}

// Stop removes everything the session made: the holder, the container that
// adds addresses, the gateway and the proxy, then both networks. It is safe to
// call more than once, and it runs on a context of its own, so Ctrl+C cannot cut
// it short. Every piece is tried, whether it was made or not, because a cancel
// can land after the runtime made something and before it said so. It returns
// the error of a network's removal, if any.
func (s *NetSession) Stop() error {
	s.once.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), cleanupTimeout)
		defer cancel()
		for _, role := range []string{RoleHolder, RoleAddr, RoleGitGateway, RoleProxy} {
			s.b.StopSidecar(ctx, role, s.ID)
		}
		var errs []error
		for _, name := range []string{s.Inside, s.Outside} {
			if _, err := s.b.call(ctx, networkRemoveArgs(s.b.Runtime, name), nil); err != nil {
				errs = append(errs, err)
			}
		}
		s.err = errors.Join(errs...)
	})
	return s.err
}

// RunExtras returns what the agent container needs. With a holder the agent
// joins the holder's network, and it takes no network, DNS server or port of its
// own: Docker refuses them in that mode. Without one it joins the agent's
// network with the proxy as its DNS server. Either way it publishes no port,
// which the proxy does.
//
// The lifeline lists every sidecar, and the proof's variable is the network's
// first address. The certificate variables are the launch's to add.
func (s *NetSession) RunExtras(token string) *RunExtras {
	if s.Lock != nil {
		// No Session on Apple's runtime yet: the label would change the
		// argv that its golden test pins, which the work on that runtime owns.
		return s.appleRunExtras(token)
	}
	life := []string{net.JoinHostPort(s.ProxyInside, strconv.Itoa(proxywire.LifelinePort))}
	if s.Gateway != "" {
		life = append(life, net.JoinHostPort(s.GatewayInside, strconv.Itoa(gitwire.LifelinePort)))
	}
	if s.Holder != "" {
		life = append(life, net.JoinHostPort("127.0.0.1", strconv.Itoa(HolderLifelinePort)))
	}
	x := &RunExtras{
		Env: []string{
			"CCODOLO_LIFELINE=" + strings.Join(life, " "),
			netproof.EnvVar + "=" + s.First.String(),
			netproof.TargetsEnvVar + "=" + strings.Join(s.ProofTargets, " "),
		},
		NoPublish: true,
		Session:   s.ID,
	}
	if s.Holder != "" {
		x.JoinContainer = s.Holder
	} else {
		x.Network, x.DNS, x.IP = s.Inside, s.ProxyInside, s.Agent
	}
	if s.Gateway != "" {
		x.Env = append(x.Env,
			"CCODOLO_GIT_GATEWAY="+net.JoinHostPort(s.GatewayInside, strconv.Itoa(gitwire.SSHPort)),
			"CCODOLO_GIT_HOST="+s.GitReply.HostKey)
		x.Secrets = []secrets.Var{{Name: GitSessionVar, Value: token}}
	}
	return x
}

// addLists gives the proxy the project's sidecar/cache directory, writable, and tells it
// where it is. With no directory it changes nothing.
func (s *SidecarSpec) addLists(cacheDir string) {
	if cacheDir == "" {
		return
	}
	s.Args = append(s.Args, "-cache-dir", ListsCacheDir)
	s.Mounts = append(s.Mounts, SidecarMount{Host: cacheDir, Container: ListsCacheDir})
}

// proxyMemoryArg is the proxy's --memory value, with the default when none is set.
func (spec NetSessionSpec) proxyMemoryArg() string {
	arg, _ := ProxyMemory(spec.ProxyMemory, spec.MaxConnections)
	return arg
}
