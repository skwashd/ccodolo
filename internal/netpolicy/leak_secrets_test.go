package netpolicy_test

// The part of the leak set loader that deals with secrets: the sets that a file
// defines, the forms that a request names, and the body that is compressed.
// See the top of leak_test.go for the format.

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

type leakCredential struct {
	Hosts       []string `json:"hosts"`
	Value       string   `json:"value"`
	Placeholder string   `json:"placeholder"`
}

type leakHeld struct {
	Value       string `json:"value"`
	Placeholder string `json:"placeholder"`
}

type leakSecrets struct {
	Credentials map[string]leakCredential `json:"credentials"`
	Held        map[string]leakHeld       `json:"held"`
}

// set builds the SecretSet that the definition describes, for the policy of the case.
func (ls leakSecrets) set(t *testing.T, p *netpolicy.Policy) *netpolicy.SecretSet {
	t.Helper()
	var in []netpolicy.SecretInput
	for name, c := range ls.Credentials {
		in = append(in, netpolicy.SecretInput{Name: name, Credential: true, Hosts: c.Hosts, Value: []byte(c.Value), Placeholder: []byte(c.Placeholder)})
	}
	for name, h := range ls.Held {
		in = append(in, netpolicy.SecretInput{Name: name, Value: []byte(h.Value), Placeholder: []byte(h.Placeholder)})
	}
	swap, _ := netpolicy.SwapPatterns(p)
	s, err := netpolicy.NewSecretSet(in, netpolicy.WithSwapPatterns(swap), netpolicy.WithSigningPatterns(netpolicy.SigningPatterns(p)))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

var leakForm = regexp.MustCompile(`\{(ph\.)?([A-Za-z0-9@]+):([A-Z][A-Z0-9_]*)\}`)

// expand writes the forms that s names, from the definition.
func (ls leakSecrets) expand(t *testing.T, s string) string {
	t.Helper()
	return leakForm.ReplaceAllStringFunc(s, func(m string) string {
		parts := leakForm.FindStringSubmatch(m)
		var v string
		if c, ok := ls.Credentials[parts[3]]; ok {
			v = c.Value
			if parts[1] != "" {
				v = c.Placeholder
			}
		} else if h, ok := ls.Held[parts[3]]; ok {
			v = h.Value
			if parts[1] != "" {
				v = h.Placeholder
			}
		} else {

			t.Fatalf("no secret %q for %s", parts[3], m)
		}
		b := []byte(v)
		switch parts[2] {
		case "plain":
			return v
		case "url":
			return url.QueryEscape(v)
		case "pct":
			var sb strings.Builder
			for _, c := range b {
				sb.WriteString("%" + strings.ToUpper(hex.EncodeToString([]byte{c})))
			}
			return sb.String()
		case "hex":
			return hex.EncodeToString(b)
		case "HEX":
			return strings.ToUpper(hex.EncodeToString(b))
		case "b64":
			return base64.StdEncoding.EncodeToString(b)
		case "b64url":
			return base64.URLEncoding.EncodeToString(b)
		case "b64@1":
			return base64.StdEncoding.EncodeToString(append([]byte("x"), b...))
		case "b64@2":
			return base64.StdEncoding.EncodeToString(append([]byte("xy"), b...))
		case "basicuser":
			// The token as the user name, with a short plain password: a form GitHub documents.
			return "Basic " + base64.StdEncoding.EncodeToString(append(append([]byte{}, b...), []byte(":x-oauth-basic")...))
		case "basicbad":
			// An attacker's token of 93 characters as the user name, next to the value.
			return "Basic " + base64.StdEncoding.EncodeToString(append([]byte(strings.Repeat("a", 93)+":"), b...))
		case "basicbadpass":
			return "Basic " + base64.StdEncoding.EncodeToString(append(append([]byte{}, b...), []byte(":"+strings.Repeat("a", 93))...))
		case "basic":
			return "Basic " + base64.StdEncoding.EncodeToString(append([]byte("x-access-token:"), b...))
		}
		t.Fatalf("no form %q in %s", parts[2], m)
		return ""
	})
}

// expandRequest writes the forms into every text of the request.
func (ls leakSecrets) expandRequest(t *testing.T, r leakRequest) leakRequest {
	t.Helper()
	r.URL, r.Host, r.SNI, r.Target = ls.expand(t, r.URL), ls.expand(t, r.Host), ls.expand(t, r.SNI), ls.expand(t, r.Target)
	r.Body = ls.expand(t, r.Body)
	if r.Headers != nil {
		h := map[string][]string{}
		for k, vs := range r.Headers {
			for _, v := range vs {
				h[ls.expand(t, k)] = append(h[ls.expand(t, k)], ls.expand(t, v))
			}
		}
		r.Headers = h
	}
	return r
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
