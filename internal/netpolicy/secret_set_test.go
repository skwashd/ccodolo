package netpolicy

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/url"
	"slices"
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
		set, err := NewSecretSet([]SecretInput{held("T", v)})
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
	set, _ := NewSecretSet([]SecretInput{held("T", v)})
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
	set, _ := NewSecretSet([]SecretInput{held("T", v)})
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

// A value under 8 characters cannot be given a placeholder that tells it from other
// text, and the agent must not get the real value, so a set refuses it, whether it is
// a credential or not. The error names the variable and never the value.
func TestShortValuesAreRefused(t *testing.T) {
	_, err := NewSecretSet([]SecretInput{held("SHORT", []byte("1234567")), held("OK", fakeValue("abcdefgh", "ijkl"))})
	if err == nil || !errors.Is(err, ErrSecretShort) || !strings.Contains(err.Error(), "SHORT") || strings.Contains(err.Error(), "1234567") {
		t.Errorf("err = %v", err)
	}
	_, err = NewSecretSet([]SecretInput{{Name: "C", Value: []byte("1234567"), Credential: true, Placeholder: fakeValue("zzzzzzzz", "yy"), Hosts: []string{"a.test"}}})
	if err == nil || !strings.Contains(err.Error(), "C") || strings.Contains(err.Error(), "1234567") {
		t.Errorf("err = %v", err)
	}
}

func TestSecretSetRefusesBadInput(t *testing.T) {
	ph, v := fakeValue("placeholder", "aaaa"), fakeValue("realvalue", "bbbb")
	for name, in := range map[string][]SecretInput{
		"no host":                          {{Name: "C", Value: v, Credential: true, Placeholder: ph}},
		"no placeholder":                   {{Name: "C", Value: v, Credential: true, Hosts: []string{"a.test"}}},
		"address host":                     {{Name: "C", Value: v, Credential: true, Placeholder: ph, Hosts: []string{"10.0.0.1"}}},
		"same twice":                       {held("C", v), held("C", ph)},
		"same value":                       {held("A", v), {Name: "B", Value: ph, Credential: true, Placeholder: v, Hosts: []string{"a.test"}}},
		"no name":                          {{Value: v, Placeholder: ph}},
		"no placeholder for a held secret": {{Name: "H", Value: v}},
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
		held("P", fakeValue("passed", "through", "99999")),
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
	set, _ := NewSecretSet([]SecretInput{held("TOKEN", v)})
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
	phNPM   = "PLACEHOLDER-npm-MNBVCXZLKJHG"
)

// held makes the input of a secret that is not a credential, with a placeholder of its own.
func held(name string, v []byte) SecretInput {
	sum := sha256.Sum256([]byte(name))
	return SecretInput{Name: name, Value: v, Placeholder: []byte("HELD-PH-" + hex.EncodeToString(sum[:12]))}
}

func newRig(t *testing.T) *rig {
	t.Helper()
	p, err := Build(Input{
		Agent: "claude", Unknown: "deny", Allow: []string{"github.com", "api.github.com", "api.anthropic.com", "registry.npmjs.org", "example.com"},
		Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}, "API_KEY": {"api.anthropic.com"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	swap, _ := SwapPatterns(&p)
	set, err := NewSecretSet([]SecretInput{
		{Name: "GH_TOKEN", Value: []byte(realGH), Credential: true, Placeholder: []byte(phGH), Hosts: []string{"github.com", "api.github.com"}},
		{Name: "API_KEY", Value: []byte(realAPI), Credential: true, Placeholder: []byte(phAPI), Hosts: []string{"api.anthropic.com"}},
		{Name: "NPM_TOKEN", Value: []byte(passVal), Placeholder: []byte(phNPM)},
	}, WithSwapPatterns(swap))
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
		{"a held placeholder at an allowed host, in a header", "registry.npmjs.org", "PUT", "/pkg", h("Authorization", "Bearer "+phNPM), "", true, CodeAllowed},
		{"a held placeholder at another allowed host, in a header", "example.com", "GET", "/", h("X-Token", phNPM), "", true, CodeAllowed},
		{"a held placeholder at a host that is not in allow", "other.test", "GET", "/", h("Authorization", "Bearer "+phNPM), "", false, CodeSecretLeak},
		{"a held placeholder in the body at an allowed host", "registry.npmjs.org", "POST", "/", nil, phNPM, false, CodeSecretLeak},
		{"a held placeholder in the query at an allowed host", "registry.npmjs.org", "GET", "/?t=" + phNPM, nil, "", false, CodeSecretLeak},
		{"a held placeholder in the path at an allowed host", "registry.npmjs.org", "GET", "/" + phNPM, nil, "", false, CodeSecretLeak},
		{"a held placeholder in a header name at an allowed host", "registry.npmjs.org", "GET", "/", h("X-"+phNPM, "1"), "", false, CodeSecretLeak},
		{"a held placeholder at a credential's host is not pinned to it", "api.github.com", "GET", "/", h("X-Custom", phNPM), "", true, CodeAllowed},
		{"a held value anywhere is a leak, in a header at an allowed host", "registry.npmjs.org", "PUT", "/pkg", h("Authorization", "Bearer "+passVal), "", false, CodeSecretLeak},
		{"a held value at a host that is not in allow", "other.test", "POST", "/", nil, passVal, false, CodeSecretLeak},
		{"a held value, url encoded, at a host not in allow", "other.test", "GET", "/?k=" + url.QueryEscape(passVal), nil, "", false, CodeSecretLeak},
		{"a held value in base64 in the body at an allowed host", "registry.npmjs.org", "POST", "/", nil, base64.StdEncoding.EncodeToString([]byte("q" + passVal)), false, CodeSecretLeak},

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
				for _, v := range []string{realGH, phGH, realAPI, phAPI, passVal, phNPM} {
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
		in = append(in, held(fmt.Sprintf("HELD_%d", i), fakeValue("pass", fmt.Sprint(i), strings.Repeat("w", 40))))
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

// A held secret's value is refused wherever it is, and the refusal names the
// variable for the log and never the value, and never offers to allow the host:
// adding a host cannot make a real value safe to send.
func TestHeldValueRefusalNamesTheVariableAndOffersNoAllow(t *testing.T) {
	a := "PASSED-aaaa-0a1b2c3d4e5f6071"
	set, err := NewSecretSet([]SecretInput{held("TOKEN_A", []byte(a)), held("TOKEN_B", []byte(a))})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"example.com"}})
	d := Decide(Request{Method: "GET", URL: "/?x=" + a, Host: "example.com", SNI: "example.com"}, &State{Policy: &p, Secrets: set})
	if d.Code != CodeSecretLeak || d.Hint || d.Secret != "TOKEN_A" {
		t.Fatalf("decision = %+v", d)
	}
	msg := d.Message("proj")
	// The name is there, so the cause is one glance away, and the value is not.
	if !strings.Contains(msg, "variable TOKEN_A") || !strings.Contains(msg, "[environment]") || strings.Contains(msg, "net allow") || strings.Contains(msg, a) {
		t.Errorf("message = %q", msg)
	}
}

// The hosts a held placeholder is swapped at are the user's own rules (an entry of
// allow or a preset, with a wildcard and a port as written) and the agent's own
// hosts. Those of mcp servers are not, unless the user listed them too.
func TestHeldPlaceholderIsSwappedAtTheUsersAndTheAgentsHosts(t *testing.T) {
	ph := string(held("TOKEN", nil).Placeholder)
	p, err := Build(Input{
		Agent: "claude", Unknown: "deny", Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com", "statsig.example.test"}},
		Allow:      []string{"@npm", "*.wild.test", "ported.test:8443", "api.anthropic.com", "plain.test:80", "both.test"},
		MCPServers: []MCPServer{{Name: "m", URL: "https://mcp.example.test/x"}, {Name: "n", URL: "https://both.test/x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	pats, unswappable := SwapPatterns(&p)
	if len(unswappable) != 1 || unswappable[0] != "plain.test:80" {
		t.Errorf("unswappable = %v", unswappable)
	}
	set, err := NewSecretSet([]SecretInput{held("TOKEN", []byte("REAL-value-0123456789"))}, WithSwapPatterns(pats))
	if err != nil {
		t.Fatal(err)
	}
	send := func(host string, port int) Decision {
		target := host
		if port != 443 {
			target = fmt.Sprintf("%s:%d", host, port)
		}
		return Decide(Request{Method: "GET", URL: "/", Host: target, SNI: host, Headers: map[string][]string{"Authorization": {"Bearer " + ph}}}, &State{Policy: &p, Secrets: set})
	}
	for _, c := range []struct {
		host  string
		port  int
		allow bool
		why   string
	}{
		{"registry.npmjs.org", 443, true, "a preset's host"},
		{"a.wild.test", 443, true, "a wildcard's subdomain"},
		{"a.b.wild.test", 443, true, "a wildcard's deeper subdomain"},
		{"ported.test", 8443, true, "an entry with a port, at that port"},
		{"api.anthropic.com", 443, true, "an agent host that the user also listed"},
		{"both.test", 443, true, "an mcp host that the user also listed"},
		{"statsig.example.test", 443, true, "an agent host that the user did not list"},
		{"mcp.example.test", 443, false, "an mcp host that the user did not list"},
		{"plain.test", 80, false, "plain HTTP"},
		{"unlisted.test", 443, false, "a host that nothing names"},
	} {
		d := send(c.host, c.port)
		got := d.Allow
		if c.allow && !got {
			t.Errorf("%s (%s:%d): refused with %s", c.why, c.host, c.port, d.Code)
		}
		if !c.allow && (got || (d.Code != CodeSecretLeak && d.Code != CodeNotAllowed && d.Code != CodePort && d.Code != CodePlainHTTP)) {
			t.Errorf("%s (%s:%d): allow=%v code=%s", c.why, c.host, c.port, got, d.Code)
		}
	}
	// The placeholder's refusal at a host that the policy allows but the swap does not.
	if d := send("mcp.example.test", 443); d.Code != CodeSecretLeak {
		t.Errorf("an mcp host: code = %s, want secret_leak", d.Code)
	}
}

// A set that is given no swap patterns swaps a held placeholder nowhere.
func TestHeldPlaceholderWithNoPatternsIsSwappedNowhere(t *testing.T) {
	set, err := NewSecretSet([]SecretInput{held("TOKEN", []byte("REAL-value-0123456789"))})
	if err != nil {
		t.Fatal(err)
	}
	p, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"example.com"}})
	d := Decide(Request{Method: "GET", URL: "/", Host: "example.com", SNI: "example.com", Headers: map[string][]string{"X-A": {string(held("TOKEN", nil).Placeholder)}}}, &State{Policy: &p, Secrets: set})
	if d.Allow || d.Code != CodeSecretLeak {
		t.Errorf("decision = %+v", d)
	}
}

// More secrets than the proxy can hold stop the launch and are named. The longest values
// that 64 secrets can have still fit in the table.
func TestSecretSetOfTheMostSecretsFits(t *testing.T) {
	var in []SecretInput
	for i := 0; i < MaxSecrets; i++ {
		in = append(in, held(fmt.Sprintf("S_%02d", i), pemLike(50<<10, int64(300+i))))
	}
	set, err := NewSecretSet(in)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d secrets of 50 KB: a table of %d MiB, limit %d MiB", set.Len(), set.TableBytes()>>20, MaxTableBytes>>20)
	if set.TableBytes() > MaxTableBytes/2 {
		t.Errorf("the table is %d MiB, which is more than half the limit", set.TableBytes()>>20)
	}
	in = append(in, held("S_EXTRA", fakeValue("extra", "value", "0123456789")), held("S_LAST", fakeValue("last", "value", "0123456789")))
	_, err = NewSecretSet(in)
	if err == nil || !strings.Contains(err.Error(), "S_EXTRA, S_LAST") || !strings.Contains(err.Error(), "66") {
		t.Errorf("err = %v", err)
	}
}

func TestSwapPatternsOfAPolicy(t *testing.T) {
	p, err := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"b.test", "*.a.test", "c.test:8443", "d.test:80", "@github"}})
	if err != nil {
		t.Fatal(err)
	}
	pats, un := SwapPatterns(&p)
	var got []string
	for _, x := range pats {
		got = append(got, x.String())
	}
	for _, want := range []string{"b.test:443", "*.a.test:443", "c.test:8443", "github.com:443", "api.github.com:443"} {
		if !slices.Contains(got, want) {
			t.Errorf("patterns %v lack %s", got, want)
		}
	}
	if len(un) != 1 || un[0] != "d.test:80" {
		t.Errorf("unswappable = %v", un)
	}
	// The agent's own hosts alone give a pattern each, kept apart from the user's.
	q, _ := Build(Input{Agent: "claude", Unknown: "deny", Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com", "platform.claude.com"}}})
	got2, _ := SwapPatterns(&q)
	user, agent, _ := SwapPatternsBySource(&q)
	if len(got2) != 2 || len(user) != 0 || len(agent) != 2 || agent[0].String() != "api.anthropic.com:443" {
		t.Errorf("agent hosts alone: all %v, user %v, agent %v", got2, user, agent)
	}
	// A host that the user also lists is the user's, once.
	r, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"api.anthropic.com"}, Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com", "platform.claude.com"}}})
	user, agent, _ = SwapPatternsBySource(&r)
	if len(user) != 1 || len(agent) != 1 || agent[0].Host != "platform.claude.com" {
		t.Errorf("a host in both: user %v, agent %v", user, agent)
	}
	// An agent with no hosts of its own, and one that nobody has watched, add nothing.
	for _, in := range []Input{{Agent: "codex", Unknown: "deny"}, {Agent: "claude", Unknown: "deny"}} {
		s, _ := Build(in)
		if got, _ := SwapPatterns(&s); len(got) != 0 {
			t.Errorf("%s: patterns %v", in.Agent, got)
		}
	}
	// The agent's connector host counts only when account connectors are allowed, because
	// the policy only allows it then. An mcp server alone adds none.
	conn := func(on bool) []string {
		s, _ := Build(Input{Agent: "claude", Unknown: "deny", Connectors: on, Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}, Connectors: []string{"mcp-proxy.anthropic.com"}},
			MCPServers: []MCPServer{{Name: "m", URL: "https://mcp.example.test/x"}}})
		pats, _ := SwapPatterns(&s)
		var out []string
		for _, x := range pats {
			out = append(out, x.String())
		}
		return out
	}
	if got := conn(false); !slices.Equal(got, []string{"api.anthropic.com:443"}) {
		t.Errorf("without connectors: %v", got)
	}
	// The connector host is allowed with a connector on, and still not swapped at: it relays to
	// servers that the user never listed.
	if got := conn(true); !slices.Equal(got, []string{"api.anthropic.com:443"}) {
		t.Errorf("with connectors: %v", got)
	}
	// Unless the user lists it.
	lp, _ := Build(Input{Agent: "claude", Unknown: "deny", Connectors: true, Allow: []string{"mcp-proxy.anthropic.com"}, Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}, Connectors: []string{"mcp-proxy.anthropic.com"}}})
	if user, agent, _ := SwapPatternsBySource(&lp); len(user) != 1 || user[0].Host != "mcp-proxy.anthropic.com" || len(agent) != 1 {
		t.Errorf("a connector host that the user listed: user %v, agent %v", user, agent)
	}
	// An agent host that a credential owns is pinned, and a held secret is not swapped there: not
	// by the patterns, and not by the check against the policy in force. A wildcard that covers
	// a credential's host is left out too.
	pin, _ := Build(Input{Agent: "claude", Unknown: "deny", Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com", "platform.claude.com"}},
		Credentials: map[string][]string{"ANTHROPIC_API_KEY": {"api.anthropic.com"}}})
	if user, agent, _ := SwapPatternsBySource(&pin); len(user) != 0 || len(agent) != 1 || agent[0].Host != "platform.claude.com" {
		t.Errorf("a pinned agent host: user %v, agent %v", user, agent)
	}
	if pin.swapCovers("api.anthropic.com", 443) || !pin.swapCovers("platform.claude.com", 443) {
		t.Error("swapCovers disagrees with the patterns for a pinned agent host")
	}
	// The user listing a pinned host themselves is their choice, as it always was.
	pin2, _ := Build(Input{Agent: "claude", Unknown: "deny", Allow: []string{"api.anthropic.com"}, Hosts: AgentHosts{Observed: true, Always: []string{"api.anthropic.com"}},
		Credentials: map[string][]string{"ANTHROPIC_API_KEY": {"api.anthropic.com"}}})
	if user, _, _ := SwapPatternsBySource(&pin2); len(user) != 1 {
		t.Errorf("a pinned host that the user listed: %v", user)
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

// A reload cannot change what iron-proxy swaps, so after one the token is refused wherever the
// policy in force now no longer covers the host, and nothing later lets it through: with unknown
// "allow" a host that has left allow is still reachable, and must not get the real value. A host that
// a reload adds is not swapped, because the set is the one from load.
func TestReloadOnlyEverNarrowsWhereATokenGoes(t *testing.T) {
	build := func(allow, deny []string) *Policy {
		p, err := Build(Input{Agent: "claude", Unknown: "allow", Allow: allow, Deny: deny, Credentials: map[string][]string{"GH_TOKEN": {"github.com"}}})
		if err != nil {
			t.Fatal(err)
		}
		return &p
	}
	loaded := build([]string{"github.com", "api.old.example", "api.kept.example"}, nil)
	swap, _ := SwapPatterns(loaded)
	set, err := NewSecretSet([]SecretInput{
		{Name: "GH_TOKEN", Value: []byte(realGH), Credential: true, Placeholder: []byte(phGH), Hosts: []string{"github.com"}},
		{Name: "NPM_TOKEN", Value: []byte(passVal), Placeholder: []byte(phNPM)},
	}, WithSwapPatterns(swap))
	if err != nil {
		t.Fatal(err)
	}
	send := func(p *Policy, host, token string) Decision {
		return Decide(Request{Method: "GET", URL: "/", Host: host, SNI: host, Headers: map[string][]string{"X-T": {token}}}, &State{Policy: p, Secrets: set})
	}
	// As loaded.
	for _, host := range []string{"api.old.example", "api.kept.example"} {
		if d := send(loaded, host, phNPM); !d.Allow {
			t.Fatalf("as loaded, %s: %+v", host, d)
		}
	}
	if d := send(loaded, "github.com", phGH); !d.Allow {
		t.Fatalf("as loaded, the credential: %+v", d)
	}
	// After a reload that drops api.old.example from allow: unknown = "allow" still lets it through,
	// but not with the token.
	narrowed := build([]string{"github.com", "api.kept.example"}, nil)
	if d := send(narrowed, "api.old.example", "x"); !d.Allow {
		t.Fatalf("the host is not reachable by unknown, so the test says nothing: %+v", d)
	}
	if d := send(narrowed, "api.old.example", phNPM); d.Allow || d.Code != CodeSecretLeak || d.Secret != "NPM_TOKEN" {
		t.Errorf("a host that left allow got the token: %+v", d)
	}
	if d := send(narrowed, "api.kept.example", phNPM); !d.Allow {
		t.Errorf("a host that stayed: %+v", d)
	}
	// A host that a reload adds is allowed and not swapped.
	widened := build([]string{"github.com", "api.old.example", "api.kept.example", "api.new.example"}, nil)
	if d := send(widened, "api.new.example", phNPM); d.Allow || d.Code != CodeSecretLeak {
		t.Errorf("a host that a reload added: %+v", d)
	}
	// A net deny of a credential's host, and of a held host: the token is refused there.
	for _, tc := range []struct{ host, token, name string }{{"github.com", phGH, "GH_TOKEN"}, {"api.kept.example", phNPM, "NPM_TOKEN"}} {
		denied := build([]string{"github.com", "api.old.example", "api.kept.example"}, []string{tc.host})
		if d := send(denied, tc.host, tc.token); d.Allow || d.Secret != tc.name {
			t.Errorf("%s after a deny: %+v", tc.host, d)
		}
	}
	// A credential's host that has left allow, with unknown "allow", is refused for the token too.
	gone := build([]string{"api.kept.example"}, nil)
	if d := send(gone, "github.com", phGH); d.Allow || d.Code != CodeSecretLeak || d.Secret != "GH_TOKEN" {
		t.Errorf("a credential's host that left allow: %+v", d)
	}
}

// A reload only ever narrows where a held token goes, for the agent's own hosts as for the user's: a
// host that the policy in force no longer has is refused with the token, and a host that a reload adds
// is not swapped, because the set is the one from load.
func TestReloadOnlyNarrowsTheAgentsHostsToo(t *testing.T) {
	build := func(always []string, deny []string) *Policy {
		p, err := Build(Input{Agent: "claude", Unknown: "allow", Deny: deny, Hosts: AgentHosts{Observed: true, Always: always}})
		if err != nil {
			t.Fatal(err)
		}
		return &p
	}
	loaded := build([]string{"api.agent.test"}, nil)
	swap, _ := SwapPatterns(loaded)
	set, err := NewSecretSet([]SecretInput{{Name: "NPM_TOKEN", Value: []byte(passVal), Placeholder: []byte(phNPM)}}, WithSwapPatterns(swap))
	if err != nil {
		t.Fatal(err)
	}
	send := func(p *Policy, host string) Decision {
		return Decide(Request{Method: "GET", URL: "/", Host: host, SNI: host, Headers: map[string][]string{"X-T": {phNPM}}}, &State{Policy: p, Secrets: set})
	}
	if d := send(loaded, "api.agent.test"); !d.Allow {
		t.Fatalf("as loaded: %+v", d)
	}
	if d := send(build([]string{"api.agent.test"}, []string{"api.agent.test"}), "api.agent.test"); d.Allow || d.Code == "" {
		t.Errorf("after a deny of the agent's host: %+v", d)
	}
	if d := send(build(nil, nil), "api.agent.test"); d.Allow || d.Code != CodeSecretLeak {
		t.Errorf("after a reload that drops the agent's host: %+v", d)
	}
	if d := send(build([]string{"api.agent.test", "new.agent.test"}, nil), "new.agent.test"); d.Allow || d.Code != CodeSecretLeak {
		t.Errorf("a host that a reload adds: %+v", d)
	}
}
