package judge

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func fixedResolver(addrs ...string) Resolver {
	return func(_ context.Context, _ string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

func TestCheckURL(t *testing.T) {
	failing := func(context.Context, string) ([]netip.Addr, error) { return nil, errors.New("no such host") }
	for name, tc := range map[string]struct {
		url     string
		resolve Resolver
		remote  bool
		gateway bool
		wantErr string
	}{
		"https anywhere":                   {"https://judge.example.com", fixedResolver("93.184.216.34"), true, false, ""},
		"https needs no lookup":            {"https://judge.example.com", nil, true, false, ""},
		"http to loopback":                 {"http://127.0.0.1:8000", nil, false, false, ""},
		"http to IPv6 loopback":            {"http://[::1]:8000", nil, false, false, ""},
		"http to localhost":                {"http://localhost:8000", nil, false, false, ""},
		"http to the host from a sidecar":  {"http://host.docker.internal:8000", nil, false, true, ""},
		"http to a private address":        {"http://192.168.1.20:8000", nil, false, false, ""},
		"http to a ten address":            {"http://10.1.2.3", nil, false, false, ""},
		"http to a private name":           {"http://judge.lan:8000", fixedResolver("10.0.0.5"), false, false, ""},
		"http to a public address":         {"http://93.184.216.34", nil, true, false, "use https"},
		"http to a public name":            {"http://judge.example.com", fixedResolver("93.184.216.34"), true, false, "use https"},
		"http to a name with one public":   {"http://judge.example.com", fixedResolver("10.0.0.5", "93.184.216.34"), true, false, "use https"},
		"http to link local":               {"http://169.254.169.254", nil, true, false, "use https"},
		"http to a name that is no lookup": {"http://judge.example.com", failing, true, false, "could not be looked up"},
		"a mapped public address":          {"http://[::ffff:93.184.216.34]", nil, true, false, "use https"},
		"a user part":                      {"http://u:p@localhost", nil, false, false, "nothing else"},
		"a query":                          {"http://localhost/?k=v", nil, false, false, "nothing else"},
		"not http":                         {"ftp://localhost", nil, false, false, "nothing else"},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := CheckURL(context.Background(), tc.url, tc.resolve)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if strings.Contains(err.Error(), "u:p") {
					t.Error("a user part in the error")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if r.Remote != tc.remote || r.HostGateway != tc.gateway {
				t.Errorf("reach = %+v", r)
			}
		})
	}
}

// A plain http judge is only dialled at a private or loopback address, at the
// moment of the connection.
func TestPlainTransportRefusesAPublicDial(t *testing.T) {
	c, err := New(Config{URL: "http://203.0.113.9:8000", Timeout: 500e6})
	if err != nil {
		t.Fatal(err)
	}
	err = c.Probe(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not private or loopback") {
		t.Errorf("err = %v", err)
	}
}

// A plain http judge by a name that is private whatever it resolves to is not
// checked at the connection: OrbStack gives host.docker.internal 0.250.250.254,
// which is in no private range. Any other host still is.
func TestTransportChecksTheAddressUnlessTheNameIsPrivate(t *testing.T) {
	if newTransport(true, "host.docker.internal").DialContext == nil {
		t.Fatal("no dialer")
	}
	_, err := newTransport(true, "judge.example.com").DialContext(context.Background(), "tcp", "0.250.250.254:9")
	if !errors.Is(err, errNotPrivate) {
		t.Fatalf("a public address of another host: got %v, want errNotPrivate", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = newTransport(true, "host.docker.internal").DialContext(ctx, "tcp", "0.250.250.254:9")
	if errors.Is(err, errNotPrivate) {
		t.Fatal("the address of host.docker.internal was refused as not private")
	}
}
