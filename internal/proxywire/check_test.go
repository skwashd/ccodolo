package proxywire

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxymem"
)

func policyOf(t *testing.T, allow, tcp []string) *netpolicy.Policy {
	t.Helper()
	p, err := netpolicy.Build(netpolicy.Input{Agent: "claude", Unknown: "deny", Allow: allow, TCP: tcp})
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

// Each refusal that "load" makes for a reason the host could know is the one
// function that the host calls before the build.
func TestCheckLoadRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		allow, tcp []string
		ports      []int
		want       string
		port       int
	}{
		"a published port the proxy uses":     {ports: []int{443}, want: "used by the proxy", port: 443},
		"the lifeline port":                   {ports: []int{7000}, want: "used by the proxy", port: 7000},
		"a published port that is not one":    {ports: []int{70000}, want: "is not a port", port: 70000},
		"a published port also in allow":      {allow: []string{"api.example.com:8443"}, ports: []int{8443}, want: "also a port in allow", port: 8443},
		"a published port twice":              {ports: []int{3000, 3000}, want: "listed twice", port: 3000},
		"a port in allow that the proxy uses": {allow: []string{"api.example.com:9090"}, want: "allow names port 9090", port: 9090},
		"a name in both allow and tcp":        {allow: []string{"db.example.com:443"}, tcp: []string{"db.example.com:5432"}, want: "in both allow and tcp"},
	} {
		t.Run(name, func(t *testing.T) {
			err := CheckLoad(policyOf(t, tc.allow, tc.tcp), tc.ports, ReservedPorts(), 0)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			var pe *PortError
			if tc.port != 0 && (!errors.As(err, &pe) || pe.Port != tc.port) {
				t.Errorf("not a PortError for %d: %v", tc.port, err)
			}
		})
	}
	if err := CheckLoad(policyOf(t, []string{"api.example.com:8443"}, []string{"db.example.com:5432", "10.20.0.15:5432"}), []int{3000, 8080}, ReservedPorts(), 0); err != nil {
		t.Errorf("a good launch was refused: %v", err)
	}
}

// max_connections is 0 for unset, and else from the least to the most that proxymem gives. The host
// and the proxy run this one function, and the message names the key.
func TestCheckConnectionsAndCheckLoad(t *testing.T) {
	for _, n := range []int{0, proxymem.MinConns, 16, 64, proxymem.MaxConnsLimit} {
		if err := CheckConnections(n); err != nil {
			t.Errorf("%d: %v", n, err)
		}
		if err := CheckLoad(policyOf(t, []string{"api.example.com"}, nil), nil, ReservedPorts(), n); err != nil {
			t.Errorf("CheckLoad with %d: %v", n, err)
		}
	}
	for _, n := range []int{-5, -1, 1, proxymem.MinConns - 1, proxymem.MaxConnsLimit + 1, 1 << 30} {
		err := CheckConnections(n)
		if err == nil || !strings.Contains(err.Error(), "max_connections") || !strings.Contains(err.Error(), "from 8 to 128") {
			t.Errorf("%d: err = %v", n, err)
		}
		if err := CheckLoad(policyOf(t, []string{"api.example.com"}, nil), nil, ReservedPorts(), n); err == nil {
			t.Errorf("CheckLoad accepted %d", n)
		}
	}
}

// The limit is in the load document when it is set, and not when it is not, so a launch that
// does not set it sends the document that it always sent. A document from before the key reads as 0.
func TestMaxConnectionsTravelsInTheLoadDocument(t *testing.T) {
	req := LoadRequest{Project: "p", Policy: json.RawMessage(`{}`), InsideIP: "10.0.0.2", CACert: "CERT"}
	plain, err := EncodeLoad(req, []byte("KEY"))
	if err != nil || bytes.Contains(plain, []byte("max_connections")) {
		t.Fatalf("a document with none has the key: %v %s", err, plain)
	}
	withSecrets, err := EncodeLoadSecrets(req, []byte("KEY"), []SecretValue{{Name: "A", Value: []byte("v"), Placeholder: []byte("p")}})
	if err != nil || bytes.Contains(withSecrets, []byte("max_connections")) {
		t.Fatalf("a document with secrets and none has the key: %v", err)
	}
	req.MaxConnections = 16
	for name, doc := range map[string]func() ([]byte, error){
		"plain": func() ([]byte, error) { return EncodeLoad(req, []byte("KEY")) },
		"with secrets": func() ([]byte, error) {
			return EncodeLoadSecrets(req, []byte("KEY"), []SecretValue{{Name: "A", Value: []byte("v"), Placeholder: []byte("p")}})
		},
	} {
		b, err := doc()
		if err != nil {
			t.Fatal(err)
		}
		var got LoadRequest
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&got); err != nil || got.MaxConnections != 16 {
			t.Errorf("%s: %v, max_connections = %d", name, err, got.MaxConnections)
		}
	}
	var old LoadRequest
	if err := json.Unmarshal(plain, &old); err != nil || old.MaxConnections != 0 || proxymem.Conns(old.MaxConnections) != 64 {
		t.Errorf("an older document: %v, %d", err, old.MaxConnections)
	}
}
