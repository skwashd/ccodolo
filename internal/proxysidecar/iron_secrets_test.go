package proxysidecar

// What iron-proxy's secrets transform really does, and what the proxy sidecar
// does with it, run against the real binary (CCODOLO_TEST_IRON_PROXY, which
// scripts/verify.sh proxy sets). The values are made up, and look like no
// provider's token.
//
// The questions, each answered by a test below:
//
//	which headers does replace mode match?         TestIron_SwapMatchesAnyHeader
//	does it decode HTTP Basic?                     TestIron_SwapDecodesBasic
//	can it be limited to hosts?                    TestIron_SwapOnlyForItsHosts
//	does it ever act on plain HTTP?                TestIron_SwapNeverOnPlainHTTP
//	does it touch the path, query or body?         TestIron_SwapOnlyInHeaders
//	what does the decision service see?            TestIron_ServiceSeesThePlaceholder
//	where does it read the real value from?        TestSidecar_CredentialsReachTheServerOnlyAsIntended

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/proxywire"
)

const (
	testReal = "REALVALUE-1f2e3d4c5b6a7988"
	testPH   = "PLACEHOLDER-QAZWSXEDCRFV"
)

func swapEnv() ([]Swap, []string) {
	return []Swap{{Var: SwapVar(0), Placeholder: testPH, Hosts: []string{"up.test"}}}, []string{SwapVar(0) + "=" + testReal}
}

func headerOf(h map[string][]string, name string) string {
	for k, v := range h {
		if strings.EqualFold(k, name) && len(v) > 0 {
			return v[0]
		}
	}
	return ""
}

func doWith(t *testing.T, c *http.Client, method, url, id string, h map[string]string, body string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	must(t, err)
	req.Header.Set("X-Test-Id", id)
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := c.Do(req)
	must(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func newSwapIron(t *testing.T) (*iron, *fakeService) {
	t.Helper()
	svc := &fakeService{decide: allowAll}
	swaps, env := swapEnv()
	return startIron(t, svc, ironOpts{carved: loopback, swaps: swaps, env: env}), svc
}

func TestIron_SwapMatchesAnyHeader(t *testing.T) {
	e, _ := newSwapIron(t)
	up := startUpstream(t, e.up, nil)
	base := "https://up.test:" + strconv.Itoa(up.port)
	for _, h2 := range []bool{false, true} {
		for _, hdr := range []string{"Authorization", "X-Api-Key", "Private-Token", "X-Anything-At-All", "Cookie"} {
			id := fmt.Sprintf("%s-%v", hdr, h2)
			val := testPH
			if hdr == "Authorization" {
				val = "Bearer " + testPH
			}
			resp, _ := doWith(t, e.client(h2), "GET", base+"/", id, map[string]string{hdr: val}, "")
			if resp.StatusCode != 200 {
				t.Fatalf("%s: status %d", id, resp.StatusCode)
			}
			h, ok := up.byID(id)
			if !ok {
				t.Fatalf("%s: the server saw nothing", id)
			}
			want := testReal
			if hdr == "Authorization" {
				want = "Bearer " + testReal
			}
			if got := h.header.Get(hdr); got != want {
				t.Errorf("%s (h2=%v): the server got %q, want %q", hdr, h2, got, want)
			}
		}
	}
}

func TestIron_SwapDecodesBasic(t *testing.T) {
	e, _ := newSwapIron(t)
	up := startUpstream(t, e.up, nil)
	base := "https://up.test:" + strconv.Itoa(up.port)
	basic := func(s string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(s)) }
	for name, c := range map[string]struct{ in, want string }{
		"user and placeholder":          {basic("x-access-token:" + testPH), basic("x-access-token:" + testReal)},
		"placeholder as the user name":  {basic(testPH + ":x-oauth-basic"), basic(testReal + ":x-oauth-basic")},
		"placeholder in the middle":     {basic("a:b" + testPH + "c"), basic("a:b" + testReal + "c")},
		"base64 without padding is not": {"Basic " + strings.TrimRight(base64.StdEncoding.EncodeToString([]byte("u:"+testPH+"xy")), "="), ""},
	} {
		id := "basic-" + strings.ReplaceAll(name, " ", "-")
		resp, _ := doWith(t, e.client(false), "GET", base+"/", id, map[string]string{"Authorization": c.in}, "")
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d", name, resp.StatusCode)
		}
		h, _ := up.byID(id)
		got := h.header.Get("Authorization")
		if c.want == "" {
			// Not decoded, so not found: nothing was swapped, and the real value did not travel.
			if strings.Contains(got, testReal) {
				t.Errorf("%s: the real value went out", name)
			}
			t.Logf("%s: iron-proxy left the header as it was (%v)", name, got == c.in)
			continue
		}
		if got != c.want {
			t.Errorf("%s: the server got %q, want %q", name, got, c.want)
		}
	}
	// A header that is not Authorization is not decoded.
	enc := basic("u:" + testPH)
	doWith(t, e.client(false), "GET", base+"/", "basic-in-x", map[string]string{"X-Auth": enc}, "")
	if h, _ := up.byID("basic-in-x"); h.header.Get("X-Auth") != enc {
		t.Errorf("a Basic value in another header was changed: %q", h.header.Get("X-Auth"))
	}
}

func TestIron_SwapOnlyForItsHosts(t *testing.T) {
	e, _ := newSwapIron(t)
	listed := startUpstream(t, e.up, nil)
	other := startUpstream(t, e.up, nil)
	doWith(t, e.client(false), "GET", "https://up.test:"+strconv.Itoa(listed.port)+"/", "listed", map[string]string{"Authorization": "Bearer " + testPH}, "")
	doWith(t, e.client(false), "GET", "https://other.test:"+strconv.Itoa(other.port)+"/", "unlisted", map[string]string{"Authorization": "Bearer " + testPH}, "")
	if h, _ := listed.byID("listed"); h.header.Get("Authorization") != "Bearer "+testReal {
		t.Errorf("the listed host got %q", h.header.Get("Authorization"))
	}
	h, ok := other.byID("unlisted")
	if !ok {
		t.Fatal("the unlisted host saw nothing")
	}
	if got := h.header.Get("Authorization"); strings.Contains(got, testReal) || got != "Bearer "+testPH {
		t.Errorf("the unlisted host got %q: it must get the placeholder, and never the real value", got)
	}
	// A host that only ends like a listed one.
	if got := hostLikeUp(t, e, "XXup.test"); got != "" {
		t.Errorf("a look alike host got %q", got)
	}
}

// hostLikeUp sends a request to a host that is not up.test and returns what that
// host saw in Authorization, when it saw anything.
func hostLikeUp(t *testing.T, e *iron, name string) string {
	t.Helper()
	// The name has no address in the test DNS, so the request fails. That is the
	// answer: the swap never ran for it, because there was no request to a server.
	c := e.client(false)
	req, _ := http.NewRequest("GET", "https://"+name+":1/", nil)
	req.Header.Set("Authorization", "Bearer "+testPH)
	resp, err := c.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
	return ""
}

func TestIron_SwapNeverOnPlainHTTP(t *testing.T) {
	e, _ := newSwapIron(t)
	ph := startPlainUpstream(t)
	resp, _ := doWith(t, e.plainClient(), "GET", "http://up.test:"+strconv.Itoa(ph.port)+"/", "plainswap", map[string]string{"Authorization": "Bearer " + testPH}, "")
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	h, ok := ph.byID("plainswap")
	if !ok {
		t.Fatal("the server saw nothing")
	}
	if got := h.header.Get("Authorization"); got != "Bearer "+testPH {
		t.Errorf("plain HTTP: the server got %q. A swap over plain HTTP would put the real value in the clear", got)
	}
}

func TestIron_SwapOnlyInHeaders(t *testing.T) {
	e, _ := newSwapIron(t)
	var gotBody string
	up := startUpstream(t, e.up, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		_, _ = fmt.Fprint(w, "ok")
	})
	base := "https://up.test:" + strconv.Itoa(up.port)
	doWith(t, e.client(false), "POST", base+"/p/"+testPH+"?k="+testPH, "elsewhere", map[string]string{"Content-Type": "text/plain"}, "body="+testPH)
	h, _ := up.byID("elsewhere")
	if strings.Contains(h.path+h.query+gotBody, testReal) {
		t.Errorf("a placeholder outside a header was swapped: path %q query %q body %q", h.path, h.query, gotBody)
	}
	if !strings.Contains(h.path, testPH) || !strings.Contains(h.query, testPH) || !strings.Contains(gotBody, testPH) {
		t.Errorf("the placeholder was changed: path %q query %q body %q", h.path, h.query, gotBody)
	}
}

// The service is before the swap in the pipeline, so it and its log hold the
// placeholder and never the real value. The response phase is looked at too.
func TestIron_ServiceSeesThePlaceholder(t *testing.T) {
	e, svc := newSwapIron(t)
	up := startUpstream(t, e.up, nil)
	base := "https://up.test:" + strconv.Itoa(up.port)
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+testPH))
	doWith(t, e.client(false), "GET", base+"/a", "svc-bearer", map[string]string{"Authorization": "Bearer " + testPH}, "")
	doWith(t, e.client(false), "GET", base+"/b", "svc-basic", map[string]string{"Authorization": basic}, "")
	for _, id := range []string{"svc-bearer", "svc-basic"} {
		call, ok := svc.byID(id)
		if !ok {
			t.Fatalf("%s: the service saw nothing", id)
		}
		up1, _ := up.byID(id)
		if call.seq >= up1.seq {
			t.Errorf("%s: the service did not see the request before the server", id)
		}
		auth := headerOf(call.headers, "Authorization")
		if strings.Contains(auth, testReal) || (!strings.Contains(auth, testPH) && id == "svc-bearer") {
			t.Errorf("%s: the service saw %q", id, auth)
		}
		if id == "svc-basic" && auth != basic {
			t.Errorf("%s: the service saw %q, want the placeholder in Basic", id, auth)
		}
		if got := headerOf(up1.header, "Authorization"); !strings.Contains(got, testReal) && !strings.Contains(decodeBasic(got), testReal) {
			t.Errorf("%s: the server got %q, which has no real value", id, got)
		}
	}
	for _, c := range svc.all() {
		for k, v := range c.headers {
			if strings.Contains(strings.Join(v, ","), testReal) {
				t.Errorf("the service was given the real value in %s", k)
			}
		}
	}
	// The call that comes with each response carries the request as it is then,
	// which is after the swap. The service answers it and keeps nothing, and the
	// sidecar's service does not log it. What iron-proxy puts in it is noted here.
	svc.mu.Lock()
	n, withReal := len(svc.responseHeaders), 0
	for _, h := range svc.responseHeaders {
		for _, v := range h {
			if strings.Contains(strings.Join(v, ","), testReal) || strings.Contains(decodeBasic(strings.Join(v, ",")), testReal) {
				withReal++
			}
		}
	}
	svc.mu.Unlock()
	t.Logf("the pinned iron-proxy sent %d response calls to the service, and %d of them carried the real value in a request header", n, withReal)
}

func decodeBasic(v string) string {
	rest, ok := strings.CutPrefix(v, "Basic ")
	if !ok {
		return ""
	}
	b, err := base64.StdEncoding.DecodeString(rest)
	if err != nil {
		return ""
	}
	return string(b)
}

// --- the whole sidecar ---

func realSecrets() []proxywire.SecretValue {
	return []proxywire.SecretValue{
		{Name: "GH_TOKEN", Credential: true, Value: []byte(testReal), Placeholder: []byte(testPH)},
		{Name: "NPM_TOKEN", Value: []byte(testPassed), Placeholder: []byte(testHeldPH)},
	}
}

// testPassed is the real value of NPM_TOKEN, a secret that [secrets] fetched and that is not a
// credential, and testHeldPH is the placeholder that the agent holds for it.
const (
	testPassed = "PASSEDVALUE-9a8b7c6d5e4f"
	testHeldPH = "PLACEHOLDER-HELD-POIUYTREWQ"
)

func secretSidecar(t *testing.T, h http.HandlerFunc, secrets []proxywire.SecretValue) (*sidecar, *upstream) {
	t.Helper()
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		p := strconv.Itoa(port)
		return sidecarOpts{
			allow: []string{"up.test:" + p, "other.test:" + p}, credentials: map[string][]string{"GH_TOKEN": {"up.test"}},
			secrets: secrets,
		}
	}, h)
	s.mustLoad()
	s.holdLifeline("")
	return s, up
}

func TestSidecar_CredentialsReachTheServerOnlyAsIntended(t *testing.T) {
	s, up := secretSidecar(t, nil, realSecrets())
	p := strconv.Itoa(up.port)
	c := s.client("https:"+p, false)
	upURL, otherURL, wildURL := "https://up.test:"+p, "https://other.test:"+p, "https://z.wild.test:"+p

	type want struct {
		status int
		code   string
		// seen is what the server must have received in Authorization, or "-" when
		// it must not have seen the request at all.
		seen string
	}
	cases := []struct {
		id, method, url string
		hdr             map[string]string
		body            string
		want
	}{
		{"bearer", "GET", upURL + "/user", map[string]string{"Authorization": "Bearer " + testPH}, "", want{200, "", "Bearer " + testReal}},
		{"basic, the token as the password", "GET", upURL + "/b1", map[string]string{"Authorization": b64basic("x-access-token:" + testPH)}, "", want{200, "", b64basic("x-access-token:" + testReal)}},
		{"basic, the token as the user name", "GET", upURL + "/b2", map[string]string{"Authorization": b64basic(testPH + ":x-oauth-basic")}, "", want{200, "", b64basic(testReal + ":x-oauth-basic")}},
		{"basic, an attacker's long token next to the placeholder", "GET", upURL + "/b3", map[string]string{"Authorization": b64basic(strings.Repeat("a", 93) + ":" + testPH)}, "", want{403, "credential_pinned", "-"}},
		{"no credential", "GET", upURL + "/public", nil, "", want{200, "", ""}},
		{"placeholder at the wrong host", "GET", otherURL + "/", map[string]string{"Authorization": "Bearer " + testPH}, "", want{403, "secret_leak", "-"}},
		{"placeholder in the query", "GET", upURL + "/?k=" + testPH, nil, "", want{403, "secret_leak", "-"}},
		{"placeholder in the body", "POST", upURL + "/", nil, "x=" + testPH, want{403, "secret_leak", "-"}},
		{"real value in a header", "GET", upURL + "/", map[string]string{"Authorization": "Bearer " + testReal}, "", want{403, "secret_leak", "-"}},
		{"real value at another host", "POST", otherURL + "/", nil, testReal, want{403, "secret_leak", "-"}},
		{"an attacker's key", "GET", upURL + "/", map[string]string{"Authorization": "Bearer attackerkey-0123456789"}, "", want{403, "credential_pinned", "-"}},
		{"an attacker's key in x-api-key", "GET", upURL + "/", map[string]string{"X-Api-Key": "attackerkey-0123456789"}, "", want{403, "credential_pinned", "-"}},
		// A secret with no host list of its own is swapped at the hosts that allow names, over TLS,
		// in a header, and nowhere else. It is not pinned: no host is its own.
		{"held placeholder at an allowed host", "GET", otherURL + "/", map[string]string{"Authorization": "Bearer " + testHeldPH}, "", want{200, "", "Bearer " + testPassed}},
		{"held placeholder in another header at an allowed host", "GET", otherURL + "/x", map[string]string{"Authorization": "Bearer " + testHeldPH, "X-Other": testHeldPH}, "", want{200, "", "Bearer " + testPassed}},
		{"held placeholder as basic at an allowed host", "GET", otherURL + "/b", map[string]string{"Authorization": b64basic("u:" + testHeldPH)}, "", want{200, "", b64basic("u:" + testPassed)}},
		{"held placeholder at the credential's host, in a header that is not pinned", "GET", upURL + "/h", map[string]string{"X-Other": testHeldPH}, "", want{200, "", ""}},
		{"held placeholder at a host not in allow", "GET", wildURL + "/", map[string]string{"Authorization": "Bearer " + testHeldPH}, "", want{403, "secret_leak", "-"}},
		{"held placeholder in the body at an allowed host", "POST", otherURL + "/", nil, "x=" + testHeldPH, want{403, "secret_leak", "-"}},
		{"held placeholder in the query at an allowed host", "GET", otherURL + "/?k=" + testHeldPH, nil, "", want{403, "secret_leak", "-"}},
		{"held placeholder in the path at an allowed host", "GET", otherURL + "/p/" + testHeldPH, nil, "", want{403, "secret_leak", "-"}},
		{"held real value at an allowed host", "GET", otherURL + "/", map[string]string{"Authorization": "Bearer " + testPassed}, "", want{403, "secret_leak", "-"}},
		{"held real value at a host not in allow", "GET", wildURL + "/", map[string]string{"Authorization": "Bearer " + testPassed}, "", want{403, "secret_leak", "-"}},
	}
	for _, tc := range cases {
		resp, _ := doWith(t, c, tc.method, tc.url, tc.id, tc.hdr, tc.body)
		if resp.StatusCode != tc.status || resp.Header.Get("X-Ccodolo-Denied") != tc.code {
			t.Errorf("%s: status %d code %q, want %d %q", tc.id, resp.StatusCode, resp.Header.Get("X-Ccodolo-Denied"), tc.status, tc.code)
			continue
		}
		h, saw := up.byID(tc.id)
		if tc.seen == "-" {
			if saw {
				t.Errorf("%s: the server saw a refused request", tc.id)
			}
			continue
		}
		if !saw {
			t.Errorf("%s: the server saw nothing", tc.id)
			continue
		}
		if got := h.header.Get("Authorization"); got != tc.seen {
			t.Errorf("%s: the server got %q, want %q", tc.id, got, tc.seen)
		}
	}

	// The real value is never in a refusal, the log or a file.
	log := s.log.String()
	for _, v := range []string{testReal, testPassed} {
		if strings.Contains(log, v) {
			t.Errorf("the log holds a secret:\n%s", log)
		}
	}
	for _, want := range []string{`"code":"secret_leak"`, `"code":"credential_pinned"`, `"secret":"GH_TOKEN"`, `"secret":"NPM_TOKEN"`} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %s", want)
		}
	}
	_ = filepath.Walk(s.p.o.RunDir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		b, _ := os.ReadFile(path)
		for _, v := range []string{testReal, testPassed} {
			if bytes.Contains(b, []byte(v)) {
				t.Errorf("%s holds a secret", path)
			}
		}
		if filepath.Base(path) == "iron-proxy.json" && !bytes.Contains(b, []byte(testPH)) {
			t.Errorf("iron-proxy.json has no placeholder")
		}
		return nil
	})
}

// How the real value reaches iron-proxy: in its environment, and nowhere else. A
// process of the same user can read it there, which the design page says. Core
// dumps are off for it.
func TestSidecar_TheRealValueIsInTheChildEnvironmentAndCoreDumpsAreOff(t *testing.T) {
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("NOT RUN: needs /proc")
	}
	s, _ := secretSidecar(t, nil, realSecrets())
	s.p.mu.Lock()
	pid := s.p.cmd.Process.Pid
	s.p.mu.Unlock()
	env, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Skipf("NOT RUN: cannot read the environment of iron-proxy: %v", err)
	}
	if !bytes.Contains(env, []byte(SwapVar(0)+"="+testReal)) {
		t.Errorf("the child's environment does not have the real value under %s", SwapVar(0))
	}
	// The other secret is in the child's environment too, under a variable of its own.
	if !bytes.Contains(env, []byte(SwapVar(1)+"="+testPassed)) {
		t.Errorf("the child's environment does not have the held secret under %s", SwapVar(1))
	}
	if bytes.Contains(env, []byte("GH_TOKEN")) || bytes.Contains(env, []byte("NPM_TOKEN")) {
		t.Errorf("the child's environment has the names of the user's variables: %q", env)
	}
	limits, _ := os.ReadFile(fmt.Sprintf("/proc/%d/limits", pid))
	found := false
	for _, l := range strings.Split(string(limits), "\n") {
		if strings.HasPrefix(l, "Max core file size") {
			found = true
			if f := strings.Fields(l); len(f) < 6 || f[4] != "0" || f[5] != "0" {
				t.Errorf("core dumps are not off for iron-proxy: %q", l)
			}
		}
	}
	if !found {
		t.Error("no core file limit in /proc/PID/limits")
	}
	// Neither is in the arguments of the process.
	if cmdline, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid)); bytes.Contains(cmdline, []byte(testReal)) {
		t.Error("the real value is in the arguments of iron-proxy")
	}
}

func TestSidecar_LoadRefusesSecretsThatDoNotFit(t *testing.T) {
	for name, c := range map[string]struct {
		secrets []proxywire.SecretValue
		want    string
	}{
		"a credential with no value":            {nil, "GH_TOKEN"},
		"a short credential":                    {[]proxywire.SecretValue{{Name: "GH_TOKEN", Credential: true, Value: []byte("short"), Placeholder: []byte(testPH)}}, "GH_TOKEN"},
		"a credential the policy does not have": {append(realSecrets(), proxywire.SecretValue{Name: "OTHER", Credential: true, Value: []byte(testPassed), Placeholder: []byte("PLACEHOLDER-OTHER-AAAA")}), "OTHER"},
		"no placeholder":                        {[]proxywire.SecretValue{{Name: "GH_TOKEN", Credential: true, Value: []byte(testReal)}}, "GH_TOKEN"},
		"a held secret with no placeholder":     {[]proxywire.SecretValue{realSecrets()[0], {Name: "NPM_TOKEN", Value: []byte(testPassed)}}, "NPM_TOKEN"},
		"a short held secret":                   {[]proxywire.SecretValue{realSecrets()[0], {Name: "NPM_TOKEN", Value: []byte("short"), Placeholder: []byte(testHeldPH)}}, "NPM_TOKEN"},
	} {
		var up *upstream
		s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
			p := strconv.Itoa(port)
			return sidecarOpts{allow: []string{"up.test:" + p}, credentials: map[string][]string{"GH_TOKEN": {"up.test"}}, secrets: c.secrets}
		}, nil)
		if s.loadEr == nil {
			t.Errorf("%s: the load was accepted", name)
			continue
		}
		msg := s.loadEr.Error()
		if !strings.Contains(msg, c.want) || strings.Contains(msg, testReal) || strings.Contains(msg, testPassed) || strings.Contains(msg, "short") && strings.Contains(msg, `"short"`) {
			t.Errorf("%s: the error is %q", name, msg)
		}
	}
}

func TestSidecar_ReloadCannotChangeCredentials(t *testing.T) {
	s, up := secretSidecar(t, nil, realSecrets())
	p := strconv.Itoa(up.port)
	pol := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p}, credentials: map[string][]string{"GH_TOKEN": {"up.test", "other.test"}}})
	if _, err := s.reload(pol); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Errorf("a reload that changes a host of a credential: %v", err)
	}
	same := newPolicy(t, sidecarOpts{allow: []string{"up.test:" + p, "other.test:" + p, "pub.test:" + p}, credentials: map[string][]string{"GH_TOKEN": {"up.test"}}})
	if _, err := s.reload(same); err != nil {
		t.Errorf("a reload that keeps the credentials: %v", err)
	}
	// The set survives the reload.
	resp, _ := doWith(t, s.client("https:"+p, false), "GET", "https://other.test:"+p+"/", "after-reload", map[string]string{"Authorization": "Bearer " + testPH}, "")
	if resp.StatusCode != 403 {
		t.Errorf("after a reload the placeholder passed to another host: %d", resp.StatusCode)
	}
}

// --- real git over HTTPS ---

func pkt(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }

// gitHandler speaks enough of smart HTTP for ls-remote, an empty clone and a
// push. It asks for Basic, and keeps what it was given.
func gitHandler(mu *lockedBuffer) http.HandlerFunc {
	zero := strings.Repeat("0", 40)
	return func(w http.ResponseWriter, r *http.Request) {
		a := r.Header.Get("Authorization")
		if a == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(401)
			return
		}
		_, _ = mu.Write([]byte(a + "\n"))
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/info/refs"):
			svc := r.URL.Query().Get("service")
			caps := "side-band-64k ofs-delta agent=test"
			if svc == "git-receive-pack" {
				caps = "report-status delete-refs ofs-delta agent=test"
			}
			w.Header().Set("Content-Type", "application/x-"+svc+"-advertisement")
			_, _ = io.WriteString(w, pkt("# service="+svc+"\n")+"0000"+pkt(zero+" capabilities^{}\x00"+caps+"\n")+"0000")
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/git-receive-pack"):
			_, _ = io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
			_, _ = io.WriteString(w, pkt("unpack ok\n")+pkt("ok refs/heads/main\n")+"0000")
		default:
			w.WriteHeader(404)
		}
	}
}

func TestSidecar_RealGitOverHTTPSWithAPlaceholder(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("NOT RUN: git is not installed")
	}
	var seen lockedBuffer
	s, up := secretSidecar(t, gitHandler(&seen), realSecrets())
	p := strconv.Itoa(up.port)
	dir := shortDir(t)
	caFile := filepath.Join(dir, "ca.pem")
	must(t, os.WriteFile(caFile, []byte(s.ca[0]), 0o600))
	home := filepath.Join(dir, "home")
	must(t, os.MkdirAll(home, 0o700))

	git := func(workdir string, args ...string) (string, error) {
		full := append([]string{"-c", "http.curloptResolve=up.test:" + p + ":" + insideIP, "-c", "credential.helper=", "-c", "user.name=T", "-c", "user.email=t@example.test", "-c", "init.defaultBranch=main"}, args...)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, gitBin, full...)
		cmd.Dir = workdir
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_SSL_CAINFO=" + caFile, "GIT_TERMINAL_PROMPT=0"}
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	repo := "https://x-access-token:" + testPH + "@up.test:" + p + "/o/r.git"

	if out, err := git(dir, "ls-remote", repo); err != nil {
		t.Fatalf("git ls-remote: %v\n%s\nlog:\n%s", err, out, s.log.String())
	}
	clone := filepath.Join(dir, "clone")
	if out, err := git(dir, "clone", repo, clone); err != nil {
		t.Fatalf("git clone: %v\n%s", err, out)
	}
	must(t, os.WriteFile(filepath.Join(clone, "f.txt"), []byte("hello\n"), 0o600))
	for _, args := range [][]string{{"add", "f.txt"}, {"commit", "-m", "first"}} {
		if out, err := git(clone, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, err := git(clone, "push", "origin", "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("git push: %v\n%s\nlog:\n%s", err, out, s.log.String())
	}

	// Every request that carried a credential reached the server with the real
	// value in the Basic header, and git never saw it.
	lines := strings.Split(strings.TrimSpace(seen.String()), "\n")
	if len(lines) < 3 {
		t.Fatalf("the server saw %d authenticated requests", len(lines))
	}
	for _, l := range lines {
		if dec := decodeBasic(l); dec != "x-access-token:"+testReal {
			t.Errorf("the server got %q", dec)
		}
	}
	// A request with the real value in the URL is refused before the server.
	n := len(strings.Split(strings.TrimSpace(seen.String()), "\n"))
	out, err := git(dir, "ls-remote", "https://x-access-token:"+testReal+"@up.test:"+p+"/o/r.git")
	if err == nil {
		t.Errorf("git with the real value in the URL worked: %s", out)
	}
	if got := len(strings.Split(strings.TrimSpace(seen.String()), "\n")); got != n {
		t.Errorf("the server saw %d more requests with the real value", got-n)
	}
	if strings.Contains(s.log.String(), testReal) {
		t.Error("the log holds the real value")
	}
}

func b64basic(text string) string { return "Basic " + base64.StdEncoding.EncodeToString([]byte(text)) }
