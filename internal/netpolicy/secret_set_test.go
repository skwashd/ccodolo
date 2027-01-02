package netpolicy

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The values in these tests are made up at run time, from parts, and look like
// no provider's token.
func fakeValue(parts ...string) []byte { return []byte(strings.Join(parts, "-")) }

func TestAutomatonAgreesWithBytesContains(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 200; round++ {
		var pats [][]byte
		for i := 0; i < 1+rng.Intn(12); i++ {
			p := make([]byte, 1+rng.Intn(6))
			for j := range p {
				p[j] = "abc\x00\xff"[rng.Intn(5)]
			}
			pats = append(pats, p)
		}
		text := make([]byte, rng.Intn(200))
		for j := range text {
			text[j] = "abcd\x00\xff"[rng.Intn(6)]
		}
		a := buildAutomaton(pats)
		seen := make([]bool, len(pats))
		a.scanSet(text, seen)
		for i, p := range pats {
			if want := bytes.Contains(text, p); seen[i] != want {
				t.Fatalf("round %d: pattern %q found=%v, want %v in %q", round, p, seen[i], want, text)
			}
		}
	}
}

func TestAutomatonOverlapsAndSuffixes(t *testing.T) {
	a := buildAutomaton([][]byte{[]byte("he"), []byte("she"), []byte("his"), []byte("hers")})
	var got []string
	a.scan([]byte("ushers"), func(id int32, end int) { got = append(got, fmt.Sprint(id, "@", end)) })
	// "she" ends at 4, "he" at 4, "hers" at 6.
	if strings.Join(got, ",") != "1@4,0@4,3@6" && strings.Join(got, ",") != "0@4,1@4,3@6" {
		t.Errorf("matches = %v", got)
	}
}

// Every form must be found wherever the value sits. For base64 that means each
// of the three alignments, at every offset, inside random bytes, in both
// alphabets, with and without padding.
func TestFormsAreFoundAtEveryOffset(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	for _, n := range []int{8, 9, 10, 31, 32, 40, 93} {
		v := make([]byte, n)
		for i := range v {
			const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-./+= "
			v[i] = alpha[rng.Intn(len(alpha))]
		}
		set, err := NewSecretSet([]SecretInput{{Name: "T", Value: v}})
		if err != nil {
			t.Fatal(err)
		}
		encs := map[string]*base64.Encoding{
			"std": base64.StdEncoding, "url": base64.URLEncoding, "rawstd": base64.RawStdEncoding, "rawurl": base64.RawURLEncoding,
		}
		for off := 0; off < 12; off++ {
			for trial := 0; trial < 20; trial++ {
				pre := make([]byte, off)
				post := make([]byte, rng.Intn(9))
				_, _ = rng.Read(pre)
				_, _ = rng.Read(post)
				stream := append(append(append([]byte{}, pre...), v...), post...)
				for name, enc := range encs {
					text := []byte(enc.EncodeToString(stream))
					if len(set.Find(text)) == 0 {
						t.Fatalf("n=%d offset=%d: the %s form was not found", n, off, name)
					}
				}
				for name, text := range map[string]string{
					"hex": hex.EncodeToString(stream), "HEX": strings.ToUpper(hex.EncodeToString(stream)),
				} {
					if len(set.Find([]byte(text))) == 0 {
						t.Fatalf("n=%d offset=%d: the %s form was not found", n, off, name)
					}
				}
			}
		}
		// The value as written.
		if len(set.Find(append([]byte("xx"), v...))) == 0 {
			t.Fatalf("n=%d: the plain form was not found", n)
		}
	}
}

func TestFormsAreNotFoundInUnrelatedText(t *testing.T) {
	v := fakeValue("alpha", "bravo", "charlie")
	set, _ := NewSecretSet([]SecretInput{{Name: "T", Value: v}})
	rng := rand.New(rand.NewSource(3))
	text := make([]byte, 1<<20)
	_, _ = rng.Read(text)
	if m := set.Find(text); len(m) != 0 {
		t.Errorf("found %d matches in random bytes", len(m))
	}
	// A value that only shares a prefix with the secret is not it.
	if len(set.Find(v[:len(v)-1])) != 0 {
		t.Error("a value one byte short was found")
	}
}

func TestURLFormsAndPercentRounds(t *testing.T) {
	v := []byte("a/b c+d=e&f%g")
	set, _ := NewSecretSet([]SecretInput{{Name: "T", Value: v}})
	for name, text := range map[string]string{
		"query escape":  url.QueryEscape(string(v)),
		"path escape":   url.PathEscape(string(v)),
		"all escaped":   percentAll(v, "0123456789ABCDEF"),
		"lower escaped": percentAll(v, "0123456789abcdef"),
		"plain":         string(v),
	} {
		if len(set.Find([]byte("x="+text+"&y=1"))) == 0 {
			t.Errorf("%s: not found", name)
		}
	}
	// A mix of escaped and plain bytes is found by decoding first.
	found := func(text string) bool {
		into := map[int32]bool{}
		set.scanBytes([]byte(text), into)
		return len(into) > 0
	}
	if !found("a%2Fb c%2bd=e%26f%25g") {
		t.Error("a mix of escaped and plain bytes was not found")
	}
	if !found(url.QueryEscape(url.QueryEscape(string(v)))) {
		t.Error("a value escaped twice was not found")
	}
}

func TestShortValuesAreIgnoredAndShortCredentialsRefused(t *testing.T) {
	set, err := NewSecretSet([]SecretInput{{Name: "SHORT", Value: []byte("1234567")}, {Name: "OK", Value: fakeValue("abcdefgh", "ijkl")}})
	if err != nil {
		t.Fatal(err)
	}
	if got := set.Ignored(); len(got) != 1 || got[0] != "SHORT" {
		t.Errorf("ignored = %v", got)
	}
	if len(set.Find([]byte("1234567 1234567"))) != 0 {
		t.Error("a short value was searched for")
	}
	_, err = NewSecretSet([]SecretInput{{Name: "C", Value: []byte("1234567"), Credential: true, Placeholder: fakeValue("zzzzzzzz", "yy"), Hosts: []string{"a.test"}}})
	if err == nil || !strings.Contains(err.Error(), "C") || strings.Contains(err.Error(), "1234567") {
		t.Errorf("err = %v", err)
	}
}

func TestSecretSetRefusesBadInput(t *testing.T) {
	ph, v := fakeValue("placeholder", "aaaa"), fakeValue("realvalue", "bbbb")
	for name, in := range map[string][]SecretInput{
		"no host":        {{Name: "C", Value: v, Credential: true, Placeholder: ph}},
		"no placeholder": {{Name: "C", Value: v, Credential: true, Hosts: []string{"a.test"}}},
		"address host":   {{Name: "C", Value: v, Credential: true, Placeholder: ph, Hosts: []string{"10.0.0.1"}}},
		"same twice":     {{Name: "C", Value: v}, {Name: "C", Value: ph}},
		"same value":     {{Name: "A", Value: v}, {Name: "B", Value: ph, Credential: true, Placeholder: v, Hosts: []string{"a.test"}}},
		"no name":        {{Value: v}},
	} {
		if _, err := NewSecretSet(in); err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), string(v)) || strings.Contains(err.Error(), string(ph)) {
			t.Errorf("%s: the error shows a value: %v", name, err)
		}
	}
}

func TestSecretSetNeverPrintsAValue(t *testing.T) {
	v, ph := fakeValue("the", "real", "value", "12345"), fakeValue("the", "placeholder", "67890")
	set, err := NewSecretSet([]SecretInput{
		{Name: "C", Value: v, Credential: true, Placeholder: ph, Hosts: []string{"a.test"}},
		{Name: "P", Value: fakeValue("passed", "through", "99999")},
	})
	if err != nil {
		t.Fatal(err)
	}
	st := &State{Policy: &Policy{}, Secrets: set}
	js, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	outs := []string{
		fmt.Sprintf("%v", set), fmt.Sprintf("%+v", set), fmt.Sprintf("%#v", set), set.String(),
		fmt.Sprintf("%v", st), fmt.Sprintf("%+v", st), fmt.Sprintf("%#v", st), string(js), fmt.Sprintf("%v", *st),
		fmt.Sprintf("%+v", []*SecretSet{set}), fmt.Sprintf("%#v", map[string]*SecretSet{"x": set}),
	}
	for i, out := range outs {
		for _, secret := range []string{string(v), string(ph), "passed-through-99999", "real-value", "placeholder-67890"} {
			if strings.Contains(out, secret) {
				t.Errorf("output %d shows a secret: %s", i, out)
			}
		}
	}
	if fmt.Sprint(set) != "SecretSet(2 secrets)" {
		t.Errorf("String = %q", set)
	}
	var nilSet *SecretSet
	if nilSet.String() != "SecretSet(0 secrets)" || nilSet.Len() != 0 {
		t.Error("a nil set does not print as empty")
	}
}

func TestRedactTakesOutEveryForm(t *testing.T) {
	v := fakeValue("redact", "me", "please")
	set, _ := NewSecretSet([]SecretInput{{Name: "TOKEN", Value: v}})
	text := "plain " + string(v) + " b64 " + base64.StdEncoding.EncodeToString([]byte("x"+string(v))) + " hex " + hex.EncodeToString(v) + " end"
	got := string(set.Redact([]byte(text)))
	if strings.Contains(got, string(v)) || strings.Contains(got, hex.EncodeToString(v)) {
		t.Errorf("redacted text still has a secret: %s", got)
	}
	if strings.Count(got, "[redacted TOKEN]") != 3 || !strings.HasSuffix(got, " end") || !strings.HasPrefix(got, "plain ") {
		t.Errorf("redacted = %s", got)
	}
	if out := set.Redact([]byte("nothing here")); string(out) != "nothing here" {
		t.Errorf("text with no secret changed: %s", out)
	}
}

// --- Decide ---

type rig struct {
	policy *Policy
	set    *SecretSet
}

const (
	realGH  = "REAL-gh-9f8e7d6c5b4a3920"
	phGH    = "PLACEHOLDER-gh-QWERTYUIOPAS"
	realAPI = "REAL-api-1a2b3c4d5e6f7081"
	phAPI   = "PLACEHOLDER-api-ZXCVBNMASDFG"
	passVal = "PASSED-npm-0a1b2c3d4e5f6071"
)

func newRig(t *testing.T) *rig {
	t.Helper()
	p, err := Build(Input{
		Agent: "claude", Unknown: "deny", Allow: []string{"github.com", "api.github.com", "api.anthropic.com", "registry.npmjs.org", "example.com"},
		Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}, "API_KEY": {"api.anthropic.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	set, err := NewSecretSet([]SecretInput{
		{Name: "GH_TOKEN", Value: []byte(realGH), Credential: true, Placeholder: []byte(phGH), Hosts: []string{"github.com", "api.github.com"}},
		{Name: "API_KEY", Value: []byte(realAPI), Credential: true, Placeholder: []byte(phAPI), Hosts: []string{"api.anthropic.com"}},
		{Name: "NPM_TOKEN", Value: []byte(passVal)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return &rig{policy: &p, set: set}
}

func (r *rig) decide(host, method, target string, headers map[string][]string, body []byte) Decision {
	st := &State{Policy: r.policy, Secrets: r.set}
	return Decide(Request{Method: method, URL: target, Host: host, SNI: host, Headers: headers, Body: body}, st)
}

func TestCheckSecretsRules(t *testing.T) {
	r := newRig(t)
	h := func(k, v string) map[string][]string { return map[string][]string{k: {v}} }
	basic := func(user, pass string) string {
		return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
	}
	cases := []struct {
		name   string
		host   string
		method string
		target string
		hdr    map[string][]string
		body   string
		allow  bool
		code   Code
	}{
		{"placeholder in bearer at its host", "api.github.com", "GET", "/user", h("Authorization", "Bearer "+phGH), "", true, CodeAllowed},
		{"placeholder in basic at its host", "github.com", "GET", "/o/r.git/info/refs?service=git-upload-pack", h("Authorization", basic("x-access-token", phGH)), "", true, CodeAllowed},
		{"placeholder in x-api-key at its host", "api.anthropic.com", "POST", "/v1/messages", h("X-Api-Key", phAPI), "{}", true, CodeAllowed},
		{"placeholder in a custom header at its host", "api.github.com", "GET", "/", h("X-Custom", phGH), "", true, CodeAllowed},
		{"no credential at a pinned host", "api.github.com", "GET", "/repos/o/r", nil, "", true, CodeAllowed},
		{"placeholder at the other credential's host", "api.anthropic.com", "GET", "/", h("X-Api-Key", phGH), "", false, CodeSecretLeak},
		{"placeholder at an allowed host", "example.com", "GET", "/", h("Authorization", "Bearer "+phGH), "", false, CodeSecretLeak},
		{"placeholder in the query at its host", "api.github.com", "GET", "/?x=" + phGH, nil, "", false, CodeSecretLeak},
		{"placeholder in the path at its host", "api.github.com", "GET", "/u/" + phGH, nil, "", false, CodeSecretLeak},
		{"placeholder in the body at its host", "api.github.com", "POST", "/", nil, `{"t":"` + phGH + `"}`, false, CodeSecretLeak},
		{"placeholder in a header name", "api.github.com", "GET", "/", h("X-"+phGH, "1"), "", false, CodeSecretLeak},
		{"real value in a header at its own host", "api.github.com", "GET", "/", h("Authorization", "Bearer "+realGH), "", false, CodeSecretLeak},
		{"real value in the body at an allowed host", "example.com", "POST", "/", nil, realGH, false, CodeSecretLeak},
		{"real value in base64 in the body", "example.com", "POST", "/", nil, base64.StdEncoding.EncodeToString([]byte("z" + realGH)), false, CodeSecretLeak},
		{"real value of a credential in hex in the query", "example.com", "GET", "/?q=" + hex.EncodeToString([]byte(realAPI)), nil, "", false, CodeSecretLeak},
		{"passed through value at an allowed host", "registry.npmjs.org", "PUT", "/pkg", h("Authorization", "Bearer "+passVal), "", true, CodeAllowed},
		{"passed through value at a host that is not in allow", "other.test", "POST", "/", nil, passVal, false, CodeSecretHost},
		{"passed through value, url encoded, at a host not in allow", "other.test", "GET", "/?k=" + url.QueryEscape(passVal), nil, "", false, CodeSecretHost},
		{"an attacker's bearer to github", "api.github.com", "GET", "/user", h("Authorization", "Bearer attackerkey1234567890"), "", false, CodePinned},
		{"an attacker's key to the provider", "api.anthropic.com", "POST", "/v1/messages", h("X-Api-Key", "attackerkey1234567890"), "{}", false, CodePinned},
		{"an attacker's private-token", "api.github.com", "GET", "/", h("Private-Token", "attackerkey1234567890"), "", false, CodePinned},
		{"an attacker's cookie", "github.com", "GET", "/", h("Cookie", "user_session=attackerkey1234567890"), "", false, CodePinned},
		{"an attacker's proxy-authorization", "github.com", "GET", "/", h("Proxy-Authorization", "Basic YTpi"), "", false, CodePinned},
		{"an attacker's key in the query", "api.github.com", "GET", "/?access_token=attackerkey1234567890", nil, "", false, CodePinned},
		{"an attacker's key in an escaped query name", "api.github.com", "GET", "/?%61pi_key=attackerkey1234567890", nil, "", false, CodePinned},
		{"our placeholder plus theirs in one header", "api.github.com", "GET", "/", h("Authorization", "Bearer "+phGH+", Bearer attackerkey1234567890"), "", false, CodePinned},
		{"a long user name in basic with our placeholder: a known gap", "github.com", "GET", "/", h("Authorization", basic("attackerkey1234567890", phGH)), "", true, CodeAllowed},
		{"a second credential after our placeholder in basic", "github.com", "GET", "/", h("Authorization", basic("user", phGH+":attackerkey1234567890")), "", false, CodePinned},
		{"ours in one header and theirs in another", "api.anthropic.com", "POST", "/", map[string][]string{"X-Api-Key": {phAPI}, "Authorization": {"Bearer attackerkey1234567890"}}, "{}", false, CodePinned},
		{"an attacker's key to an unpinned host", "example.com", "GET", "/", h("Authorization", "Bearer attackerkey1234567890"), "", true, CodeAllowed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d := r.decide(c.host, c.method, c.target, c.hdr, []byte(c.body))
			if d.Allow != c.allow || d.Code != c.code {
				t.Fatalf("got allow=%v code=%s, want allow=%v code=%s", d.Allow, d.Code, c.allow, c.code)
			}
			if !d.Allow {
				msg := d.Message("p")
				for _, v := range []string{realGH, phGH, realAPI, phAPI, passVal} {
					if strings.Contains(msg, v) {
						t.Errorf("the refusal shows a secret: %s", msg)
					}
				}
			}
		})
	}
}

func TestCheckSecretsNamesTheVariableAndNotTheValue(t *testing.T) {
	r := newRig(t)
	d := r.decide("example.com", "POST", "/", nil, []byte(realAPI))
	if d.Secret != "API_KEY" || d.Code != CodeSecretLeak {
		t.Errorf("decision = %+v", d)
	}
	if strings.Contains(fmt.Sprintf("%+v %#v", d, d), realAPI) {
		t.Error("the decision shows a value")
	}
}

func TestCheckSecretsPlainHTTPIsNotAPlaceholderRoute(t *testing.T) {
	r := newRig(t)
	st := &State{Policy: r.policy, Secrets: r.set}
	d := Decide(Request{Method: "GET", URL: "/x", Host: "api.github.com", Headers: map[string][]string{"X-Custom": {phGH}}}, st)
	if d.Allow {
		t.Errorf("a placeholder over plain HTTP passed: %+v", d)
	}
}

func TestCheckSecretsBodiesAndGzip(t *testing.T) {
	r := newRig(t)
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		_, _ = w.Write(b)
		_ = w.Close()
		return buf.Bytes()
	}
	send := func(host string, body []byte, enc string) Decision {
		st := &State{Policy: r.policy, Secrets: r.set}
		hdr := map[string][]string{"Content-Encoding": {enc}}
		return Decide(Request{Method: "POST", URL: "/", Host: host, SNI: host, Headers: hdr, Body: body}, st)
	}
	if d := send("example.com", gz([]byte("hello "+realGH)), "gzip"); d.Allow || d.Code != CodeSecretLeak {
		t.Errorf("a secret inside a gzip body: %+v", d)
	}
	if d := send("example.com", gz([]byte("hello world")), "gzip"); !d.Allow || d.NotFullyChecked {
		t.Errorf("a clean gzip body: %+v", d)
	}
	// Not gzip at all, and a coding that is not read: unreadable, and not cut.
	if d := send("example.com", []byte("not gzip"), "gzip"); !d.Allow || !d.Unreadable || d.NotFullyChecked {
		t.Errorf("a bad gzip body to an allowed host: %+v", d)
	}
	if d := send("unlisted.test", []byte("not gzip"), "gzip"); d.Allow || d.Code != CodeBodyUnreadable {
		t.Errorf("a bad gzip body to a host not in allow: %+v", d)
	}
	if d := send("example.com", []byte("x"), "br"); !d.Allow || !d.Unreadable || d.NotFullyChecked {
		t.Errorf("a brotli body: %+v", d)
	}
	// A body that unpacks to more than the cap.
	big := gz(make([]byte, MaxUnpackedBody+1))
	if d := send("example.com", big, "gzip"); !d.Allow || !d.Unreadable || d.NotFullyChecked {
		t.Errorf("a gzip body over the cap to an allowed host: %+v", d)
	}
	if d := send("unlisted.test", big, "gzip"); d.Allow || d.Code != CodeBodyUnreadable {
		t.Errorf("a gzip body over the cap to a host not in allow: %+v", d)
	}
}

func TestCheckSecretsAHostWithCredentialsAndNoSetIsRefused(t *testing.T) {
	r := newRig(t)
	d := Decide(Request{Method: "GET", URL: "/", Host: "api.github.com", SNI: "api.github.com"}, &State{Policy: r.policy})
	if d.Allow || d.Code != CodeInternal {
		t.Errorf("decision = %+v", d)
	}
	// A host with no credential does not need one.
	if d := Decide(Request{Method: "GET", URL: "/", Host: "example.com", SNI: "example.com"}, &State{Policy: r.policy}); !d.Allow {
		t.Errorf("decision = %+v", d)
	}
}

// A secret split over two headers passes: a known gap, written down here so that it
// is not forgotten. Each half is shorter than any form of the value.
func TestCheckSecretsSplitSecretIsAKnownGap(t *testing.T) {
	r := newRig(t)
	half := len(realGH) / 2
	d := r.decide("example.com", "GET", "/", map[string][]string{"X-A": {realGH[:half]}, "X-B": {realGH[half:]}}, nil)
	if !d.Allow {
		t.Errorf("a split secret was refused, so the gap is closed and the docs are out of date: %+v", d)
	}
}

// 5 MB of body, searched for 8 secrets in all their forms, has to take under
// 100 ms. The bound here is generous, because a test machine is not quiet.
func TestSearchOf5MBBody(t *testing.T) {
	set := benchSet(t)
	body := make([]byte, 5<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(body)
	start := time.Now()
	m := set.Find(body)
	took := time.Since(start)
	if len(m) != 0 {
		t.Fatalf("found %d secrets in random bytes", len(m))
	}
	t.Logf("searched 5 MiB for %d secrets in %v", set.Len(), took)
	if took > 500*time.Millisecond {
		t.Errorf("the search took %v", took)
	}
}

func benchSet(tb testing.TB) *SecretSet {
	tb.Helper()
	var in []SecretInput
	for i := 0; i < 4; i++ {
		in = append(in, SecretInput{
			Name: fmt.Sprintf("CRED_%d", i), Credential: true, Hosts: []string{"a.example.test"},
			Value:       fakeValue("real", fmt.Sprint(i), strings.Repeat("v", 60)),
			Placeholder: fakeValue("placeholder", fmt.Sprint(i), strings.Repeat("p", 60)),
		})
		in = append(in, SecretInput{Name: fmt.Sprintf("PASS_%d", i), Value: fakeValue("pass", fmt.Sprint(i), strings.Repeat("w", 40))})
	}
	set, err := NewSecretSet(in)
	if err != nil {
		tb.Fatal(err)
	}
	return set
}

func BenchmarkSearch5MB(b *testing.B) {
	set := benchSet(b)
	body := make([]byte, 5<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(body)
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if len(set.Find(body)) != 0 {
			b.Fatal("found")
		}
	}
}

func BenchmarkDecide5MBBody(b *testing.B) {
	set := benchSet(b)
	p, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"example.com"}})
	body := make([]byte, 5<<20)
	_, _ = rand.New(rand.NewSource(1)).Read(body)
	st := &State{Policy: &p, Secrets: set}
	req := Request{Method: "POST", URL: "/", Host: "example.com", SNI: "example.com", Body: body}
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if d := Decide(req, st); !d.Allow {
			b.Fatal(d.Code)
		}
	}
}

func TestSecretHostRefusalNamesTheVariablesAndHintsAtAllow(t *testing.T) {
	a, b := "PASSED-aaaa-0a1b2c3d4e5f6071", "PASSED-aaaa-0a1b2c3d4e5f6071"
	set, err := NewSecretSet([]SecretInput{{Name: "TOKEN_A", Value: []byte(a)}, {Name: "TOKEN_B", Value: []byte(b)}})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"example.com"}})
	d := Decide(Request{Method: "GET", URL: "/?x=" + a, Host: "other.test", SNI: "other.test"}, &State{Policy: &p, Secrets: set})
	if d.Code != CodeSecretHost || !d.Hint || d.Secret != "TOKEN_A,TOKEN_B" {
		t.Fatalf("decision = %+v", d)
	}
	msg := d.Message("proj")
	if !strings.Contains(msg, "TOKEN_A and TOKEN_B") || !strings.Contains(msg, "ccodolo net allow --project proj other.test") || strings.Contains(msg, a) {
		t.Errorf("message = %q", msg)
	}
}

// pemLike is n bytes of base64 text in lines of 64, which is what a key file is.
func pemLike(n int, seed int64) []byte {
	raw := make([]byte, n)
	_, _ = rand.New(rand.NewSource(seed)).Read(raw)
	txt := base64.StdEncoding.EncodeToString(raw)
	var out []byte
	for i := 0; i < len(txt) && len(out) < n; i += 64 {
		out = append(out, txt[i:min(i+64, len(txt))]...)
		out = append(out, '\n')
	}
	return out[:n]
}
