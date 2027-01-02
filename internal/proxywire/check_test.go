package proxywire

import (
	"errors"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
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
			err := CheckLoad(policyOf(t, tc.allow, tc.tcp), tc.ports, ReservedPorts())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			var pe *PortError
			if tc.port != 0 && (!errors.As(err, &pe) || pe.Port != tc.port) {
				t.Errorf("not a PortError for %d: %v", tc.port, err)
			}
		})
	}
	if err := CheckLoad(policyOf(t, []string{"api.example.com:8443"}, []string{"db.example.com:5432", "10.20.0.15:5432"}), []int{3000, 8080}, ReservedPorts()); err != nil {
		t.Errorf("a good launch was refused: %v", err)
	}
}
