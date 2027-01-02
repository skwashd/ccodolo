package docker

import (
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/sidecar"
)

// The shape of `docker network inspect` that the read back depends on, written
// from the Network object of the Engine API (see net_argv.go for the URLs). It
// was not recorded from a server: no Docker has run here.
func TestParseNetworkDetailsFromAnInspectOutput(t *testing.T) {
	ds, err := parseNetworkDetails(readTestdata(t, "docker-network-inside.json"))
	if err != nil || len(ds) != 1 {
		t.Fatalf("%v, %v", ds, err)
	}
	d := ds[0]
	want := netip.MustParsePrefix("172.25.125.0/24")
	if d.Driver != "bridge" || !d.Internal || d.EnableIPv6 || len(d.Subnets) != 1 || d.Subnets[0] != want {
		t.Errorf("detail = %+v", d)
	}
	if got := d.Members["ccodolosc-proxy-a1b2c3d4"]; got.String() != "172.25.125.2" {
		t.Errorf("members = %v", d.Members)
	}
	if err := d.checkIsolated("n", want); err != nil {
		t.Errorf("the recorded network was refused: %v", err)
	}
	if err := d.checkNoneAtFirst(netip.MustParseAddr("172.25.125.1")); err != nil {
		t.Errorf("the first address is free: %v", err)
	}
	if err := d.checkNoneAtFirst(netip.MustParseAddr("172.25.125.2")); err == nil || !strings.Contains(err.Error(), "ccodolosc-proxy-a1b2c3d4") {
		t.Errorf("the proxy's address was not said to be taken: %v", err)
	}
	if _, err := parseNetworkDetails([]byte("not json")); err == nil {
		t.Error("garbage was parsed")
	}
}

func TestParseSubnets(t *testing.T) {
	got, err := parseSubnets(readTestdata(t, "docker-network-inside.json"))
	if err != nil || len(got) != 1 || got[0].String() != "172.25.125.0/24" {
		t.Errorf("subnets = %v, %v", got, err)
	}
}

func TestNetworkArgvBuilders(t *testing.T) {
	if got := strings.Join(networkConnectArgs("n", "c", ""), " "); got != "network connect n c" {
		t.Errorf("connect = %q", got)
	}
	if got := strings.Join(networkConnectArgs("n", "c", "10.0.0.2"), " "); got != "network connect --ip 10.0.0.2 n c" {
		t.Errorf("connect with ip = %q", got)
	}
	if got := strings.Join(networkInspectArgs("n"), " "); got != "network inspect n" {
		t.Errorf("inspect = %q", got)
	}
	if got := strings.Join(serverVersionArgs(), "|"); got != "version|--format|{{.Server.Version}}" {
		t.Errorf("version = %q", got)
	}
}

func TestChooseInsideSubnet(t *testing.T) {
	// Deterministic for an id, and the same twice.
	a, err := ChooseInsideSubnet("a1b2c3d4", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := ChooseInsideSubnet("a1b2c3d4", nil, nil); a != b {
		t.Errorf("not deterministic: %s then %s", a, b)
	}
	if other, _ := ChooseInsideSubnet("00000000", nil, nil); other == a {
		t.Logf("two ids chose %s", a)
	}
	if a.Bits() != 24 {
		t.Errorf("subnet = %s", a)
	}

	// An address in each private range is never inside the choice, whichever way the
	// choice starts: the listed address is put in the very subnet that would be
	// chosen with none listed.
	for _, listed := range []string{"10.20.0.15", "172.16.3.4", "172.25.125.9", "172.31.255.254", "192.168.4.9", "192.168.0.1"} {
		t.Run(listed, func(t *testing.T) {
			ip := netip.MustParseAddr(listed)
			for _, id := range []string{"a1b2c3d4", "00000000", "ffffffff", "12345678"} {
				got, err := ChooseInsideSubnet(id, []netip.Addr{ip}, nil)
				if err != nil || got.Contains(ip) {
					t.Errorf("id %s: subnet %s holds %s (%v)", id, got, ip, err)
				}
			}
			// And with the address in the subnet that would have been chosen.
			want, _ := ChooseInsideSubnet("a1b2c3d4", nil, nil)
			inWant := want.Masked().Addr().Next().Next().Next().Next().Next()
			got, err := ChooseInsideSubnet("a1b2c3d4", []netip.Addr{inWant}, nil)
			if err != nil || got == want || got.Contains(inWant) {
				t.Errorf("with %s listed the choice was %s (%v), the same as without", inWant, got, err)
			}
		})
	}

	// Networks that Docker has are skipped, wholly or partly.
	want, _ := ChooseInsideSubnet("a1b2c3d4", nil, nil)
	for _, used := range []string{want.String(), "172.16.0.0/12", "172.25.0.0/16", "172.25.125.128/25"} {
		got, err := ChooseInsideSubnet("a1b2c3d4", nil, []netip.Prefix{netip.MustParsePrefix(used)})
		if err != nil || got.Overlaps(netip.MustParsePrefix(used)) {
			t.Errorf("with %s in use the choice was %s (%v)", used, got, err)
		}
	}

	// The whole of the first pool taken moves on to the next, and nothing free is an error.
	got, err := ChooseInsideSubnet("a1b2c3d4", nil, []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12")})
	if err != nil || !netip.MustParsePrefix("192.168.0.0/16").Contains(got.Addr()) {
		t.Errorf("with the first pool in use the choice was %s (%v)", got, err)
	}
	all := []netip.Prefix{netip.MustParsePrefix("172.16.0.0/12"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("10.0.0.0/8")}
	if _, err := ChooseInsideSubnet("a1b2c3d4", nil, all); err == nil {
		t.Error("a subnet was chosen with every pool in use")
	}
}

func TestInsideAddresses(t *testing.T) {
	a, err := insideAddressesOf(netip.MustParsePrefix("172.25.125.0/24"))
	if err != nil || a.First.String() != "172.25.125.1" || a.Proxy.String() != "172.25.125.2" || a.Holder.String() != "172.25.125.3" {
		t.Errorf("addresses = %+v, %v", a, err)
	}
	if _, err := insideAddressesOf(netip.MustParsePrefix("172.25.0.0/16")); err == nil {
		t.Error("a /16 was accepted")
	}
}

func TestSidecarSpecFieldsAreRefusedOnApple(t *testing.T) {
	for _, spec := range []SidecarSpec{
		{Role: RoleProxy, ID: "a", Image: "i", Network: "n", Sysctls: []string{"x=1"}},
		{Role: RoleProxy, ID: "a", Image: "i", Network: "n", User: "65532:65532"},
		{Role: RoleHolder, ID: "a", Image: "i", Network: "n", DNS: "1.2.3.4"},
		{Role: RoleHolder, ID: "a", Image: "i", Network: "n", IP: "1.2.3.4"},
		{Role: RoleHolder, ID: "a", Image: "i", Network: "n", Entrypoint: "/x"},
		{Role: RoleProxy, ID: "a", Image: "i", Network: "n", AddHosts: []string{HostGatewayAddHost}},
	} {
		if _, err := sidecarRunArgs(RuntimeApple, spec); err == nil {
			t.Errorf("Apple accepted %+v", spec)
		}
	}
}

// The helper's path in the sidecar images, as the sidecar package knows it.
func TestHelperEntrypointIsTheImagesHelper(t *testing.T) {
	if helperEntrypoint != sidecar.HelperPath {
		t.Errorf("helperEntrypoint = %q, sidecar.HelperPath = %q", helperEntrypoint, sidecar.HelperPath)
	}
}

// --add-host is on the proxy's argv when the spec asks for it, and on no other
// sidecar's: the holder and the agent are never given a route to the host.
func TestProxyAddHostIsOnlyWhenAsked(t *testing.T) {
	plain, err := sidecarRunArgs(RuntimeDocker, SidecarSpec{Role: RoleProxy, ID: "a", Image: "i", Network: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(plain, "--add-host") {
		t.Errorf("a proxy with no judge on the host has --add-host: %v", plain)
	}
	with, err := sidecarRunArgs(RuntimeDocker, SidecarSpec{Role: RoleProxy, ID: "a", Image: "i", Network: "n", AddHosts: []string{HostGatewayAddHost}})
	if err != nil {
		t.Fatal(err)
	}
	i := slices.Index(with, "--add-host")
	if i < 0 || with[i+1] != "host.docker.internal=host-gateway" {
		t.Errorf("argv = %v", with)
	}
	if i > slices.Index(with, "i") {
		t.Error("--add-host is after the image, where it would be an argument of the program")
	}
	if got := holderRunSpec("a", "i", "n", "10.0.0.3", "10.0.0.2", "10.0.0.2:7001", nil); len(got.AddHosts) != 0 {
		t.Errorf("the holder has add hosts: %v", got.AddHosts)
	}
}

// With nothing configured the proxy gets the formula's value on both runtimes, and
// a configured value goes through as it is written.
func TestProxyMemory(t *testing.T) {
	if arg, mib := ProxyMemory("", 0); arg != "2421m" || mib != 2421 {
		t.Errorf("default = %q, %d", arg, mib)
	}
	if arg, mib := ProxyMemory("4g", 0); arg != "4g" || mib != 4096 {
		t.Errorf("4g = %q, %d", arg, mib)
	}
	if arg, mib := ProxyMemory("600mb", 0); arg != "600mb" || mib != 600 {
		t.Errorf("600mb = %q, %d", arg, mib)
	}
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		args, err := sidecarRunArgs(rt, SidecarSpec{Role: RoleProxy, ID: "a", Image: "i", Network: "n", Memory: "3g"})
		if err != nil && rt == RuntimeDocker {
			t.Fatal(err)
		}
		if rt == RuntimeApple {
			// Apple's sidecars take --memory for the proxy, and nothing else of the Docker set.
			if err != nil || !slices.Contains(args, "--memory") || args[slices.Index(args, "--memory")+1] != "3g" {
				t.Errorf("apple: %v %v", args, err)
			}
			continue
		}
		if args[slices.Index(args, "--memory")+1] != "3g" {
			t.Errorf("docker: %v", args)
		}
	}
	// A sidecar that sets no memory keeps the default of its runtime.
	if args, err := sidecarRunArgs(RuntimeApple, SidecarSpec{Role: RoleGitGateway, ID: "a", Image: "i", Network: "n"}); err != nil || slices.Contains(args, "--memory") {
		t.Errorf("apple gateway: %v %v", args, err)
	}
}
