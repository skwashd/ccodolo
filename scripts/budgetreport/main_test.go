package main

import (
	"strings"
	"testing"
)

func TestReportKeepsTheLastCountOfEachDomain(t *testing.T) {
	log := strings.Join([]string{
		`{"time":"2026-12-27T10:00:00Z","kind":"proxy","msg":"loaded"}`,
		`{"kind":"budget","host":"docs.test","counted":100,"requests":2}`,
		`{"kind":"budget","host":"docs.test","counted":300,"requests":5}`,
		`{"kind":"budget","host":"evil.test","counted":8000,"requests":40,"rejected":3}`,
		`{"kind":"budget","msg":"total","counted":8300,"requests":48,"rejected":3}`,
		`not json`,
	}, "\n")
	s := &Session{Name: "0a0a0a0a"}
	s.Read(strings.NewReader(log))
	if s.Domains["docs.test"].Counted != 300 || s.Total.Counted != 8300 || len(s.Domains) != 2 {
		t.Fatalf("%+v", s)
	}
	var out strings.Builder
	Report(&out, []*Session{s})
	for _, want := range []string{"provisional", "docs.test", "300 bytes", "evil.test", "REFUSED", "p50", "bytes for a session"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the report lacks %q:\n%s", want, out.String())
		}
	}
}

func TestPercentile(t *testing.T) {
	v := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for p, want := range map[int]int{50: 5, 90: 9, 99: 10, 100: 10} {
		if got := percentile(v, p); got != want {
			t.Errorf("p%d is %d, want %d", p, got, want)
		}
	}
	if percentile(nil, 50) != 0 {
		t.Error("empty")
	}
}
