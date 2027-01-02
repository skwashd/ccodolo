package netpolicy

import (
	"slices"
	"testing"
)

func buildPolicy(t *testing.T, in Input) Policy {
	t.Helper()
	if in.Unknown == "" {
		in.Unknown = "deny"
	}
	p, err := Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDigestIsStableAndFollowsTheRules(t *testing.T) {
	a := buildPolicy(t, Input{Agent: "claude", Allow: []string{"a.example.com"}})
	b := buildPolicy(t, Input{Agent: "claude", Allow: []string{"a.example.com"}})
	c := buildPolicy(t, Input{Agent: "claude", Allow: []string{"a.example.com", "b.example.com"}})
	if a.Digest() == "" || a.Digest() != b.Digest() || a.Digest() == c.Digest() {
		t.Errorf("digests: %q %q %q", a.Digest(), b.Digest(), c.Digest())
	}
	// A policy that went over the wire has the digest it had.
	raw, _ := a.Marshal()
	back, err := ParsePolicy(raw)
	if err != nil || back.Digest() != a.Digest() {
		t.Errorf("after the wire: %q, %v", back.Digest(), err)
	}
	a.Warnings = []string{"not part of it"}
	if a.Digest() != b.Digest() {
		t.Error("a warning changed the digest")
	}
}

func TestDiffNamesTheHostsThatChanged(t *testing.T) {
	old := buildPolicy(t, Input{Agent: "claude", Allow: []string{"keep.example.com", "drop.example.com", "*.wild.example.com:8443"}, Deny: []string{"x.example.com"}})
	next := buildPolicy(t, Input{Agent: "claude", Allow: []string{"keep.example.com", "new.example.com", "*.wild.example.com:8443"}, Deny: []string{"x.example.com", "drop.example.com"}})
	c := Diff(&old, &next)
	want := []string{"drop.example.com", "new.example.com"}
	if !slices.Equal(c.Hosts, want) {
		t.Errorf("hosts: %v, want %v", c.Hosts, want)
	}
	if c.UnknownChanged || c.PurposeChanged || c.JudgeChanged {
		t.Errorf("%+v", c)
	}
	if got := Diff(&old, &old); len(got.Hosts) != 0 {
		t.Errorf("no change, but %v", got.Hosts)
	}
	u := buildPolicy(t, Input{Agent: "claude", Unknown: "allow", Allow: []string{"keep.example.com", "drop.example.com", "*.wild.example.com:8443"}, Deny: []string{"x.example.com"}})
	if c := Diff(&old, &u); !c.UnknownChanged || len(c.Hosts) != 0 {
		t.Errorf("unknown: %+v", c)
	}
	if c := Diff(nil, &old); len(c.Hosts) == 0 {
		t.Error("a nil policy is an empty one")
	}
}
