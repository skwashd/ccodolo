package proxysidecar

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"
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
	}
}

// probe sends one request. It succeeds only for a refusal that carries the
// header of the decision service: a 502 from iron-proxy, an allowance or a
// hang is a failure.
func (p *Proxy) probe() error {
	ctx, cancel := context.WithTimeout(context.Background(), p.o.WatchTimeout)
	defer cancel()
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(p.ports.InternalHTTP))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/", strings.NewReader("probe"))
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
