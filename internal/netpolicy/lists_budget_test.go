package netpolicy

import (
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
)

// A host that a list refuses never reaches the budget: the lists come before unknown, and the
// budget is taken in unknown or after it. Nothing is counted for it, so a bad list cannot use up
// the budget of the others, and a request that a list refuses is not one that "paid".
func TestListedHostsAreNeverCounted(t *testing.T) {
	for _, unknown := range []string{"allow", "judge"} {
		p, err := Build(Input{Agent: "claude", Unknown: unknown, JudgeURL: "http://judge.example.com"})
		if err != nil {
			t.Fatal(err)
		}
		l, _ := blocklist.Compile(blocklist.Entries{Hosts: []string{"bad.example.com"}, URLs: []string{"other.example.org/x/y/z"}})
		b := NewBudget(DefaultBudgetLimits(), time.Now())
		st := &State{Policy: &p, Budget: b, Lists: blocklist.NewSet(l, nil)}
		for _, req := range []Request{
			{Method: "GET", URL: "/aaaa", Host: "bad.example.com", SNI: "bad.example.com"},
			{Method: "GET", URL: "/x/y/z", Host: "other.example.org", SNI: "other.example.org"},
		} {
			d := Decide(req, st)
			if d.Allow || d.Code != CodeListedSite {
				t.Fatalf("%s: %+v", unknown, d)
			}
		}
		if s := b.Snapshot(); s.Total != 0 || s.Requests != 0 || len(s.Domains) != 0 {
			t.Errorf("%s: the budget counted a listed request: %+v", unknown, s)
		}
	}
}
