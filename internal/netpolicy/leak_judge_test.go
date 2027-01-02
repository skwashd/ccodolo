package netpolicy_test

import (
	"context"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// yesJudge says 1.0 to everything and counts its questions.
type yesJudge struct{ asked int }

func (j *yesJudge) Ask(context.Context, *netpolicy.Ask) netpolicy.Verdict {
	j.asked++
	return netpolicy.Verdict{Asked: true, Score: 1}
}

// The whole leak set through the worst judge, one that says yes to everything.
// Each single request case is decided twice, with the policy of its file changed
// to unknown = "deny" and to unknown = "judge" (and a purpose and a judge). The
// two policies differ in one step only: what a host that no rule names gets. So:
//
//   - a request that unknown = "deny" refused for any reason except that no rule
//     names the host (not_allowed) is refused with the same code by the judge
//     policy, and the judge is not asked about it;
//   - a request that unknown = "deny" let through is let through the same way;
//   - a request that unknown = "deny" refused as not_allowed may be allowed by the
//     judge, and only with judge_allowed, after exactly one question.
//
// So the judge can widen the answer for a host that nothing names, and nothing else.
func TestLeakSetThroughAJudgeThatSaysYes(t *testing.T) {
	policies, cases, secretDefs := loadLeakSet(t)
	reached, earlier, passed := 0, 0, 0
	for _, c := range cases {
		p := policies[c.Policy]
		if p == nil || len(c.Steps) > 0 || c.Policy == "" {
			continue
		}
		t.Run(c.Name, func(t *testing.T) {
			deny, judged := *p, *p
			deny.Unknown = "deny"
			judged.Unknown, judged.Purpose = "judge", "Triage and refine tickets."
			judged.Judge = &netpolicy.Judge{URL: "http://judge.test", Threshold: 0.9}
			mk := func(pol *netpolicy.Policy) *netpolicy.State {
				st := &netpolicy.State{Policy: pol, Project: "triage", BodyLimit: c.State.BodyLimit, DeferConnect: c.State.DeferConnect}
				st.Budget = netpolicy.NewBudget(netpolicy.BudgetLimits{Domain: c.State.Budget.Domain, Total: c.State.Budget.Total}, time.Unix(0, 0))
				if name := c.State.Lists; name != "" {
					def := leakListSets[name]
					l, err := blocklist.Compile(blocklist.Entries{Hosts: def.Hosts, URLs: def.URLs})
					if err != nil {
						t.Fatal(err)
					}
					st.Lists = blocklist.NewSet(l, def.GitHosts)
				}
				return st
			}
			req := c.Request
			sd, sj := mk(&deny), mk(&judged)
			if name := c.State.Secrets; name != "" {
				def := secretDefs[name]
				sd.Secrets, sj.Secrets = def.set(t, sd.Policy), def.set(t, sj.Policy)
				req = def.expandRequest(t, req)
			}
			in := req.request()
			if c.ContentEncoding != "" {
				in.Headers = map[string][]string{"Content-Encoding": {c.ContentEncoding}}
			}
			dd := netpolicy.Decide(in, sd)
			dj := netpolicy.Decide(in, sj)
			if dj.Allow {
				if !dd.Allow || dj.Code != dd.Code {
					t.Fatalf("judge policy allowed with %s where deny gave %+v", dj.Code, dd)
				}
				return
			}
			judge := &yesJudge{}
			got := netpolicy.Resolve(context.Background(), dj, judge)
			switch {
			case dd.Code == netpolicy.CodeNotAllowed && dj.Ask != nil:
				reached++
				if !got.Allow || got.Code != netpolicy.CodeJudgeAllowed || judge.asked != 1 {
					t.Fatalf("a request that reached the judge: %+v after %d questions", got, judge.asked)
				}
				if dj.Code != netpolicy.CodeJudgeUnavailable {
					t.Fatalf("Decide gave %+v for a request with a question", dj)
				}
			case dd.Allow:
				t.Fatalf("deny allowed and judge refused: %+v", dj)
			default:
				// Refused before the judge, or refused by the judge's own check for a
				// request it cannot be shown. Same refusal, no question.
				earlier++
				if got.Allow || judge.asked != 0 {
					t.Fatalf("an earlier refusal (%s) became %+v after %d questions", dj.Code, got, judge.asked)
				}
				stricter := dj.Code == netpolicy.CodeJudgeTooLong || dj.Code == netpolicy.CodeJudgeUnavailable || dj.Code == netpolicy.CodeBudget || dj.Code == netpolicy.CodeStream || dj.Code == netpolicy.CodeHeaders || dj.Code == netpolicy.CodePort
				if dj.Code != dd.Code && (dd.Code != netpolicy.CodeNotAllowed || !stricter) {
					t.Fatalf("deny gave %s and judge gave %s", dd.Code, dj.Code)
				}
			}
			passed++
		})
	}
	if reached < 5 || earlier < 50 {
		t.Errorf("%d requests reached the judge and %d were refused before it: too few to mean anything", reached, earlier)
	}
	if passed < 100 {
		t.Errorf("only %d cases were checked", passed)
	}
}
