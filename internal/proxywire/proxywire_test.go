package proxywire

import (
	"encoding/json"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

func policy(t *testing.T, in netpolicy.Input) *netpolicy.Policy {
	t.Helper()
	in.Agent = "claude"
	p, err := netpolicy.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

func TestTCPEntriesKeepTheOrderOfTheNumbers(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "deny", TCP: []string{"primary.db.example.com:5432", "10.20.0.15:5432", "replica.db.example.com:5432"}})
	got := TCPEntries(p)
	if len(got) != len(p.TCP) {
		t.Fatalf("got %d entries", len(got))
	}
	for i, e := range got {
		if e.Host != p.TCP[i].Host || e.Port != p.TCP[i].Port || e.IP != p.TCP[i].IP {
			t.Errorf("entry %d is %+v, want %+v", i+1, e, p.TCP[i])
		}
	}
	// The layout that the forwarder and the proxy both use comes from this list alone.
	l1, err := rawtcp.LayoutOf(got)
	if err != nil {
		t.Fatal(err)
	}
	l2, _ := rawtcp.LayoutOf(TCPEntries(p))
	if len(l1.Binds) != len(l2.Binds) || l1.Binds[0] != l2.Binds[0] {
		t.Error("the layout is not the same twice")
	}
}

func TestExtraHTTPSPorts(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"a.example.com", "b.example.com:8443", "c.example.com:443", "d.example.com:80", "e.example.com:9443", "f.example.com:8443"}})
	if got := ExtraHTTPSPorts(p); !slices.Equal(got, []int{8443, 9443}) {
		t.Errorf("got %v", got)
	}
}

func TestReservedPortsHoldWhatTheDockerfileExposesAndMore(t *testing.T) {
	r := ReservedPorts()
	for _, p := range []int{53, 80, 443, 7000, 7001, 9090, InternalHTTPPort, InternalHTTPSPort} {
		if !slices.Contains(r, p) {
			t.Errorf("%d is not reserved", p)
		}
	}
}

func TestDocumentsRoundTripAndHaveTheirKind(t *testing.T) {
	req := LoadRequest{Kind: KindLoad, Version: Version, Project: "p", Policy: json.RawMessage(`{"version":1}`), InsideIP: "10.0.0.2", Ports: []int{3000}, CACert: "c", CAKey: "k"}
	b, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var back LoadRequest
	if err := json.Unmarshal(b, &back); err != nil || back.Kind != "load" || back.Ports[0] != 3000 {
		t.Errorf("%+v %v", back, err)
	}
	rb, _ := json.Marshal(ReloadRequest{Kind: KindReload, Version: Version, Policy: json.RawMessage(`{}`)})
	if !strings.Contains(string(rb), `"kind":"reload"`) || strings.Contains(string(rb), "ca_key") {
		t.Errorf("a reload carries only a policy: %s", rb)
	}
}

// The host side builds these documents, so the ccodolo binary must not link gRPC
// or the proxy through them.
func TestHostSidePackagesDoNotLinkGRPC(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/skwashd/ccodolo/internal/proxywire", "github.com/skwashd/ccodolo/internal/rawtcp", "github.com/skwashd/ccodolo/internal/netca", "github.com/skwashd/ccodolo/internal/ironpin").CombinedOutput()
	if err != nil {
		t.Skipf("go list failed: %v", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, "grpc") || strings.Contains(line, "protobuf") || strings.Contains(line, "decisiond") || strings.Contains(line, "proxysidecar") {
			t.Errorf("a host side package depends on %s", line)
		}
	}
}

func TestEncodeLoadRoundTripsAndKeepsTheKeyOutOfTheStruct(t *testing.T) {
	key := []byte("-----BEGIN PRIVATE KEY-----\nAAAA\nBBBB\n-----END PRIVATE KEY-----\n")
	req := LoadRequest{
		Project: "demo", Policy: json.RawMessage(`{"version":1}`), InsideIP: "172.30.5.2", OutsideIP: "172.18.0.2",
		Ports: []int{3000}, CACert: "CERT", CAKey: "ignored",
	}
	doc, err := EncodeLoad(req, key)
	if err != nil {
		t.Fatal(err)
	}
	var got LoadRequest
	if err := json.Unmarshal(doc, &got); err != nil {
		t.Fatal(err)
	}
	if got.Kind != KindLoad || got.Version != Version || got.CAKey != string(key) || got.InsideIP != "172.30.5.2" || got.OutsideIP != "172.18.0.2" || got.CACert != "CERT" || len(got.Ports) != 1 {
		t.Errorf("round trip = %+v", got)
	}
	if strings.Contains(string(doc), "ignored") {
		t.Error("the CAKey field of the request was sent")
	}
}
