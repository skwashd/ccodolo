package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netproof"
)

func lookupOf(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) { v, ok := m[k]; return v, ok }
}

// proverFor stands in for the container's network: no direct connection works,
// and the request goes to a server that answers with status and header.
func proverFor(t *testing.T, status int, header string) func(string, []string) netproof.Prover {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if header != "" {
			w.Header().Set(netproof.DeniedHeader, header)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return func(first string, targets []string) netproof.Prover {
		return netproof.Prover{
			First:  first,
			Public: targets,
			Direct: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("unreachable") },
			Via: func(ctx context.Context, network, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, network, srv.Listener.Addr().String())
			},
		}
	}
}

func TestRunProofIsOffWithoutTheVariable(t *testing.T) {
	called := false
	err := runProof(context.Background(), lookupOf(nil), func(string, []string) netproof.Prover { called = true; return netproof.Prover{} })
	if err != nil || called {
		t.Errorf("err = %v, prover called = %v", err, called)
	}
}

func TestRunProofPassesWhenAllThreeHold(t *testing.T) {
	env := lookupOf(map[string]string{netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: "9.9.9.9:443 1.0.0.1:443"})
	if err := runProof(context.Background(), env, proverFor(t, 403, "unknown host")); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestRunProofFailsWhenAnythingIsWrong(t *testing.T) {
	env := lookupOf(map[string]string{netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: "9.9.9.9:443 1.0.0.1:443"})
	if err := runProof(context.Background(), env, proverFor(t, 200, "")); err == nil || !strings.Contains(err.Error(), "status 200") {
		t.Errorf("a proxy that allows: err = %v", err)
	}
	if err := runProof(context.Background(), env, proverFor(t, 403, "")); err == nil || !strings.Contains(err.Error(), "no X-Ccodolo-Denied") {
		t.Errorf("a refusal with no header: err = %v", err)
	}
}

// A variable that is set and wrong is a failure, so that "set" is what turns
// the proof on and nothing can turn it off by breaking its value.
func TestRunProofFailsClosedOnABadValue(t *testing.T) {
	for _, v := range []string{"", "not an address", "::1"} {
		called := false
		err := runProof(context.Background(), lookupOf(map[string]string{netproof.EnvVar: v, netproof.TargetsEnvVar: "9.9.9.9:443 1.0.0.1:443"}),
			func(string, []string) netproof.Prover { called = true; return netproof.Prover{} })
		if err == nil || called {
			t.Errorf("value %q: err = %v, prover called = %v", v, err, called)
		}
	}
}

// The targets come from the launch and are the ones that the proof tries, and
// without them, or with a bad value, it fails closed and never uses a list of
// its own.
func TestRunProofUsesTheLaunchsTargetsAndFailsClosedWithoutThem(t *testing.T) {
	var got []string
	prover := func(first string, targets []string) netproof.Prover {
		got = targets
		return proverFor(t, 403, "x")(first, targets)
	}
	env := lookupOf(map[string]string{netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: "9.9.9.9:443 1.0.0.1:443"})
	if err := runProof(context.Background(), env, prover); err != nil || len(got) != 2 || got[0] != "9.9.9.9:443" {
		t.Errorf("err = %v, targets = %v", err, got)
	}
	for name, m := range map[string]map[string]string{
		"no targets": {netproof.EnvVar: "172.30.5.1"},
		"one target": {netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: "9.9.9.9:443"},
		"a name":     {netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: "example.com:443 9.9.9.9:443"},
		"empty":      {netproof.EnvVar: "172.30.5.1", netproof.TargetsEnvVar: ""},
	} {
		called := false
		err := runProof(context.Background(), lookupOf(m), func(string, []string) netproof.Prover { called = true; return netproof.Prover{} })
		if err == nil || called {
			t.Errorf("%s: err = %v, prover called = %v", name, err, called)
		}
	}
}
