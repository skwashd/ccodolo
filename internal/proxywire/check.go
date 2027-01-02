package proxywire

import (
	"fmt"
	"slices"

	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// PortError is a refusal of a published port. The host names the `ports`
// entries that have Port.
type PortError struct {
	Port int
	Msg  string
}

func (e *PortError) Error() string { return e.Msg }

// CheckLoad is every refusal of "load" that depends on the policy and the ports
// alone, and so is known before a container exists: a port in allow that the
// proxy uses itself, a published port that is not a port, that the proxy uses,
// that allow gives to inspected traffic or that is listed twice, tcp entries
// that cannot be laid out, and a name in both allow and tcp. The proxy calls it
// when it loads, and the host calls it before the build, so the two cannot
// disagree. reserved is the ports that the proxy uses (ReservedPorts, or the
// ports of a test).
func CheckLoad(pol *netpolicy.Policy, published, reserved []int) error {
	https := ExtraHTTPSPorts(pol)
	for _, port := range https {
		if slices.Contains(reserved, port) {
			return &PortError{Port: port, Msg: fmt.Sprintf("allow names port %d, which the proxy uses itself", port)}
		}
	}
	seen := map[int]bool{}
	for _, port := range published {
		var msg string
		switch {
		case port < 1 || port > 65535:
			msg = fmt.Sprintf("published port %d is not a port", port)
		case slices.Contains(reserved, port):
			msg = fmt.Sprintf("published port %d is used by the proxy. Published ports are for traffic in, and grant nothing out", port)
		case slices.Contains(https, port):
			msg = fmt.Sprintf("published port %d is also a port in allow", port)
		case seen[port]:
			msg = fmt.Sprintf("published port %d is listed twice", port)
		}
		if msg != "" {
			return &PortError{Port: port, Msg: msg}
		}
		seen[port] = true
	}
	if _, err := rawtcp.LayoutOf(TCPEntries(pol)); err != nil {
		return err
	}
	return CheckTCPNames(pol)
}

// CheckTCPNames refuses a name that is in both `tcp` and `allow`. DNS gives the
// name its loopback address for tcp, so its web traffic would never reach the
// proxy.
func CheckTCPNames(pol *netpolicy.Policy) error {
	for _, t := range pol.TCP {
		if !t.IP && pol.AllowsHost(t.Host) {
			return fmt.Errorf("%s is in both allow and tcp. The agent's DNS gives it a loopback address for tcp, so its web traffic would never reach the proxy. List it in one", t.Host)
		}
	}
	return nil
}
