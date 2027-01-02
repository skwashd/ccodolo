package gitgateway

import (
	"bytes"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/logline"
)

// The host and the repository come from what the agent typed, so a line of the
// log is cleaned, and has the shape that the proxy's lines have.
func TestGatewayLogLineIsCleanAndInTheSharedFormat(t *testing.T) {
	var out bytes.Buffer
	l := newLogger(&out, logline.Options{Session: "0a1b2c3d"})
	l.write(Entry{Action: "push", Host: "git\x1b[31m.example.com:2222", Repository: "a\x1b]0;x\x07/b\r\n", Result: ResultAllowed})
	l.write(Entry{Action: "fetch", Host: "git.example.com:22", Repository: "x/y", Result: ResultRefused, Reason: "not listed"})
	l.write(Entry{Action: "connect", Result: ResultRefused, Reason: "bad token"})
	l.w.Close()
	if strings.ContainsAny(out.String(), "\x1b\x07\r") {
		t.Fatalf("%q", out.String())
	}
	var got []logline.Line
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		ln, ok := logline.Parse([]byte(raw))
		if !ok {
			t.Fatalf("not a line: %s", raw)
		}
		got = append(got, ln)
	}
	if len(got) != 3 {
		t.Fatalf("%d lines", len(got))
	}
	push, fetch, conn := got[0], got[1], got[2]
	if push.Action != logline.ActionGitPush || push.Host != "git.example.com" || push.Port != 2222 || push.Repository != "a/b" || push.Decision != logline.DecisionAllowed || push.Session != "0a1b2c3d" {
		t.Errorf("push: %+v", push)
	}
	if fetch.Action != logline.ActionGitFetch || fetch.Reason != "not listed" || !fetch.Refused() {
		t.Errorf("fetch: %+v", fetch)
	}
	if conn.Inspected != logline.InspectedNone {
		t.Errorf("connect: %+v", conn)
	}
}
