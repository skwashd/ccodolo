package proxysidecar

// The proxy signs AWS requests with the key pair that [secrets] fetched. The container's AWS SDK
// signs with placeholder keys, and iron-proxy's aws_auth transform (at the pinned version) reads
// the region and service from the credential scope, takes the placeholder signature off and signs
// again with the real pair. These tests run that against the real iron-proxy
// (CCODOLO_TEST_IRON_PROXY, which scripts/verify.sh proxy sets), with a fake AWS server that
// checks the signature against the real secret (sigv4_test.go). They do not reach AWS.
//
//	the real iron-proxy, with a decision service that the test controls:
//	  the order: the service decides first, signing follows              TestIron_AWSServiceDecidesBeforeSigning
//	  only the listed hosts and ports are signed for                     TestIron_AWSSigningHostsAreOnlyTheOnesListed
//	the whole sidecar (decision service, secrets check, iron-proxy):
//	  a placeholder signed request arrives signed with the real pair     TestSidecar_AWSRequestIsSignedWithTheRealPair
//	  a host that is not allowed, a host that is not AWS                 TestSidecar_AWSSigningNeverMakesAHostAllowed
//	  presigned URLs and the placeholders elsewhere                      TestSidecar_AWSPlaceholdersAreRefusedElsewhere
//	  the body limit, a chunked body, aws-chunked, unsigned requests     TestSidecar_AWSBodiesAndUnsignedRequests
//	  a reload                                                           TestSidecar_AWSReloadOnlyNarrows

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/decisiond"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

// The values are made up. The placeholders have the shape that ccodolo gives them.
const (
	awsRealID     = "AKIA" + "REALREAL0123456A"
	awsRealSecret = "RealSecret+abcdefghijklmnop/qrstuv0123456789"
	awsPHID       = "AKIA" + "PLACEHOLDER01234"
	awsPHSecret   = "PhSecretKeyAbcdefghijklmnopqrstuvwxyz+/0123"
)

func awsPair() []proxywire.SecretValue {
	return []proxywire.SecretValue{
		{Name: "AWS_ACCESS_KEY_ID", Value: []byte(awsRealID), Placeholder: []byte(awsPHID)},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: []byte(awsRealSecret), Placeholder: []byte(awsPHSecret)},
	}
}

var awsTestHosts = []string{
	"s3.us-east-1.amazonaws.com", "sts.amazonaws.com", "evil.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com",
	"mybucket.s3.us-east-1.amazonaws.com",
	"up.test", "other.test",
}

func init() {
	for _, h := range awsTestHosts {
		testNames[h] = "127.0.0.1"
	}
}

// awsServer is a fake AWS: it checks the signature of each request against the real pair, and
// remembers what it found by the id of the request.
type awsServer struct {
	mu       sync.Mutex
	verdicts map[string]error
	bodies   map[string]int
}

func newAWSServer() *awsServer {
	return &awsServer{verdicts: map[string]error{}, bodies: map[string]int{}}
}

func (a *awsServer) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	err := verifySigV4(r, body, awsRealID, awsRealSecret)
	a.mu.Lock()
	a.verdicts[r.Header.Get("X-Test-Id")] = err
	a.bodies[r.Header.Get("X-Test-Id")] = len(body)
	a.mu.Unlock()
	if err != nil {
		http.Error(w, "SignatureDoesNotMatch: "+err.Error(), http.StatusForbidden)
		return
	}
	_, _ = io.WriteString(w, "signed ok")
}

func (a *awsServer) verdict(id string) (error, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	err, ok := a.verdicts[id]
	return err, ok
}

// awsNoLeak fails when a request that reached the server holds a placeholder or a real secret
// where only a signed request should be: the placeholder key ID and secret, the real secret, in
// any header, the path or the query.
func awsNoLeak(t *testing.T, up *upstream) {
	t.Helper()
	for _, h := range up.all() {
		text := h.path + "?" + h.query
		for k, v := range h.header {
			text += "\n" + k + ": " + strings.Join(v, ",")
		}
		for _, bad := range []string{awsPHID, awsPHSecret, awsRealSecret} {
			if strings.Contains(text, bad) {
				t.Errorf("%s: the server got %q", h.id, bad[:6]+"...")
			}
		}
	}
}

// awsReq makes a request that an AWS SDK would send, signed with the placeholders, or with key
// and secret when they are given.
func awsReq(t *testing.T, method, url, id string, body []byte, extra map[string]string, keys ...string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	must(t, err)
	req.Header.Set("X-Test-Id", id)
	var names []string
	for k, v := range extra {
		req.Header.Set(k, v)
		names = append(names, strings.ToLower(k))
	}
	key, secret := awsPHID, awsPHSecret
	if len(keys) == 2 {
		key, secret = keys[0], keys[1]
	}
	signWith(req, body, key, secret, "us-east-1", "s3", time.Now(), names...)
	return req
}

// awsClient lets the client keep its connections alive, which is how an SDK sends. The clients of
// the harness close each one, and write a "Connection: close" header, which is not what the tests
// are about: see TestSidecar_AWSHopByHopHeadersBreakTheSignature.
func awsClient(c *http.Client) *http.Client {
	c.Transport.(*http.Transport).DisableKeepAlives = false
	return c
}

func awsDo(t *testing.T, c *http.Client, req *http.Request) (*http.Response, string) {
	t.Helper()
	resp, err := c.Do(req)
	must(t, err)
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// awsSidecar is the whole sidecar with the AWS pair, an upstream that is a fake AWS, and allow
// entries for the hosts that the tests use.
func awsSidecar(t *testing.T, allow func(p string) []string) (*sidecar, *upstream, *awsServer, string) {
	t.Helper()
	ironBinary(t)
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, awsTestHosts...)
	srv := newAWSServer()
	u := startUpstream(t, cert, srv.handle)
	port := strconv.Itoa(u.port)
	s := startSidecar(t, sidecarOpts{
		allow:   allow(port),
		secrets: append(awsPair(), proxywire.SecretValue{Name: "NPM_TOKEN", Value: []byte(testPassed), Placeholder: []byte(testHeldPH)}),
		opts:    func(op *Options) { op.ChildEnv = []string{"SSL_CERT_FILE=" + cert.pemFile} },
	})
	s.mustLoad()
	s.holdLifeline("")
	return s, u, srv, port
}

func defaultAWSAllow(p string) []string {
	return []string{"s3.us-east-1.amazonaws.com:" + p, "sts.amazonaws.com:" + p, "bedrock-runtime.us-east-1.amazonaws.com:" + p, "up.test:" + p}
}

func TestSidecar_AWSRequestIsSignedWithTheRealPair(t *testing.T) {
	s, up, srv, p := awsSidecar(t, defaultAWSAllow)
	for _, h2 := range []bool{false, true} {
		c := awsClient(s.client("https:"+p, h2))
		for _, host := range []string{"s3.us-east-1.amazonaws.com", "sts.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com"} {
			id := host + "/" + strconv.FormatBool(h2)
			body := []byte("Action=GetCallerIdentity&Version=2011-06-15")
			resp, text := awsDo(t, c, awsReq(t, "POST", "https://"+host+":"+p+"/a/b?list=1&x=a+b", id, body, nil))
			if resp.StatusCode != 200 {
				t.Fatalf("%s: status %d %q (denied %q)\nlog:\n%s", id, resp.StatusCode, text, resp.Header.Get("X-Ccodolo-Denied"), s.log.String())
			}
			if err, ok := srv.verdict(id); !ok || err != nil {
				t.Errorf("%s: the server's check of the signature: %v (reached: %v)", id, err, ok)
			}
			h, _ := up.byID(id)
			if !strings.Contains(h.header.Get("Authorization"), "Credential="+awsRealID+"/") {
				t.Errorf("%s: the server's Authorization header does not name the real key ID", id)
			}
		}
	}
	// A header that the client signed and the proxy swaps is signed after the swap, so the
	// server's check passes with the real value in it.
	c := awsClient(s.client("https:"+p, false))
	req := awsReq(t, "GET", "https://s3.us-east-1.amazonaws.com:"+p+"/", "swapped", nil, map[string]string{"X-Amz-Meta-Token": testHeldPH})
	resp, text := awsDo(t, c, req)
	if err, _ := srv.verdict("swapped"); resp.StatusCode != 200 || err != nil {
		t.Fatalf("a swap and a signature in one request: %d %q %v", resp.StatusCode, text, err)
	}
	if h, _ := up.byID("swapped"); h.header.Get("X-Amz-Meta-Token") != testPassed {
		t.Errorf("the other held token was not swapped: %q", h.header.Get("X-Amz-Meta-Token"))
	}
	awsNoLeak(t, up)
	for _, bad := range []string{awsRealSecret, awsRealID, awsPHSecret} {
		if strings.Contains(s.log.String(), bad) {
			t.Errorf("the log holds %s", bad[:6]+"...")
		}
	}
}

func TestSidecar_AWSSigningNeverMakesAHostAllowed(t *testing.T) {
	s, up, srv, p := awsSidecar(t, defaultAWSAllow)
	c := awsClient(s.client("https:"+p, false))
	// A signing host that allow does not name gets no signature: the placeholder is refused there.
	resp, _ := awsDo(t, c, awsReq(t, "GET", "https://evil.amazonaws.com:"+p+"/", "evil", nil, nil))
	if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("a host that is not allowed: %d %q", resp.StatusCode, resp.Header.Get("X-Ccodolo-Denied"))
	}
	if _, saw := up.byID("evil"); saw {
		t.Error("the server saw a request to a host that is not allowed")
	}
	// A host that is not AWS: the placeholder is refused as a leak, and nothing is signed.
	resp, _ = awsDo(t, c, awsReq(t, "GET", "https://up.test:"+p+"/", "notaws", nil, nil))
	if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("the placeholder at a host that is not AWS: %d %q", resp.StatusCode, resp.Header.Get("X-Ccodolo-Denied"))
	}
	// A request to that host that is signed by something else is let through, and not touched:
	// no signature of ours is added. The Authorization header is the one the client sent.
	other := awsReq(t, "GET", "https://up.test:"+p+"/", "other-key", nil, nil, "AKIA"+"ATTACKER0123456", "attackers-own-secret-0123456789abcdef")
	sent := other.Header.Get("Authorization")
	if resp, _ := awsDo(t, c, other); resp.StatusCode == 403 && resp.Header.Get("X-Ccodolo-Denied") != "" {
		t.Errorf("a request signed with another key to a host that is not AWS: refused %q", resp.Header.Get("X-Ccodolo-Denied"))
	}
	if h, ok := up.byID("other-key"); !ok || h.header.Get("Authorization") != sent {
		t.Error("a request to a host that is not AWS got a signature of ours, or was changed")
	}
	if err, _ := srv.verdict("other-key"); err == nil {
		t.Error("the server accepted a request signed with the attacker's key")
	}
	awsNoLeak(t, up)
}

func TestSidecar_AWSPlaceholdersAreRefusedElsewhere(t *testing.T) {
	s, up, _, p := awsSidecar(t, defaultAWSAllow)
	c := awsClient(s.client("https:"+p, false))
	base := "https://s3.us-east-1.amazonaws.com:" + p
	cases := map[string]*http.Request{
		// A presigned URL made in the container carries the placeholder key ID in its query.
		"presigned": mustReq(t, "GET", base+"/b/k?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential="+awsPHID+"%2F20261228%2Fus-east-1%2Fs3%2Faws4_request&X-Amz-Signature=00", nil),
		"path":      mustReq(t, "GET", base+"/"+awsPHID, nil),
		"body-id":   mustReq(t, "POST", base+"/", []byte("key="+awsPHID)),
		"body-key":  mustReq(t, "POST", base+"/", []byte(awsPHSecret)),
		"header":    mustReq(t, "GET", base+"/", nil, "X-Amz-Meta-Id", awsPHID),
		"key-hdr":   mustReq(t, "GET", base+"/", nil, "X-Key", awsPHSecret),
		"real-id":   mustReq(t, "GET", base+"/", nil, "X-Key", awsRealID),
		"real-key":  mustReq(t, "POST", base+"/", []byte(awsRealSecret)),
	}
	for id, req := range cases {
		req.Header.Set("X-Test-Id", id)
		resp, _ := awsDo(t, c, req)
		if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
			t.Errorf("%s: %d %q, want secret_leak", id, resp.StatusCode, resp.Header.Get("X-Ccodolo-Denied"))
		}
		if _, saw := up.byID(id); saw {
			t.Errorf("%s: the server saw it", id)
		}
	}
	// The placeholder secret in the signed Authorization header, where a correct client never puts it.
	req := awsReq(t, "GET", base+"/", "secret-in-auth", nil, nil)
	req.Header.Set("Authorization", req.Header.Get("Authorization")+", Extra="+awsPHSecret)
	if resp, _ := awsDo(t, c, req); resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("the placeholder secret in Authorization: %q", resp.Header.Get("X-Ccodolo-Denied"))
	}
	awsNoLeak(t, up)
}

func mustReq(t *testing.T, method, url string, body []byte, hdr ...string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	must(t, err)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	return req
}

// The limits of aws_auth, as run. The body is held whole to be hashed. iron-proxy shows the proxy
// only the first decisiond.MaxRequestBodyBytes of a body, so a body at or over the limit is refused
// by the decision service as body_too_large before aws_auth runs (aws_auth would refuse it too, as
// body_truncated, with 413). A chunked body has no length, and is refused by default. A request with no
// SigV4 Authorization header at a host that is signed for is refused, whatever else it carries:
// that includes an unsigned request and a bearer token.
func TestSidecar_AWSBodiesAndUnsignedRequests(t *testing.T) {
	s, up, srv, p := awsSidecar(t, defaultAWSAllow)
	c := awsClient(s.client("https:"+p, false))
	base := "https://s3.us-east-1.amazonaws.com:" + p
	limit := int(decisiond.MaxRequestBodyBytes)
	for _, tc := range []struct {
		id   string
		size int
		ok   bool
	}{{"small", 1 << 10, true}, {"limit-1", limit - 1, true}, {"limit", limit, false}, {"limit+1", limit + 1, false}} {
		body := bytes.Repeat([]byte("x"), tc.size)
		resp, text := awsDo(t, c, awsReq(t, "PUT", base+"/b/"+tc.id, tc.id, body, nil))
		err, reached := srv.verdict(tc.id)
		switch {
		case tc.ok && (resp.StatusCode != 200 || err != nil):
			t.Errorf("%s: %d %q %v", tc.id, resp.StatusCode, text, err)
		case !tc.ok && (resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "body_too_large" || reached):
			t.Errorf("%s: status %d %q (%q), reached %v: a body at the limit is refused by the decision service as body_too_large", tc.id, resp.StatusCode, text, resp.Header.Get("X-Ccodolo-Denied"), reached)
		}
	}
	// A chunked body: no Content-Length, so the body cannot be checked for truncation.
	for _, h2 := range []bool{false, true} {
		id := "chunked-" + strconv.FormatBool(h2)
		body := []byte("chunked body")
		req := awsReq(t, "PUT", base+"/b/c", id, body, nil)
		req.Body, req.ContentLength = io.NopCloser(bytes.NewReader(body)), -1
		resp, text := awsDo(t, awsClient(s.client("https:"+p, h2)), req)
		if resp.StatusCode != 400 || !strings.Contains(text, "chunked_body_not_allowed") {
			t.Errorf("chunked (h2=%v): %d %q", h2, resp.StatusCode, text)
		}
		if _, saw := up.byID(id); saw {
			t.Errorf("chunked (h2=%v): the server saw it", h2)
		}
	}
	// S3's aws-chunked upload: the body is framed and signed in chunks with the placeholder, and
	// the content hash is a marker. aws_auth hashes the body as it is and writes that hash in
	// place of the marker, so the server cannot read the framing as S3 does. Recorded, not
	// supported.
	body := []byte("5;chunk-signature=00\r\nhello\r\n0;chunk-signature=00\r\n\r\n")
	req := mustReq(t, "PUT", base+"/b/aws-chunked", body, "X-Test-Id", "aws-chunked", "Content-Encoding", "aws-chunked", "X-Amz-Decoded-Content-Length", "5")
	signWith(req, body, awsPHID, awsPHSecret, "us-east-1", "s3", time.Now(), "content-encoding", "x-amz-decoded-content-length")
	req.Header.Set("X-Amz-Content-Sha256", "STREAMING-AWS4-HMAC-SHA256-PAYLOAD")
	resp, _ := awsDo(t, c, req)
	h, ok := up.byID("aws-chunked")
	if !ok {
		t.Fatalf("aws-chunked: the server saw nothing (%d)", resp.StatusCode)
	}
	if got := h.header.Get("X-Amz-Content-Sha256"); got == "STREAMING-AWS4-HMAC-SHA256-PAYLOAD" {
		t.Errorf("the streaming marker went through, which S3 would accept: %q", got)
	}
	// No signature at a signing host: refused by aws_auth, which needs the credential scope.
	for id, req := range map[string]*http.Request{
		"anon":   mustReq(t, "GET", base+"/public", nil, "X-Test-Id", "anon"),
		"bearer": mustReq(t, "GET", base+"/", nil, "X-Test-Id", "bearer", "Authorization", "Bearer some-token-that-is-not-held-0123"),
	} {
		resp, text := awsDo(t, c, req)
		if resp.StatusCode != 400 || !strings.Contains(text, "missing_sigv4") {
			t.Errorf("%s: %d %q", id, resp.StatusCode, text)
		}
		if _, saw := up.byID(id); saw {
			t.Errorf("%s: the server saw it", id)
		}
	}
	awsNoLeak(t, up)
}

func TestSidecar_AWSReloadOnlyNarrows(t *testing.T) {
	s, up, srv, p := awsSidecar(t, defaultAWSAllow)
	c := awsClient(s.client("https:"+p, false))
	base := "https://s3.us-east-1.amazonaws.com:" + p
	if resp, _ := awsDo(t, c, awsReq(t, "GET", base+"/", "before", nil, nil)); resp.StatusCode != 200 {
		t.Fatalf("before the reload: %d", resp.StatusCode)
	}
	// A host that a reload adds to allow is allowed by the policy, and is not signed for: the
	// signing hosts were fixed at load, so the placeholder is refused there.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: append(defaultAWSAllow(p), "evil.amazonaws.com:"+p)})); err != nil {
		t.Fatal(err)
	}
	resp0, _ := awsDo(t, c, awsReq(t, "GET", "https://evil.amazonaws.com:"+p+"/", "added", nil, nil))
	if resp0.StatusCode != 403 || resp0.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("a signing host added by a reload: %d %q", resp0.StatusCode, resp0.Header.Get("X-Ccodolo-Denied"))
	}
	if _, saw := up.byID("added"); saw {
		t.Error("the server saw a request to an AWS host that a reload added")
	}
	// A host leaves allow: it is refused before signing. Another signing host still works.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"sts.amazonaws.com:" + p, "up.test:" + p}})); err != nil {
		t.Fatal(err)
	}
	resp, _ := awsDo(t, c, awsReq(t, "GET", base+"/", "after", nil, nil))
	if resp.StatusCode != 403 || resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("after a reload that dropped the host: %d %q", resp.StatusCode, resp.Header.Get("X-Ccodolo-Denied"))
	}
	if _, saw := up.byID("after"); saw {
		t.Error("the server saw a request to a host that left allow")
	}
	if resp, _ := awsDo(t, c, awsReq(t, "GET", "https://sts.amazonaws.com:"+p+"/", "sts-after", nil, nil)); resp.StatusCode != 200 {
		t.Errorf("a signing host that is still allowed: %d", resp.StatusCode)
	}
	// A net deny of a host that allow has: refused.
	if _, err := s.reload(newPolicy(t, sidecarOpts{allow: []string{"sts.amazonaws.com:" + p, "up.test:" + p}, deny: []string{"sts.amazonaws.com"}})); err != nil {
		t.Fatal(err)
	}
	resp, _ = awsDo(t, c, awsReq(t, "GET", "https://sts.amazonaws.com:"+p+"/", "sts-denied", nil, nil))
	if resp.StatusCode != 403 {
		t.Errorf("after a net deny: %d", resp.StatusCode)
	}
	if _, saw := up.byID("sts-denied"); saw {
		t.Error("the server saw a request to a denied host")
	}
	// The placeholders are still refused where they were, and nothing changed what is signed with.
	if resp, _ := awsDo(t, c, awsReq(t, "GET", "https://up.test:"+p+"/", "still-notaws", nil, nil)); resp.Header.Get("X-Ccodolo-Denied") != "secret_leak" {
		t.Errorf("the placeholder at a host that is not AWS after a reload: %q", resp.Header.Get("X-Ccodolo-Denied"))
	}
	if err, ok := srv.verdict("before"); !ok || err != nil {
		t.Errorf("the first request was not signed correctly: %v", err)
	}
	awsNoLeak(t, up)
}

// The order of the transforms, run: the decision service is asked first and sees the request as
// the container sent it, with the placeholder signature. A refusal by the service means that
// aws_auth never signs and the server never sees the request. A header that the secrets
// transform swaps is signed with its real value, and the two transforms never write the same
// header.
func TestIron_AWSServiceDecidesBeforeSigning(t *testing.T) {
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, awsTestHosts...)
	srv := newAWSServer()
	up := startUpstream(t, cert, srv.handle)
	p := strconv.Itoa(up.port)
	svc := &fakeService{decide: allowAll}
	swaps := []Swap{{Var: SwapVar(2), Placeholder: testHeldPH, Patterns: []netpolicy.Pattern{{Host: "s3.us-east-1.amazonaws.com", Port: up.port}}}}
	env := []string{SwapVar(0) + "=" + awsRealID, SwapVar(1) + "=" + awsRealSecret, SwapVar(2) + "=" + testPassed}
	e := startIron(t, svc, ironOpts{carved: loopback, swaps: swaps, env: env, sharedUp: &cert, aws: &AWSSign{KeyIDVar: SwapVar(0), SecretVar: SwapVar(1), Patterns: []netpolicy.Pattern{{Host: "s3.us-east-1.amazonaws.com", Port: up.port}}}})
	cfg := string(e.cfgBytes)
	if g, s, a := strings.Index(cfg, `"grpc"`), strings.Index(cfg, `"secrets"`), strings.Index(cfg, `"aws_auth"`); g >= s || s >= a {
		t.Fatalf("the config is not in the order grpc, secrets, aws_auth")
	}
	req := awsReq(t, "GET", "https://s3.us-east-1.amazonaws.com:"+p+"/k", "ok", nil, map[string]string{"X-Amz-Meta-Token": testHeldPH})
	placeholderAuth := req.Header.Get("Authorization")
	resp, text := awsDo(t, awsClient(e.client(false)), req)
	if resp.StatusCode != 200 {
		t.Fatalf("status %d %q\n%s", resp.StatusCode, text, e.log.String())
	}
	call, _ := svc.byID("ok")
	if got := headerOf(call.headers, "Authorization"); got != placeholderAuth {
		t.Errorf("the service did not see the request as the container sent it: %q", got)
	}
	if got := headerOf(call.headers, "X-Amz-Meta-Token"); got != testHeldPH {
		t.Errorf("the service saw %q for the held token", got)
	}
	h, _ := up.byID("ok")
	if call.seq >= h.seq || h.header.Get("Authorization") == placeholderAuth {
		t.Error("the service was not asked before the server was reached, or the placeholder signature went through")
	}
	if err, _ := srv.verdict("ok"); err != nil {
		t.Errorf("the server's check: %v", err)
	}
	if h.header.Get("X-Amz-Meta-Token") != testPassed {
		t.Errorf("the swap did not happen: %q", h.header.Get("X-Amz-Meta-Token"))
	}
	for _, c := range svc.all() {
		for k, v := range c.headers {
			if strings.Contains(strings.Join(v, ","), awsRealID) || strings.Contains(strings.Join(v, ","), testPassed) {
				t.Errorf("the service was given a real value in %s", k)
			}
		}
	}
	// A service that refuses: nothing is signed, and the server sees nothing.
	svc.mu.Lock()
	svc.decide = refuseAll
	svc.mu.Unlock()
	resp, _ = awsDo(t, awsClient(e.client(false)), awsReq(t, "GET", "https://s3.us-east-1.amazonaws.com:"+p+"/k", "refused", nil, nil))
	if resp.StatusCode != 403 {
		t.Errorf("a refusal by the service: %d", resp.StatusCode)
	}
	if _, saw := up.byID("refused"); saw {
		t.Error("the server saw a request that the service refused")
	}
}

// The rules that are written into the config sign for the exact hosts and ports that the user
// named, and for no others, even for a host that netpolicy.IsAWSSigningHost says is an AWS name.
// iron-proxy runs them: a request that is signed has the real key ID in its Authorization header,
// and one that is not keeps the one the client sent. A request with no signature at a host that is
// not in the list passes untouched, so the missing_sigv4 refusal is only for the listed hosts.
func TestIron_AWSSigningHostsAreOnlyTheOnesListed(t *testing.T) {
	hosts := []string{
		"amazonaws.com", "s3.amazonaws.com", "bedrock-runtime.us-east-1.amazonaws.com", "a.b.c.amazonaws.com",
		"amazonaws.com.cn", "s3.cn-north-1.amazonaws.com.cn", "bedrock.us-east-1.api.aws", "x.api.aws", "api.aws",
		"evilamazonaws.com", "amazonaws.com.evil.test", "s3.amazonaws.com.evil.test", "xapi.aws", "evilapi.aws",
		"amazonaws.co", "example.com", "aws.amazon.com", "UPPER.AMAZONAWS.COM",
	}
	listed := map[string]bool{"s3.amazonaws.com": true, "bedrock.us-east-1.api.aws": true, "s3.cn-north-1.amazonaws.com.cn": true, "amazonaws.com": true}
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, hosts...)
	srv := newAWSServer()
	up := startUpstream(t, cert, srv.handle)
	other := startUpstream(t, cert, srv.handle)
	names := map[string]string{}
	for _, h := range hosts {
		names[strings.ToLower(h)] = "127.0.0.1"
	}
	var patterns []netpolicy.Pattern
	for _, h := range []string{"s3.amazonaws.com", "bedrock.us-east-1.api.aws", "s3.cn-north-1.amazonaws.com.cn", "amazonaws.com"} {
		if !netpolicy.IsAWSSigningHost(h) {
			t.Fatalf("%s is not an AWS signing host", h)
		}
		patterns = append(patterns, netpolicy.Pattern{Host: h, Port: up.port})
	}
	env := []string{SwapVar(0) + "=" + awsRealID, SwapVar(1) + "=" + awsRealSecret}
	e := startIron(t, &fakeService{decide: allowAll}, ironOpts{carved: loopback, names: names, env: env, sharedUp: &cert, aws: &AWSSign{KeyIDVar: SwapVar(0), SecretVar: SwapVar(1), Patterns: patterns}})
	p := strconv.Itoa(up.port)
	signedAt := func(u *upstream, id string) (bool, bool) {
		h, ok := u.byID(id)
		return strings.Contains(h.header.Get("Authorization"), "Credential="+awsRealID+"/"), ok
	}
	for i, host := range hosts {
		id := "h" + strconv.Itoa(i)
		resp, text := awsDo(t, awsClient(e.client(false)), awsReq(t, "GET", "https://"+host+":"+p+"/", id, nil, nil))
		h, ok := up.byID(id)
		if !ok {
			t.Errorf("%s: the server saw nothing: %d %q", host, resp.StatusCode, text)
			continue
		}
		signed, _ := signedAt(up, id)
		if want := listed[strings.ToLower(host)]; signed != want {
			t.Errorf("%s: iron-proxy signed it: %v, listed: %v", host, signed, want)
		}
		if !signed && !strings.Contains(h.header.Get("Authorization"), "Credential="+awsPHID+"/") {
			t.Errorf("%s: a host that is not signed for had its Authorization header changed", host)
		}
		// With no signature at all: refused by aws_auth at a listed host, and untouched elsewhere.
		aid := id + "-anon"
		resp, text = awsDo(t, awsClient(e.client(false)), mustReq(t, "GET", "https://"+host+":"+p+"/public", nil, "X-Test-Id", aid))
		_, reached := up.byID(aid)
		switch want := listed[strings.ToLower(host)]; {
		case want && (resp.StatusCode != 400 || reached || !strings.Contains(text, "missing_sigv4")):
			t.Errorf("%s: an unsigned request at a listed host: %d %q, reached %v", host, resp.StatusCode, text, reached)
		case !want && (!reached || strings.Contains(text, "missing_sigv4")):
			t.Errorf("%s: an unsigned request at a host that is not listed: %d %q, reached %v", host, resp.StatusCode, text, reached)
		}
	}
	// A listed host on another port is not signed for.
	awsDo(t, awsClient(e.client(false)), awsReq(t, "GET", "https://s3.amazonaws.com:"+strconv.Itoa(other.port)+"/", "port", nil, nil))
	if signed, ok := signedAt(other, "port"); !ok || signed {
		t.Errorf("a listed host on another port: reached %v, signed %v", ok, signed)
	}
}

// iron-proxy's aws_auth signs every header that the request has when it runs, and then iron-proxy
// takes the hop by hop headers off before it sends the request on (Connection, Keep-Alive, Te,
// Upgrade, and what Connection names). A client that sends one of them, as a Node program does
// with "Connection: keep-alive", gets a signature over a header that AWS never receives, and AWS
// refuses it. This records that at the pinned version. It is not fixed here: see
// docs/development/network-controls.md.
func TestSidecar_AWSHopByHopHeadersBreakTheSignature(t *testing.T) {
	s, up, srv, p := awsSidecar(t, defaultAWSAllow)
	c := awsClient(s.client("https:"+p, false))
	base := "https://s3.us-east-1.amazonaws.com:" + p
	for _, tc := range []struct {
		id, header, value string
		broken            bool
	}{{"plain", "X-Not-Hop", "1", false}, {"connection", "Connection", "keep-alive", true}, {"keepalive", "Keep-Alive", "timeout=5", true}} {
		resp, _ := awsDo(t, c, awsReq(t, "GET", base+"/", tc.id, nil, nil))
		_ = resp
		req := mustReq(t, "GET", base+"/", nil, "X-Test-Id", tc.id, tc.header, tc.value)
		signWith(req, nil, awsPHID, awsPHSecret, "us-east-1", "s3", time.Now())
		resp, _ = awsDo(t, c, req)
		err, reached := srv.verdict(tc.id)
		if !reached {
			t.Errorf("%s: the server saw nothing (%d)", tc.id, resp.StatusCode)
			continue
		}
		if (err != nil) != tc.broken {
			t.Errorf("%s: signature check error = %v, want broken = %v", tc.id, err, tc.broken)
		}
	}
	awsNoLeak(t, up)
}

// A wildcard of allow on an AWS domain becomes an aws_auth rule of the form "*.name", and the
// real iron-proxy signs at the hosts under it. Which hosts the wildcard names, and that a
// customer's host is not one, is the decision service's part: TestWildcardOnAWS and
// TestSigningPatterns in internal/netpolicy. The whole sidecar cannot run this, because its
// upstream is on loopback and only an exact name with a port may lead to a private address.
func TestIron_AWSWildcardRuleIsSignedFor(t *testing.T) {
	dir := shortDir(t)
	cert := makeUpstreamCert(t, dir, awsTestHosts...)
	srv := newAWSServer()
	up := startUpstream(t, cert, srv.handle)
	p := strconv.Itoa(up.port)
	svc := &fakeService{decide: allowAll}
	env := []string{SwapVar(0) + "=" + awsRealID, SwapVar(1) + "=" + awsRealSecret}
	e := startIron(t, svc, ironOpts{carved: loopback, env: env, sharedUp: &cert, aws: &AWSSign{KeyIDVar: SwapVar(0), SecretVar: SwapVar(1), Patterns: []netpolicy.Pattern{{Host: "amazonaws.com", Wildcard: true, Port: up.port}}}})
	if !strings.Contains(string(e.cfgBytes), `"host": "*.amazonaws.com"`) {
		t.Fatalf("the config has no wildcard rule:\n%s", e.cfgBytes)
	}
	c := awsClient(e.client(false))
	for _, host := range []string{"s3.us-east-1.amazonaws.com", "mybucket.s3.us-east-1.amazonaws.com", "sts.amazonaws.com"} {
		resp, text := awsDo(t, c, awsReq(t, "GET", "https://"+host+":"+p+"/k", host, nil, nil))
		if resp.StatusCode != 200 {
			t.Fatalf("%s: status %d %q\n%s", host, resp.StatusCode, text, e.log.String())
		}
		if err, ok := srv.verdict(host); !ok || err != nil {
			t.Errorf("%s: the server's check of the signature: %v (reached: %v)", host, err, ok)
		}
		if h, _ := up.byID(host); !strings.Contains(h.header.Get("Authorization"), "Credential="+awsRealID+"/") {
			t.Errorf("%s: the server's Authorization header does not name the real key ID", host)
		}
	}
	// A host that the rule does not match is left as it was: the placeholder signature goes on,
	// and the server's check of it fails.
	resp, _ := awsDo(t, c, awsReq(t, "GET", "https://up.test:"+p+"/k", "other", nil, nil))
	if h, saw := up.byID("other"); saw && strings.Contains(h.header.Get("Authorization"), awsRealID) {
		t.Errorf("a host outside the wildcard was signed for (status %d)", resp.StatusCode)
	}
}
