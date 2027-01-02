package main

import (
	"strings"
	"testing"
)

func TestParseAddr(t *testing.T) {
	// One address in each private range, and a public one, sorted and deduplicated.
	got, err := parseAddr([]string{"192.168.4.9", "10.20.0.15", "172.16.3.4", "10.20.0.15", "203.0.113.7"})
	if err != nil {
		t.Fatal(err)
	}
	var s []string
	for _, a := range got {
		s = append(s, a.String())
	}
	if strings.Join(s, " ") != "10.20.0.15 172.16.3.4 192.168.4.9 203.0.113.7" {
		t.Errorf("addresses = %v", s)
	}
}

func TestParseAddrRefuses(t *testing.T) {
	for name, in := range map[string]string{
		"loopback":         "127.0.0.1",
		"another loopback": "127.0.1.5",
		"unspecified":      "0.0.0.0",
		"this network":     "0.1.2.3",
		"link local":       "169.254.169.254",
		"multicast":        "224.0.0.1",
		"broadcast":        "255.255.255.255",
		"a prefix":         "10.0.0.5/32",
		"a name":           "db.example.com",
		"IPv6":             "::2",
		"not in full":      "10.1",
		"a leading zero":   "010.0.0.5",
		"an empty string":  "",
	} {
		if _, err := parseAddr([]string{in}); err == nil {
			t.Errorf("%s: %q was accepted", name, in)
		}
	}
	if _, err := parseAddr(nil); err == nil {
		t.Error("no addresses was accepted")
	}
	// One bad address refuses them all: nothing is added from a list that is wrong.
	if _, err := parseAddr([]string{"10.20.0.15", "127.0.0.1"}); err == nil {
		t.Error("a list with a loopback address was accepted")
	}
}
