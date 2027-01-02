package proxysidecar

import (
	"sync"
	"time"

	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// DefaultBudgetLogEvery is how often the usage of the budget is written to the
// log while a session runs. The last count is written when the proxy stops.
const DefaultBudgetLogEvery = time.Minute

// budgetLogger writes what the budget has counted, for the maintainer who has to
// set its two limits from what real sessions use. A line is written for a
// domain only when its numbers changed since the last one, and each line is
// the whole count so far, so the last line of a domain is its total. A line has
// a domain and numbers: no path, query, header or body.
type budgetLogger struct {
	mu   sync.Mutex
	last map[string][3]int
}

// logBudget writes the changed counts of b to the log.
func (p *Proxy) logBudget(b *netpolicy.Budget) {
	if b == nil {
		return
	}
	p.budgetLog.mu.Lock()
	defer p.budgetLog.mu.Unlock()
	if p.budgetLog.last == nil {
		p.budgetLog.last = map[string][3]int{}
	}
	s := b.Snapshot()
	write := func(key, host, msg string, v [3]int) {
		if p.budgetLog.last[key] == v {
			return
		}
		p.budgetLog.last[key] = v
		p.log.write(logline.Line{Kind: logline.KindBudget, Host: host, Msg: msg, Counted: v[0], Requests: v[1], Rejected: v[2]})
	}
	for _, d := range s.Domains {
		write("d:"+d.Domain, d.Domain, "", [3]int{d.Bytes, d.Requests, d.Refused})
	}
	write("total", "", "total", [3]int{s.Total, s.Requests, s.Refused})
}

// budgetLoop writes the usage every BudgetLogEvery until the proxy stops.
func (p *Proxy) budgetLoop(b *netpolicy.Budget) {
	t := time.NewTicker(p.o.BudgetLogEvery)
	defer t.Stop()
	for {
		select {
		case <-p.done:
			return
		case <-t.C:
			p.logBudget(b)
		}
	}
}
