// Package netproof is the check that "ccodolo-agent hold" makes before it
// starts the agent's command in a session with [network] on. A launch also
// reads back what the Docker server made, but that alone proves little: the
// server may have made something else than it was asked for, and a network that
// is not what ccodolo thinks is the one thing that must not go unnoticed. So
// the container proves it from the inside, in under two seconds, with three
// checks that run at once:
//
//   - a direct TCP connection to a public address fails,
//   - a TCP connection to the network's own first address, which is where the
//     host or the VM would be, fails, and
//   - a request that goes through the proxy, by name and so through DNS, gets
//     the refusal that the decision service always gives to the probe (a POST
//     with a body to plain HTTP) with its X-Ccodolo-Denied header.
//
// A failed connection alone proves little, because an address may just be down:
// that is why the third check exists, and why the launch reads the network
// back as well. Between them a network that does not isolate, a DNS server that
// is not the proxy and a proxy that allows everything are each caught.
//
// It is pure Go networking with the dialers injected, so loopback tests run
// each outcome. It imports the standard library only.
package netproof

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EnvVar is the variable that tells "ccodolo-agent hold" to run the proof. Its
// value is the first address of the agent's network. A launch with [network]
// sets it, and a launch without does not.
//
// The agent cannot skip the proof. It runs in ccodolo-startup, before session.sh
// and so before the agent exists, in the first process of the container: hold
// replaces itself with the command only when the proof has passed, and exits
// otherwise. A variable that is set and not an address fails the proof too.
const EnvVar = "CCODOLO_NET_PROOF"

// ProbeHost is the name of the request through the proxy. It is not a real
// name, and the proxy's DNS answers it as it answers every name. It is the
// same name that the proxy's own watchdog uses (a test checks).
const ProbeHost = "probe.ccodolo.invalid"

// DeniedHeader is the header that the decision service puts on a refusal. It is
// netpolicy.DeniedHeader (a test checks).
const DeniedHeader = "X-Ccodolo-Denied"

// DefaultTimeout bounds each check. The three run at once, so the whole proof
// takes about this long, and under two seconds.
const DefaultTimeout = 1500 * time.Millisecond

// DefaultPublic are the public addresses that a direct connection must not
// reach. Two, so that one that happens to be down does not weaken the check.
var DefaultPublic = []string{"1.1.1.1:443", "8.8.8.8:443"}

// firstPorts are the ports tried on the first address of the network.
var firstPorts = []int{22, 80, 443, 2375}

// Dialer opens a connection. It is net.Dialer.DialContext in production.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

// Prover runs the three checks. The zero value of each field is the
// production setting, except First, which is needed.
type Prover struct {
	// First is the first address of the agent's network, from EnvVar.
	First string
	// FirstPorts are the ports tried on First. Nil means 22, 80, 443 and 2375.
	FirstPorts []int
	// Public are the addresses ("host:port") that a direct connection must
	// not reach. Nil means DefaultPublic.
	Public []string
	// Direct opens the direct connections. Nil is a plain dialer.
	Direct Dialer
	// URL is the request through the proxy. Empty means a POST with a body to
	// http://probe.ccodolo.invalid/ .
	URL string
	// Via opens the connection of that request, and resolves its name. Nil is
	// a plain dialer, which uses the container's own resolver.
	Via Dialer
	// Timeout is the limit of each check. Zero means DefaultTimeout.
	Timeout time.Duration
}

// ParseFirst reads the value of EnvVar: an IPv4 address.
func ParseFirst(v string) (string, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(v))
	if err != nil || !a.Is4() || a.IsUnspecified() {
		return "", fmt.Errorf("%s is %q, which is not the IPv4 address of the network's first host", EnvVar, v)
	}
	return a.String(), nil
}

func defaultDialer(timeout time.Duration) Dialer {
	d := &net.Dialer{Timeout: timeout}
	return d.DialContext
}

// Run makes the three checks at once and returns nil only if all hold. The
// error names every check that did not.
func (p Prover) Run(ctx context.Context) error {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	direct := p.Direct
	if direct == nil {
		direct = defaultDialer(timeout)
	}
	via := p.Via
	if via == nil {
		via = defaultDialer(timeout)
	}
	public := p.Public
	if public == nil {
		public = DefaultPublic
	}
	ports := p.FirstPorts
	if ports == nil {
		ports = firstPorts
	}

	var (
		mu       sync.Mutex
		problems []string
		wg       sync.WaitGroup
	)
	report := func(s string) {
		mu.Lock()
		problems = append(problems, s)
		mu.Unlock()
	}
	// mustFail dials, and reports a connection that worked.
	mustFail := func(address, what string) {
		defer wg.Done()
		c, err := direct(ctx, "tcp", address)
		if err == nil {
			_ = c.Close()
			report(fmt.Sprintf("a connection to %s worked, %s", address, what))
		}
	}
	for _, a := range public {
		wg.Add(1)
		go mustFail(a, "so this container has a way out that does not go through the proxy")
	}
	for _, port := range ports {
		wg.Add(1)
		go mustFail(net.JoinHostPort(p.First, strconv.Itoa(port)),
			"so the host, or the network's gateway, can be reached from the agent's network")
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := p.viaProxy(ctx, via); err != nil {
			report(err.Error())
		}
	}()
	wg.Wait()

	if len(problems) == 0 {
		return nil
	}
	sort.Strings(problems)
	return errors.New("the network is not what ccodolo made, so the agent will not start: " + strings.Join(problems, "; "))
}

// viaProxy sends the probe and wants the refusal of the decision service: a
// 403 that carries DeniedHeader.
func (p Prover) viaProxy(ctx context.Context, via Dialer) error {
	url := p.URL
	if url == "" {
		url = "http://" + ProbeHost + "/"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader("probe"))
	if err != nil {
		return fmt.Errorf("the request through the proxy could not be made: %w", err)
	}
	req.Header.Set("Content-Type", "text/plain")
	tr := &http.Transport{Proxy: nil, DialContext: via, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("the proxy did not answer a request for %s (%v), so the name does not lead to it", ProbeHost, shortErr(err))
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode != http.StatusForbidden:
		return fmt.Errorf("a request through the proxy was answered with status %d, and the refusal of the decision service was the answer to wait for", resp.StatusCode)
	case resp.Header.Get(DeniedHeader) == "":
		return fmt.Errorf("a request through the proxy was refused with no %s header, so the refusal did not come from the decision service", DeniedHeader)
	}
	return nil
}

// shortErr is the error without the URL that net/http puts in front of it.
func shortErr(err error) string {
	var ue interface{ Unwrap() error }
	for errors.As(err, &ue) {
		inner := ue.Unwrap()
		if inner == nil {
			break
		}
		err = inner
	}
	return err.Error()
}

// TargetsEnvVar carries the public addresses that the proof's direct connections
// try, as "host:port" separated by spaces. The launch picks them with
// PublicTargets, so that none is an address that the launch put on the
// container's loopback interface itself.
const TargetsEnvVar = "CCODOLO_NET_PROOF_TARGETS"

// publicCandidates is the fixed list that PublicTargets takes from, in order:
// well known resolvers, all on 443.
var publicCandidates = []string{"1.1.1.1", "8.8.8.8", "9.9.9.9", "208.67.222.222", "1.0.0.1", "8.8.4.4", "149.112.112.112", "208.67.220.220"}

// minTargets is the fewest public targets that the proof keeps.
const minTargets = 2

// PublicTargets returns the public addresses for the direct connections of the
// proof, from a fixed list, leaving out every address in listed: the IP
// addresses of tcp entries are added to the loopback interface of the agent's
// network, so a connection to one of them works from the inside, and the proof
// would take that for a way out. It returns up to three, and an error if fewer
// than two are left.
func PublicTargets(listed []netip.Addr) ([]string, error) {
	var out []string
	for _, c := range publicCandidates {
		a := netip.MustParseAddr(c)
		if slices.Contains(listed, a) {
			continue
		}
		out = append(out, net.JoinHostPort(c, "443"))
		if len(out) == 3 {
			break
		}
	}
	if len(out) < minTargets {
		return nil, errors.New("the tcp entries list so many public resolver addresses that the proof has no public address left to try a direct connection to")
	}
	return out, nil
}

// ParseTargets reads the value of TargetsEnvVar. Each must be an IPv4 address
// and a port, and there must be at least two. A value that is not is an error:
// the proof does not fall back to its own list, which a tcp entry might hold.
func ParseTargets(v string) ([]string, error) {
	fields := strings.Fields(v)
	for _, f := range fields {
		host, port, err := net.SplitHostPort(f)
		a, perr := netip.ParseAddr(host)
		if err != nil || perr != nil || !a.Is4() || port == "" {
			return nil, fmt.Errorf("%s has %q, which is not an IPv4 address and a port", TargetsEnvVar, f)
		}
	}
	if len(fields) < minTargets {
		return nil, fmt.Errorf("%s has %d public addresses, and the proof needs at least %d", TargetsEnvVar, len(fields), minTargets)
	}
	return fields, nil
}
