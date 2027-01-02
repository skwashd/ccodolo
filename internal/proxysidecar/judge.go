package proxysidecar

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/skwashd/ccodolo/internal/judge"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// DefaultProbeWait is how long the test question at launch may take: 5 seconds. It runs inside
// the proxy's load, and the client of the control socket waits ctlsock.ReplyTimeout, which is
// 30 seconds, for the reply. The rest of the load (the lookups, and iron-proxy starting) is before
// and after the question and has limits of its own, so the whole load fits in that wait, and a
// judge that does not answer in 5 seconds is reported as the judge's own error, with its address,
// and not as a control socket timeout. A cold model that needs longer has to be warmed first (docs/network.md).
// The limit of a question during a session is longer, 10 seconds, because nothing else waits then.
const DefaultProbeWait = 5 * time.Second

// startJudge makes the client for the judge when the policy has unknown = "judge",
// and asks it the test question. Anything else is no judge, and nothing is started.
// The key is the real value from the load document, and it is cleared if it is not
// used. An error here stops the load, and so the launch. It names the URL (which
// cannot hold a user part, a query or a fragment) and the problem, and never the key.
func (p *Proxy) startJudge(pol *netpolicy.Policy, key []byte) (*judge.Client, error) {
	if pol.Unknown != "judge" {
		clear(key)
		return nil, nil
	}
	if pol.Judge == nil || pol.Judge.URL == "" {
		return nil, errors.New(`unknown = "judge" has no judge URL`)
	}
	resolve := p.o.JudgeResolver
	if resolve == nil {
		resolve = judge.SystemResolver
	}
	// The host has done this check too, and its resolver may differ from the sidecar's. The
	// one that counts is this one: it is where the question is sent from.
	if _, err := judge.CheckURL(context.Background(), pol.Judge.URL, resolve); err != nil {
		return nil, fmt.Errorf("the judge was refused: %w", err)
	}
	c, err := judge.New(judge.Config{URL: pol.Judge.URL, Key: key, HTTP: p.o.JudgeHTTP, Now: p.o.Now})
	if err != nil {
		return nil, fmt.Errorf("the judge was refused: %w", err)
	}
	wait := p.o.JudgeProbeWait
	if wait <= 0 {
		wait = DefaultProbeWait
	}
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	if err := c.Probe(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

// asker returns the judge as the decision service takes it. A nil client is a nil
// interface, and not an interface that holds a nil pointer, which would not be nil.
func asker(c *judge.Client) netpolicy.Asker {
	if c == nil {
		return nil
	}
	return c
}

// judgeURLOf is the URL that a session was loaded with, or empty for none.
func judgeURLOf(pol *netpolicy.Policy, c *judge.Client) string {
	if c == nil || pol.Judge == nil {
		return ""
	}
	return pol.Judge.URL
}

// checkJudgeReload refuses a reload that needs another judge than the one the session
// was loaded with. The client and its key were made at load, and a reload carries no key.
// A change of the threshold or the purpose is fine: both are read from the policy for
// each question.
func checkJudgeReload(pol *netpolicy.Policy, loaded string) error {
	if pol.Unknown != "judge" {
		return nil
	}
	switch {
	case loaded == "":
		return errors.New(`a change to unknown = "judge" needs a new session: this one has no judge`)
	case pol.Judge == nil || pol.Judge.URL != loaded:
		return errors.New("a change to the judge's URL needs a new session")
	}
	return nil
}
