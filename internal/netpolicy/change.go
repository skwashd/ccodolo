package netpolicy

import (
	"slices"
	"strings"
)

// Change is what a reload changed. Budgets and the judge's memory keep what they
// know about every host that is not in Hosts, and drop the rest.
type Change struct {
	// Old and New are the policies before and after.
	Old, New *Policy
	// Hosts are the patterns whose rule in allow or deny was added, removed or
	// changed, sorted, in the form Pattern.String gives. A rule that stays the
	// same is not here.
	Hosts []string
	// UnknownChanged is true when unknown changed. It changes what happens to
	// every host that no rule names, so what is remembered about such hosts
	// does not hold.
	UnknownChanged bool
	// PurposeChanged and JudgeChanged are true when the purpose or the judge
	// changed, which the judge's memory depends on.
	PurposeChanged, JudgeChanged bool
}

// Diff compares two policies. Either may be nil, and is then an empty one.
func Diff(old, next *Policy) Change {
	if old == nil {
		old = &Policy{}
	}
	if next == nil {
		next = &Policy{}
	}
	c := Change{Old: old, New: next}
	oldKeys, newKeys := ruleKeys(old), ruleKeys(next)
	seen := map[string]bool{}
	for k, v := range oldKeys {
		if nv, ok := newKeys[k]; !ok || nv != v {
			seen[hostOf(k)] = true
		}
	}
	for k := range newKeys {
		if _, ok := oldKeys[k]; !ok {
			seen[hostOf(k)] = true
		}
	}
	for h := range seen {
		c.Hosts = append(c.Hosts, h)
	}
	slices.Sort(c.Hosts)
	c.UnknownChanged = old.Unknown != next.Unknown
	c.PurposeChanged = old.Purpose != next.Purpose
	c.JudgeChanged = (old.Judge == nil) != (next.Judge == nil) || (old.Judge != nil && *old.Judge != *next.Judge)
	return c
}

// ruleKeys maps "allow\x00pattern" and "deny\x00pattern" to the reasons of the
// rule.
func ruleKeys(p *Policy) map[string]string {
	m := map[string]string{}
	for _, r := range p.Allow {
		m["allow\x00"+r.patternOf().String()] = strings.Join(r.Reasons, ",")
	}
	for _, r := range p.Deny {
		m["deny\x00"+r.patternOf().String()] = strings.Join(r.Reasons, ",")
	}
	return m
}

func hostOf(key string) string {
	_, h, _ := strings.Cut(key, "\x00")
	return h
}
