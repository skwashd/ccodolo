package proxysidecar

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
)

// ProbeHost is the host of the watchdog's request. It is not a real name.
const ProbeHost = "probe.ccodolo.invalid"

// watchdog sends iron-proxy a request that the decision service must refuse,
// every WatchEvery. iron-proxy sets no time limit on the decision service, so a
// service that hangs would hang every request, with nothing to say so. If the
// request is not refused by the service WatchFailures times in a row, the
// proxy stops, and with it the session's access to the web.
//
// The request is a POST with a body to port 80. The decision service refuses
// plain HTTP that is more than a bare GET or HEAD whatever the policy, and
// whatever `unknown` is, so no setting can make the probe pass and hide a
// broken path. It goes to iron-proxy directly, and not through the proxy's own
// listener, so a busy proxy with every slot taken is not taken for a broken one.
//
// A probe that is refused as it must be is not logged: see ownProbe. One that
// is not refused is logged here, as a line of the proxy.
func (p *Proxy) watchdog() {
	failures := 0
	t := time.NewTicker(p.o.WatchEvery)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
		}
		if err := p.probe(); err != nil {
			failures++
			p.log.Event(fmt.Sprintf("the decision path did not refuse the probe (%d of %d): %v", failures, p.o.WatchFailures, err))
			if failures >= p.o.WatchFailures {
				p.finish(fmt.Errorf("the decision path failed %d probes in a row: %w", failures, err))
				return
			}
			continue
		}
		failures = 0
		p.probed.Add(1)
	}
}

// newProbePath returns the path of this process's probes: "/" and 32 random hex
// digits. With no random source it is "", and then every probe is logged as
// any other request is.
func newProbePath() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	return "/" + hex.EncodeToString(b[:])
}

// ownProbe reports whether the decision is the refusal of this process's probe.
// The log leaves such a decision out (Log.skip). A probe goes every WatchEvery
// for the whole session, so as refusals they would be nearly all that net
// status, net log and the dashboard count and show, and the refusals of the
// agent would be lost among them. Only a request with this process's random
// path is left out: a request of the agent for ProbeHost, such as the proof's
// at launch, is logged, and so is a probe that was allowed, which is a failure.
func (p *Proxy) ownProbe(o decisiond.Observation) bool {
	return p.probePath != "" && !o.Decision.Allow && o.Decision.Host == ProbeHost && o.Method == http.MethodPost &&
		(o.Target == p.probePath || strings.HasSuffix(o.Target, ProbeHost+p.probePath))
}

// probeURLPath is the path of a probe: probePath, or "/" when there is none.
func (p *Proxy) probeURLPath() string {
	if p.probePath == "" {
		return "/"
	}
	return p.probePath
}

// probe sends one request. It succeeds only for a refusal that carries the
// header of the decision service: a 502 from iron-proxy, an allowance or a
// hang is a failure.
func (p *Proxy) probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), p.o.WatchTimeout)
	defer cancel()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.ports.InternalHTTP))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+p.probeURLPath(), strings.NewReader("probe"))
	if err != nil {
		return err
	}
	req.Host = ProbeHost
	req.Header.Set("Content-Type", "text/plain")
	tr := &http.Transport{Proxy: nil, DisableKeepAlives: true}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusForbidden || resp.Header.Get("X-Ccodolo-Denied") == "" {
		return fmt.Errorf("status %d with no refusal header", resp.StatusCode)
	}
	return nil
}
