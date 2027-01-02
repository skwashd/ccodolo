// Package proxysidecar is the program in the proxy sidecar. It starts
// iron-proxy as a child, writes its config from Go structs, runs the decision
// service on a Unix socket for it, and carries the other traffic of the agent:
// the lifeline, the raw TCP of `tcp` entries and the published ports.
//
// It is a security boundary. It fails closed: a load that cannot be applied
// ends the sidecar, a child that stops ends it, and a decision path that stops
// answering ends it. A secret, the CA key included, is never in argv or the
// environment, and the key is deleted from the tmpfs once iron-proxy has it.
package proxysidecar

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/ironpin"
	"github.com/skwashd/ccodolo/internal/judge"
	"github.com/skwashd/ccodolo/internal/lifeline"
	"github.com/skwashd/ccodolo/internal/netca"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxymem"
	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/rawtcp"
)

// Options are the parts of a Proxy that tests change. The zero value is the
// production setting, except Log, which production sets.
type Options struct {
	// IronProxy is the path of the iron-proxy program. Empty means
	// proxywire.IronProxyPath.
	IronProxy string
	// RunDir holds the sockets and the files of iron-proxy. Empty means
	// proxywire.RunDir.
	RunDir string
	// Ports are the ports. The zero value means DefaultPorts.
	Ports Ports
	// LoadWait is how long a new proxy waits for its settings, and LifelineWait
	// how long a loaded one waits for the lifeline. Zero means two minutes each.
	LoadWait     time.Duration
	LifelineWait time.Duration
	// Log receives one JSON line for each event. Nil logs nothing.
	Log io.Writer
	Now func() time.Time
	// Session is the session id that each line of the log carries.
	Session string
	// LogSize is how many bytes the log file already holds, LogMax the size at
	// which it stops (zero means 50 MB), and LogWindow how long repeats of a
	// refusal are joined (zero means a minute).
	LogSize, LogMax int64
	LogWindow       time.Duration
	// OnReload is called after each reload that was accepted, with what changed.
	// Budgets and the judge's memory use it to keep what they know about the
	// hosts that did not change and to drop the rest. It runs before the reply,
	// so it must not block.
	OnReload func(netpolicy.Change)
	// ChildEnv is the environment of iron-proxy, and nothing else is passed. A
	// test sets SSL_CERT_FILE to trust its own server.
	ChildEnv []string
	// Lookup resolves names for the private host check. Nil uses the system.
	Lookup LookupFunc
	// RawLookup and RawDial are the seams of the raw TCP server. Nil uses the system.
	RawLookup func(ctx context.Context, host string) ([]netip.Addr, error)
	RawDial   func(ctx context.Context, address string) (net.Conn, error)
	// UpstreamResolver is the address of a DNS server for iron-proxy's own
	// lookups. It is for tests, which need names that resolve to loopback. Empty
	// means the system resolver, and production leaves it empty.
	UpstreamResolver string
	// ReadyWait is how long iron-proxy has to start. Zero means six seconds,
	// which is under the ten seconds that the control socket allows a load.
	ReadyWait time.Duration
	// BudgetLogEvery is how often the usage of the budget is logged. Zero means
	// a minute.
	BudgetLogEvery time.Duration
	// WatchEvery, WatchTimeout and WatchFailures are the watchdog: a request
	// that must be refused is sent every WatchEvery, and the proxy stops after
	// WatchFailures in a row that were not. Zero means 5 seconds, 4 seconds and 3.
	WatchEvery    time.Duration
	WatchTimeout  time.Duration
	WatchFailures int
	// DecisionTimeout is decisiond.Config.Timeout. Zero means its default.
	DecisionTimeout time.Duration
	// CacheDir is where the copy of the lists is, and where a refresh keeps the new one.
	// Empty means a load that names lists is refused, because there is nowhere to read
	// them from.
	CacheDir string
	// ListsEvery is how often the lists are fetched again. Zero means a day.
	ListsEvery time.Duration
	// ListsFetcher is for a test, which needs one that trusts its own server. Nil is
	// the one that ccodolo uses.
	ListsFetcher *blocklist.Fetcher
	// JudgeHTTP is the client that asks the judge. It is for a test, which needs one that
	// trusts its own server. Nil makes the one that ccodolo uses: no redirect, no proxy, and
	// for plain http only a private or loopback address.
	JudgeHTTP *http.Client
	// JudgeResolver looks up the judge's name, to refuse plain http to a public address. Nil
	// uses the system.
	JudgeResolver judge.Resolver
	// JudgeProbeWait is how long the test question at launch may take. Zero means DefaultProbeWait, 5 seconds.
	JudgeProbeWait time.Duration
}

// Proxy is one session's proxy sidecar. Make it with New, then give it its
// settings with Load, which starts it.
type Proxy struct {
	o     Options
	log   *Log
	ports Ports

	mu     sync.Mutex
	loaded bool
	cmd    *exec.Cmd
	lns    []net.Listener
	addrs  map[string]net.Addr
	fronts []*Front
	// slots and pubSlots count the connections of the inspected listeners and of the
	// published ports. Each holds at most the limit that the load document set.
	slots, pubSlots chan struct{}
	timer           *time.Timer
	doneErr         error
	cfg             loadedState
	srv             *decisiond.Server
	guard           *Guard
	judge           *judge.Client

	budgetLog budgetLogger
	lists     listsState
	conns     ConnSet
	digest    string
	agent     string
	// focus is the focus of the loaded policy when --focus gave it, for status.
	focus string

	life     *lifeline.Holder
	done     chan struct{}
	doneOnce sync.Once

	// probePath is the path of the watchdog's request: a random text that only this
	// process has, so its own probe can be told from a request of the agent for
	// the same name. probed counts the probes that were refused as they must be.
	probePath string
	probed    atomic.Int64
}

// loadedState is what a reload is checked against: these do not change.
type loadedState struct {
	ok      bool
	tcp     []rawtcp.Entry
	https   []int
	carved  map[netip.Addr]bool
	project string
	// carvedList is the same set as a list. The guard keeps all of it for as
	// long as the proxy runs: iron-proxy's list of refused ranges is not
	// changed by a reload, so the guard must not forget an address either.
	carvedList []netip.Addr
	// credentials are the credentials of the policy at load. A reload may not
	// change them: the swap in iron-proxy and the set of the decision service
	// were made from them.
	credentials []netpolicy.Credential
	// judgeURL is the judge that the session was loaded with, or empty. A reload may not change it:
	// the client and its key were made at load.
	judgeURL string
}

// New returns a proxy that listens on nothing until Load.
func New(o Options) *Proxy {
	if o.IronProxy == "" {
		o.IronProxy = proxywire.IronProxyPath
	}
	if o.RunDir == "" {
		o.RunDir = proxywire.RunDir
	}
	ports := o.Ports
	if ports == (Ports{}) {
		ports = DefaultPorts()
	}
	if o.LoadWait == 0 {
		o.LoadWait = 2 * time.Minute
	}
	if o.LifelineWait == 0 {
		o.LifelineWait = 2 * time.Minute
	}
	if o.ReadyWait == 0 {
		o.ReadyWait = 6 * time.Second
	}
	if o.BudgetLogEvery == 0 {
		o.BudgetLogEvery = DefaultBudgetLogEvery
	}
	if o.WatchEvery == 0 {
		o.WatchEvery = 5 * time.Second
	}
	if o.WatchTimeout == 0 {
		o.WatchTimeout = 4 * time.Second
	}
	if o.WatchFailures == 0 {
		o.WatchFailures = 3
	}
	p := &Proxy{
		o: o, ports: ports, log: NewLogWith(o.Log, LogOptions{Session: o.Session, Now: o.Now, Size: o.LogSize, MaxBytes: o.LogMax, Window: o.LogWindow}),
		addrs: map[string]net.Addr{}, life: lifeline.New(), done: make(chan struct{}),
		probePath: newProbePath(),
	}
	if p.log != nil {
		// The refusal of the watchdog's own probe is not logged: see ownProbe.
		p.log.skip = p.ownProbe
	}
	return p
}

// Done is closed when the proxy has stopped, and Err says why: nil when the
// lifeline closed.
func (p *Proxy) Done() <-chan struct{} { return p.done }

// Err is why the proxy stopped. It is only meaningful after Done.
func (p *Proxy) Err() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.doneErr
}

// Close stops the proxy.
func (p *Proxy) Close() { p.finish(nil) }

// Addr returns the address a listener is on, by name: "http", "https", "lifeline",
// "tcp", "https:<port>" and "publish:<port>". It is nil before Load.
func (p *Proxy) Addr(name string) net.Addr {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.addrs[name]
}

// Stats adds up the counts of the fronts for inspected traffic.
func (p *Proxy) Stats() Stats {
	p.mu.Lock()
	fronts := slices.Clone(p.fronts)
	p.mu.Unlock()
	var s Stats
	for _, f := range fronts {
		fs := f.Stats()
		s.Accepted += fs.Accepted
		s.Refused += fs.Refused
		s.BytesIn += fs.BytesIn
		s.BytesOut += fs.BytesOut
		s.PeakConns = max(s.PeakConns, fs.PeakConns)
	}
	return s
}

func (p *Proxy) finish(err error) {
	p.doneOnce.Do(func() {
		p.mu.Lock()
		p.doneErr = err
		for _, ln := range p.lns {
			_ = ln.Close()
		}
		if p.cmd != nil && p.cmd.Process != nil {
			_ = p.cmd.Process.Kill()
		}
		if p.timer != nil {
			p.timer.Stop()
		}
		p.life.Close()
		srv := p.srv
		close(p.done)
		p.mu.Unlock()
		if srv != nil {
			srv.Stop()
			p.logBudget(srv.Budget())
		}
		if err != nil {
			p.log.Event("stopped: " + err.Error())
		} else {
			p.log.Event("stopped")
		}
		p.log.Close()
	})
}

// Run serves the control socket on ln until the proxy stops. It returns nil
// when the lifeline closed, and an error when the settings never came or were
// refused, when the lifeline never came, when iron-proxy or the decision path
// stopped, or when ctx ended.
func (p *Proxy) Run(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	loadTimer := time.AfterFunc(p.o.LoadWait, func() {
		p.mu.Lock()
		loaded := p.loaded
		p.mu.Unlock()
		if !loaded {
			p.finish(fmt.Errorf("no settings arrived in %s", p.o.LoadWait))
		}
	})
	defer loadTimer.Stop()
	ctlErr := make(chan error, 1)
	go func() { ctlErr <- ctlsock.ServeWithReload(ctx, ln, p.Load, p.Reload) }()
	go p.log.Run(ctx)
	select {
	case err := <-ctlErr:
		if err != nil {
			p.finish(err)
		}
	case <-p.done:
		// The proxy stopped by itself, and a load may be waiting for its answer: iron-proxy
		// that stops while it starts is one. The control socket sends the refusal and then
		// waits, so that the client can print it before this process, and with it the
		// container, ends. Without the wait the launch saw a killed command and no reason.
		if p.Err() != nil {
			select {
			case err := <-ctlErr:
				_ = err // the proxy has its reason already: this only waits for the reply to be sent
			case <-time.After(2 * ctlsock.RefusalGrace):
			}
		}
	case <-ctx.Done():
		p.finish(ctx.Err())
	}
	<-p.done
	return p.Err()
}

// parse reads a document strictly. The library's messages can quote the
// document, which holds a key, so the error is fixed text.
func parse(doc []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil || dec.More() {
		return errors.New("the settings are not a document of the form this proxy reads")
	}
	return nil
}

// Load is the ctlsock.Handler for the first document. It checks it, starts
// iron-proxy and the listeners, and returns the reply once the proxy can take
// traffic. A second call is refused.
func (p *Proxy) Load(doc []byte) (any, error) {
	// A status or a reload that comes before the load is not the load: it is
	// answered and does not use it up, and does not stop the proxy.
	var peek struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(doc, &peek) == nil && (peek.Kind == proxywire.KindStatus || peek.Kind == proxywire.KindReload) {
		return nil, fmt.Errorf("%s: %w", proxywire.NotLoadedMessage, ctlsock.ErrNotTheLoad)
	}
	p.mu.Lock()
	if p.loaded {
		p.mu.Unlock()
		return nil, errors.New("the settings are already loaded")
	}
	p.loaded = true
	p.mu.Unlock()
	reply, err := p.load(doc)
	if err != nil {
		// The proxy stops, and Run does it: the control socket returns this error once the
		// client has been sent it. Stopping here would end the process before the reply left.
		return nil, err
	}
	return reply, nil
}

func (p *Proxy) load(doc []byte) (*proxywire.LoadReply, error) {
	var req proxywire.LoadRequest
	if err := parse(doc, &req); err != nil {
		return nil, err
	}
	if req.Kind != proxywire.KindLoad || req.Version != proxywire.Version {
		return nil, errors.New("the settings are not a load document of this version")
	}
	pol, err := netpolicy.ParsePolicy(req.Policy)
	if err != nil {
		return nil, fmt.Errorf("the policy was refused: %w", err)
	}
	// The lists are read first: a load that names a copy that is not there, or not the
	// version that was sent, stops here, before anything is started.
	var listSet *blocklist.Set
	if req.Lists != nil {
		var err error
		listSet, err = req.Lists.LoadSet(p.o.CacheDir, gitHostNames(&pol))
		if err != nil {
			return nil, fmt.Errorf("the lists were refused: %w", err)
		}
	}
	inside, err := netip.ParseAddr(req.InsideIP)
	if err != nil || !inside.Is4() {
		return nil, errors.New("inside_ip is not an IPv4 address")
	}
	if req.OutsideIP != "" {
		if a, err := netip.ParseAddr(req.OutsideIP); err != nil || !a.Is4() {
			return nil, errors.New("outside_ip is not an IPv4 address")
		}
	}
	if _, err := netca.Parse([]byte(req.CACert), []byte(req.CAKey)); err != nil {
		return nil, fmt.Errorf("the CA was refused: %w", err)
	}

	plan, err := planSwaps(&pol, req.Secrets)
	if err != nil {
		return nil, err
	}
	p.log.SetSecrets(plan.set)
	p.log.SetPolicy(&pol)
	// The real values are in plan and in the set, and nowhere else from here.
	defer proxywire.Clear(req.Secrets)
	defer plan.wipe()
	// The judge's key is a real value too. It is in the settings document and in the client, and
	// nowhere else.
	judgeClient, err := p.startJudge(&pol, req.JudgeKey)
	if err != nil {
		return nil, err
	}

	https := proxywire.ExtraHTTPSPorts(&pol)
	// The refusals that the host knows too are one function, which the launch calls
	// before it builds anything.
	if err := proxywire.CheckLoad(&pol, req.Ports, p.ports.Reserved(), req.MaxConnections); err != nil {
		return nil, err
	}
	entries := proxywire.TCPEntries(&pol)
	layout, err := rawtcp.LayoutOf(entries)
	if err != nil {
		return nil, err
	}

	lookup := p.o.Lookup
	if lookup == nil {
		lookup = SystemLookup
	}
	lctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	private := findPrivateHostsParallel(lctx, &pol, lookup)
	cancel()

	if err := os.MkdirAll(p.o.RunDir, 0o700); err != nil {
		return nil, fmt.Errorf("create the run directory: %w", err)
	}
	certPath := filepath.Join(p.o.RunDir, "ca.crt")
	keyPath := filepath.Join(p.o.RunDir, "ca.key")
	cfgPath := filepath.Join(p.o.RunDir, "iron-proxy.json")
	if err := os.WriteFile(certPath, []byte(req.CACert), 0o600); err != nil {
		return nil, fmt.Errorf("write the CA certificate: %w", err)
	}
	if err := os.WriteFile(keyPath, []byte(req.CAKey), 0o600); err != nil {
		return nil, errors.New("write the CA key failed")
	}
	decisionSock := filepath.Join(p.o.RunDir, "decision.sock")
	cfg := BuildConfig(ConfigParams{
		InsideIP: inside, Ports: p.ports, CACert: certPath, CAKey: keyPath,
		DecisionSocket: decisionSock,
		Records:        layout.Records, Carved: private.Addresses,
		Swaps: plan.swaps, AWS: plan.aws,
		UpstreamResolver: p.o.UpstreamResolver,
	})
	cfgBytes, err := cfg.Marshal()
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(cfgPath, cfgBytes, 0o600); err != nil {
		return nil, fmt.Errorf("write the iron-proxy config: %w", err)
	}

	// The decision service, on a Unix socket that only this user can reach.
	guard := NewGuard(private, lookup)
	// The name of the host, when this sidecar has one. No answer is the usual case.
	hctx, hcancel := context.WithTimeout(context.Background(), 2*time.Second)
	if addrs, err := lookup(hctx, HostName); err == nil {
		guard.SetHost(addrs)
	}
	hcancel()
	srv, err := decisiond.New(decisiond.Config{
		Policy: &pol, Project: req.Project, Timeout: p.o.DecisionTimeout, Secrets: plan.set,
		Lists: listSet, Judge: asker(judgeClient),
		Review: Review(guard, ironpin.ForwardsBodyRemainder), Observe: p.log.Decision,
	})
	if err != nil {
		return nil, err
	}
	dl, err := decisiond.ListenUnix(decisionSock)
	if err != nil {
		return nil, fmt.Errorf("listen for the decision service: %w", err)
	}
	p.mu.Lock()
	p.srv, p.guard = srv, guard
	p.judge = judgeClient
	p.mu.Unlock()
	p.track(dl)
	go func() { _ = srv.Serve(dl) }()

	if err := p.startIronProxy(cfgPath, plan.env); err != nil {
		return nil, err
	}
	if err := p.waitReady(); err != nil {
		return nil, err
	}
	// iron-proxy has read the key and keeps it in memory. Do not leave it in a file.
	_ = os.Remove(keyPath)

	carved := map[netip.Addr]bool{}
	for _, a := range private.Addresses {
		carved[a] = true
	}
	p.mu.Lock()
	p.digest, p.agent, p.focus = pol.Digest(), pol.Agent, focusOf(&pol)
	p.cfg = loadedState{ok: true, tcp: entries, https: https, carved: carved, project: req.Project, carvedList: private.Addresses, credentials: pol.Credentials, judgeURL: judgeURLOf(&pol, judgeClient)}
	p.mu.Unlock()

	if err := p.listen(inside.String(), req, https, entries); err != nil {
		return nil, err
	}
	p.mu.Lock()
	select {
	case <-p.done:
		p.mu.Unlock()
		return nil, errors.New("the proxy has stopped")
	default:
	}
	p.timer = time.AfterFunc(p.o.LifelineWait, func() {
		if !p.life.Held() {
			p.finish(fmt.Errorf("no lifeline connection arrived in %s", p.o.LifelineWait))
		}
	})
	p.mu.Unlock()
	go func() {
		<-p.life.Done()
		p.finish(nil)
	}()
	go p.watchdog()
	go p.budgetLoop(srv.Budget())
	if listSet != nil {
		p.lists.set.Store(listSet)
		logLists(p.log, "loaded", listSet)
		if len(req.Lists.Sources) > 0 {
			go p.refreshLists(*req.Lists, gitHostNames(&pol))
		}
	}
	p.log.Event("loaded")
	return &proxywire.LoadReply{
		Version: proxywire.Version, Warnings: private.Warnings,
		PrivateHosts: private.Entries, HTTPSPorts: https,
	}, nil
}

// checkTCPNames refuses a name that is in both `tcp` and `allow`. DNS gives
// the name its loopback address in the agent container, so the web traffic to
// it would reach the agent's own loopback and not the proxy.
func checkTCPNames(pol *netpolicy.Policy) error { return proxywire.CheckTCPNames(pol) }

// findPrivateHostsParallel is FindPrivateHosts with the lookups side by side,
// so that the whole takes as long as the slowest and not the sum.
func findPrivateHostsParallel(ctx context.Context, pol *netpolicy.Policy, lookup LookupFunc) PrivateHosts {
	type result struct {
		addrs []netip.Addr
		err   error
	}
	var mu sync.Mutex
	cache := map[string]result{}
	var wg sync.WaitGroup
	for _, r := range pol.Allow {
		if r.Wildcard || r.Host == "" {
			continue
		}
		host := r.Host
		mu.Lock()
		_, dup := cache[host]
		cache[host] = result{}
		mu.Unlock()
		if dup {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, err := lookup(ctx, host)
			mu.Lock()
			cache[host] = result{a, err}
			mu.Unlock()
		}()
	}
	wg.Wait()
	return FindPrivateHosts(ctx, pol, func(_ context.Context, host string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		r := cache[host]
		return r.addrs, r.err
	})
}

func (p *Proxy) track(ln net.Listener) {
	p.mu.Lock()
	p.lns = append(p.lns, ln)
	p.mu.Unlock()
}

// startIronProxy starts iron-proxy with the environment that the options give
// and env, which carries the real values of the credentials. The values are in
// the environment and not in a file or its config, so none is ever written
// anywhere: iron-proxy's secrets transform reads them with os.Getenv when it
// first needs one. Core dumps are off for it and for this process.
func (p *Proxy) startIronProxy(cfgPath string, env []string) error {
	if err := noCoreDumps(); err != nil {
		return fmt.Errorf("turn off core dumps: %w", err)
	}
	cmd := exec.Command(p.o.IronProxy, "-config", cfgPath)
	cmd.Env = append(append([]string{}, p.o.ChildEnv...), env...)
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start iron-proxy: %w", err)
	}
	p.mu.Lock()
	p.cmd = cmd
	p.mu.Unlock()
	go func() {
		FilterIronLog(stderr, p.log)
		err := cmd.Wait()
		if err == nil {
			err = errors.New("iron-proxy stopped")
		} else {
			err = fmt.Errorf("iron-proxy stopped: %w", err)
		}
		p.finish(err)
	}()
	return nil
}

// waitReady waits until iron-proxy accepts connections on its HTTPS listener.
func (p *Proxy) waitReady() error {
	deadline := time.Now().Add(p.o.ReadyWait)
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.ports.InternalHTTPS))
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			return errors.New("iron-proxy stopped while starting")
		default:
		}
		c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			_ = c.Close()
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return fmt.Errorf("iron-proxy did not start listening in %s", p.o.ReadyWait)
}

// listen opens the listeners that the agent reaches. Each is on the inside
// address, except a published port.
func (p *Proxy) listen(inside string, req proxywire.LoadRequest, https []int, entries []rawtcp.Entry) error {
	// The limit that the user set, or the default. It is fixed at load: a reload
	// does not change the listeners, and so does not change it.
	conns := proxymem.Conns(req.MaxConnections)
	slots := make(chan struct{}, conns)
	pubSlots := make(chan struct{}, conns)
	p.mu.Lock()
	p.slots, p.pubSlots = slots, pubSlots
	p.mu.Unlock()
	open := func(name, host string, port int) (net.Listener, error) {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
		if err != nil {
			return nil, fmt.Errorf("could not listen for %s on port %d", name, port)
		}
		p.track(ln)
		p.mu.Lock()
		p.addrs[name] = ln.Addr()
		p.mu.Unlock()
		return ln, nil
	}
	local := func(port int) func() (string, error) {
		a := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		return func() (string, error) { return a, nil }
	}
	inspected := func(name string, port int, target int) error {
		ln, err := open(name, inside, port)
		if err != nil {
			return err
		}
		f := &Front{Target: local(target), Slots: slots, FirstByte: FirstByteWait}
		if name != "http" {
			// Port 80 takes a plain request only, and never an upgrade. The
			// others take TLS, and a stream or a WebSocket on one can outlast a
			// deny, so the front keeps them where a reload can close them.
			f.Conns, f.Port = &p.conns, port
			if name == "https" {
				f.Port = 443 // the port the agent asked for, not the one this listens on
			}
		}
		p.mu.Lock()
		p.fronts = append(p.fronts, f)
		p.mu.Unlock()
		go f.Serve(ln)
		return nil
	}
	if err := inspected("http", p.ports.HTTP, p.ports.InternalHTTP); err != nil {
		return err
	}
	if err := inspected("https", p.ports.HTTPS, p.ports.InternalHTTPS); err != nil {
		return err
	}
	for _, port := range https {
		if err := inspected("https:"+strconv.Itoa(port), port, p.ports.InternalHTTPS); err != nil {
			return err
		}
	}

	ln, err := open("lifeline", inside, p.ports.Lifeline)
	if err != nil {
		return err
	}
	go p.life.Serve(ln)

	ln, err = open("tcp", inside, p.ports.RawTCP)
	if err != nil {
		return err
	}
	raw := &rawtcp.Server{Entries: entries, Lookup: p.o.RawLookup, Dial: p.o.RawDial, Log: p.log.TCP}
	go func() { _ = raw.Serve(ln) }()

	// A published port goes to the same port of the agent container. Its
	// address is where the lifeline came from, so it is known once the agent
	// is there, and not before.
	for _, port := range req.Ports {
		ln, err := open("publish:"+strconv.Itoa(port), req.OutsideIP, port)
		if err != nil {
			return err
		}
		portStr := strconv.Itoa(port)
		f := &Front{Slots: pubSlots, Target: func() (string, error) {
			ra, ok := p.life.Remote().(*net.TCPAddr)
			if !ok || ra == nil {
				return "", errNoLifeline
			}
			return net.JoinHostPort(ra.IP.String(), portStr), nil
		}}
		go f.Serve(ln)
	}
	return nil
}

// Reload is the ctlsock.Handler for each document after the first. It swaps
// the policy of the decision service. The listeners, the entries of tcp and the
// private hosts were set at load, so a policy that needs any of them to change
// is refused, and the proxy keeps the policy it has.
func (p *Proxy) Reload(doc []byte) (any, error) {
	var peek struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(doc, &peek) == nil && peek.Kind == proxywire.KindStatus {
		return p.status(doc)
	}
	var req proxywire.ReloadRequest
	if err := parse(doc, &req); err != nil {
		return nil, err
	}
	if req.Kind != proxywire.KindReload || req.Version != proxywire.Version {
		return nil, errors.New("the settings are not a reload document of this version")
	}
	pol, err := netpolicy.ParsePolicy(req.Policy)
	if err != nil {
		return nil, fmt.Errorf("the policy was refused: %w", err)
	}
	p.mu.Lock()
	state, srv, guard := p.cfg, p.srv, p.guard
	p.mu.Unlock()
	if !state.ok {
		return nil, errors.New(proxywire.NotLoadedMessage)
	}
	p.mu.Lock()
	loadedAgent := p.agent
	p.mu.Unlock()
	if pol.Agent != loadedAgent {
		return nil, fmt.Errorf("the policy is for the agent %q and this session was started for %q, so it is refused: a reload keeps the agent", pol.Agent, loadedAgent)
	}
	if !slices.EqualFunc(pol.Credentials, state.credentials, func(a, b netpolicy.Credential) bool {
		return a.Name == b.Name && slices.Equal(a.Hosts, b.Hosts)
	}) {
		return nil, errors.New("a change to the credentials needs a new session")
	}
	if !slices.Equal(proxywire.TCPEntries(&pol), state.tcp) {
		return nil, errors.New("a change to tcp needs a new session")
	}
	if err := checkJudgeReload(&pol, state.judgeURL); err != nil {
		return nil, err
	}
	for _, port := range proxywire.ExtraHTTPSPorts(&pol) {
		if !slices.Contains(state.https, port) {
			return nil, fmt.Errorf("port %d has no listener, and a new port in allow needs a new session", port)
		}
	}
	if err := checkTCPNames(&pol); err != nil {
		return nil, err
	}
	lookup := p.o.Lookup
	if lookup == nil {
		lookup = SystemLookup
	}
	lctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	private := findPrivateHostsParallel(lctx, &pol, lookup)
	cancel()
	for _, a := range private.Addresses {
		if !state.carved[a] {
			return nil, errors.New("a private host in allow that was not there at launch needs a new session")
		}
	}
	// iron-proxy's list of refused ranges keeps every address it was started
	// with, so the guard keeps them too, and only the exempt names change.
	// A name that could not be looked up now keeps the exemption that it had, so a
	// failure of DNS does not cut off a listed private host.
	before := guard.Entries()
	for _, f := range private.Failed {
		if slices.Contains(before, f) {
			private.Entries = append(private.Entries, f)
			private.Warnings = append(private.Warnings, f+" could not be looked up, and stays as it was")
		}
	}
	sort.Strings(private.Entries)
	private.Addresses = state.carvedList
	guard.Set(private)

	// A connection that an allowed request opened can outlast the rule that let
	// it in, so the open ones are looked at with the old policy and with the new.
	// The old answer is taken before the swap and the new one after it.
	// The set is held for all of it, so a connection cannot be added between the
	// look with the old policy and the close.
	old := srv.Policy()
	closed, unmatched := p.conns.Sweep(
		func(hp HostPort) bool { return srv.Allows(hp.Host, hp.Port) },
		func() { srv.SetPolicy(&pol) },
		func(hp HostPort) bool { return srv.Allows(hp.Host, hp.Port) })
	report := &proxywire.ConnectionsReport{Unmatched: unmatched}
	for hp, n := range closed {
		report.Closed = append(report.Closed, proxywire.ClosedHost{Host: hp.Host, Port: hp.Port, Connections: n})
	}
	slices.SortFunc(report.Closed, func(a, b proxywire.ClosedHost) int {
		return cmp.Or(strings.Compare(a.Host, b.Host), a.Port-b.Port)
	})

	digest := pol.Digest()
	p.mu.Lock()
	p.digest, p.agent, p.focus = digest, pol.Agent, focusOf(&pol)
	p.mu.Unlock()
	p.log.SetPolicy(&pol)
	p.log.Event("reloaded")
	change := netpolicy.Diff(old, &pol)
	// A host that was added to allow, or changed, starts again with its own
	// budget if it is ever unknown again. What was sent stays in the total.
	srv.Budget().Apply(change)
	// What the judge answered was for the policy of before. It is dropped on every reload,
	// whatever changed, because a rule can make an answer wrong in ways that the memory
	// cannot see (a host that is now in deny, a new focus, a new threshold).
	if p.judge != nil {
		p.judge.Reset()
	}
	if p.o.OnReload != nil {
		p.o.OnReload(change)
	}
	return &proxywire.ReloadReply{Version: proxywire.Version, Warnings: private.Warnings, Connections: report, Policy: digest}, nil
}

// focusOf is the focus of a policy that --focus gave, and empty for any other.
func focusOf(pol *netpolicy.Policy) string {
	if !pol.FocusFromFlag {
		return ""
	}
	return pol.Focus
}

// status answers a document of the status kind.
func (p *Proxy) status(doc []byte) (any, error) {
	var req struct {
		Kind    string `json:"kind"`
		Version int    `json:"version"`
	}
	if err := parse(doc, &req); err != nil || req.Version != proxywire.Version {
		return nil, errors.New("the settings are not a status document of this version")
	}
	p.mu.Lock()
	digest, agent, focus, ok := p.digest, p.agent, p.focus, p.cfg.ok
	p.mu.Unlock()
	if !ok {
		return nil, errors.New(proxywire.NotLoadedMessage)
	}
	return &proxywire.StatusReply{Version: proxywire.Version, Policy: digest, Agent: agent, SessionFocus: focus, LogFull: p.log.Full(), Lists: p.Lists()}, nil
}
