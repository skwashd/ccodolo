package decisiond

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

func policy(t *testing.T, in netpolicy.Input) *netpolicy.Policy {
	t.Helper()
	in.Agent = "claude"
	p, err := netpolicy.Build(in)
	if err != nil {
		t.Fatal(err)
	}
	return &p
}

// start runs a server on a Unix socket, the way the proxy sidecar does, and
// returns a client for it.
func start(t *testing.T, cfg Config, tweak func(*Server)) (*Server, transformv1.TransformServiceClient) {
	t.Helper()
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if tweak != nil {
		tweak(s)
	}
	dir := shortDir(t)
	sock := filepath.Join(dir, "d.sock")
	l, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = s.Serve(l) }()
	t.Cleanup(func() { _ = l.Close() })
	// The dialer and not a unix:// target: a Windows path has a colon, which gRPC reads as
	// a port.
	conn, err := grpc.NewClient("passthrough:///decisiond",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.MaxCallSendMsgSize(1<<30), grpc.MaxCallRecvMsgSize(1<<30)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return s, transformv1.NewTransformServiceClient(conn)
}

func httpsReq(host, method, path string, body []byte) *transformv1.TransformRequestRequest {
	return &transformv1.TransformRequestRequest{
		Context: &transformv1.TransformContext{Sni: host},
		Request: &transformv1.HttpRequest{Method: method, Url: path, Host: host, Body: body},
	}
}

func call(t *testing.T, c transformv1.TransformServiceClient, in *transformv1.TransformRequestRequest) *transformv1.TransformRequestResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := c.TransformRequest(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func requireRefusal(t *testing.T, out *transformv1.TransformRequestResponse, code netpolicy.Code) {
	t.Helper()
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_REJECT {
		t.Fatalf("action %v, want REJECT", out.GetAction())
	}
	r := out.GetResponse()
	if r.GetStatusCode() != 403 {
		t.Fatalf("status %d", r.GetStatusCode())
	}
	if got := r.GetHeaders()["X-Ccodolo-Denied"].GetValues(); len(got) != 1 || got[0] != string(code) {
		t.Fatalf("X-Ccodolo-Denied is %v, want %s", got, code)
	}
	if got := r.GetHeaders()["Content-Type"].GetValues(); len(got) != 1 || got[0] != "text/plain" {
		t.Fatalf("Content-Type is %v", got)
	}
	if !strings.HasPrefix(string(r.GetBody()), "ccodolo: ") {
		t.Fatalf("body %q", r.GetBody())
	}
	if out.GetModifiedRequest() != nil {
		t.Fatal("a refusal that changes the request")
	}
}

// The decision service, over a socket, with the refusal that the task gives.
func TestRefusalOverASocket(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"allowed.example.com"}})
	_, c := start(t, Config{Policy: p, Project: "triage"}, nil)

	out := call(t, c, httpsReq("example.com", "GET", "/", nil))
	requireRefusal(t, out, netpolicy.CodeNotAllowed)
	want := "ccodolo: example.com is not allowed for this project. Do not try another route.\n" +
		"Ask the user to run: ccodolo net allow --project triage example.com\n"
	if got := string(out.GetResponse().GetBody()); got != want {
		t.Fatalf("body\n%q\nwant\n%q", got, want)
	}

	out = call(t, c, httpsReq("allowed.example.com", "GET", "/", nil))
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE || out.GetResponse() != nil || out.GetModifiedRequest() != nil {
		t.Fatalf("an allowed request got %v", out)
	}
	if out.GetAnnotations()["ccodolo.code"] != "allowed" {
		t.Fatalf("annotations %v", out.GetAnnotations())
	}

	// What iron-proxy has: headers in a map, and a Host header with a port.
	out = call(t, c, &transformv1.TransformRequestRequest{
		Context: &transformv1.TransformContext{Sni: "allowed.example.com"},
		Request: &transformv1.HttpRequest{
			Method: "GET", Url: "/x", Host: "allowed.example.com:443",
			Headers: map[string]*transformv1.HeaderValues{"Accept": {Values: []string{"*/*"}}},
		},
	})
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Fatalf("got %v", out)
	}

	// The server name that does not match is refused.
	in := httpsReq("allowed.example.com", "GET", "/", nil)
	in.Context.Sni = "example.com"
	requireRefusal(t, call(t, c, in), netpolicy.CodeHostMismatch)
}

func TestTunnelTargetIsRead(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"allowed.example.com"}})
	_, c := start(t, Config{Policy: p}, nil)
	in := httpsReq("allowed.example.com", "GET", "/", nil)
	in.Context.Tunnel = &transformv1.TunnelInfo{Target: "evil.test:443"}
	requireRefusal(t, call(t, c, in), netpolicy.CodeHostMismatch)
	in.Context.Tunnel = &transformv1.TunnelInfo{Target: "allowed.example.com:443"}
	if out := call(t, c, in); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Fatalf("got %v", out)
	}
}

func TestMissingPartsAreRefused(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "allow"})
	_, c := start(t, Config{Policy: p}, nil)
	for name, in := range map[string]*transformv1.TransformRequestRequest{
		"nothing":    {},
		"no request": {Context: &transformv1.TransformContext{Sni: "example.com"}},
		"no host":    {Request: &transformv1.HttpRequest{Method: "GET", Url: "/"}},
		"no method":  {Request: &transformv1.HttpRequest{Url: "/", Host: "example.com"}},
	} {
		out := call(t, c, in)
		if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_REJECT {
			t.Errorf("%s: got %v", name, out)
		}
	}
}

// A check that blocks, and one that panics, are refusals, and in time.
func TestBlockedAndPanickingChecksAreRefused(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "allow"})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	_, c := start(t, Config{Policy: p, Timeout: 100 * time.Millisecond}, func(s *Server) {
		s.decide = func(netpolicy.Request, *netpolicy.State) netpolicy.Decision {
			<-release
			return netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed}
		}
	})
	began := time.Now()
	out := call(t, c, httpsReq("example.com", "GET", "/", nil))
	requireRefusal(t, out, netpolicy.CodeTimeout)
	if took := time.Since(began); took > 5*time.Second {
		t.Fatalf("the refusal took %s", took)
	}

	_, c = start(t, Config{Policy: p}, func(s *Server) {
		s.decide = func(netpolicy.Request, *netpolicy.State) netpolicy.Decision { panic("boom") }
	})
	requireRefusal(t, call(t, c, httpsReq("example.com", "GET", "/", nil)), netpolicy.CodeInternal)
}

// The default limit is the one in the task, and it has room for the limit and
// for the headers that come with it.
func TestLimits(t *testing.T) {
	if MaxRequestBodyBytes != 16<<20 {
		t.Fatalf("body limit %d", MaxRequestBodyBytes)
	}
	if MaxReceiveMessageBytes <= MaxRequestBodyBytes || MaxReceiveMessageBytes <= 4<<20 {
		t.Fatalf("receive limit %d", MaxReceiveMessageBytes)
	}
	if AnswerTimeout != 20*time.Second {
		t.Fatalf("timeout %s", AnswerTimeout)
	}
	s, err := New(Config{Policy: &netpolicy.Policy{}})
	if err != nil {
		t.Fatal(err)
	}
	if s.timeout != AnswerTimeout {
		t.Fatalf("default timeout %s", s.timeout)
	}
}

// A body at the limit gets through gRPC, and is decided as one that may have
// been cut. One past the message limit is not answered, which iron-proxy turns
// into a 502.
func TestLargeBodies(t *testing.T) {
	p := policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"allowed.example.com"}})
	_, c := start(t, Config{Policy: p}, nil)

	body := make([]byte, MaxRequestBodyBytes)
	out := call(t, c, httpsReq("allowed.example.com", "POST", "/", body))
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE || out.GetAnnotations()["ccodolo.not_fully_checked"] != "true" {
		t.Fatalf("a body at the limit, to an allowed host: %v", out)
	}
	out = call(t, c, httpsReq("allowed.example.com", "POST", "/", body[:len(body)-1]))
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE || out.GetAnnotations()["ccodolo.not_fully_checked"] != "" {
		t.Fatalf("a body under the limit: %v", out)
	}

	pOpen := policy(t, netpolicy.Input{Unknown: "allow"})
	_, c2 := start(t, Config{Policy: pOpen}, nil)
	requireRefusal(t, call(t, c2, httpsReq("other.example.com", "POST", "/", body)), netpolicy.CodeBodyCut)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err := c.TransformRequest(ctx, httpsReq("allowed.example.com", "POST", "/", make([]byte, MaxReceiveMessageBytes)))
	if status.Code(err) != codes.ResourceExhausted {
		t.Fatalf("a message over the limit: %v", err)
	}
}

func TestSetPolicySwaps(t *testing.T) {
	s, c := start(t, Config{Policy: policy(t, netpolicy.Input{Unknown: "deny"}), Project: "p"}, nil)
	requireRefusal(t, call(t, c, httpsReq("example.com", "GET", "/", nil)), netpolicy.CodeNotAllowed)
	s.SetPolicy(policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"example.com"}}))
	if out := call(t, c, httpsReq("example.com", "GET", "/", nil)); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Fatalf("after the swap: %v", out)
	}
	s.SetPolicy(nil) // ignored
	if out := call(t, c, httpsReq("example.com", "GET", "/", nil)); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Fatalf("after a nil policy: %v", out)
	}
}

func TestResponsesPass(t *testing.T) {
	_, c := start(t, Config{Policy: &netpolicy.Policy{}}, nil)
	out, err := c.TransformResponse(context.Background(), &transformv1.TransformResponseRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE || out.GetModifiedResponse() != nil {
		t.Fatalf("got %v", out)
	}
}

func TestNewNeedsAPolicy(t *testing.T) {
	if _, err := New(Config{}); err == nil {
		t.Fatal("a server with no policy")
	}
}

func TestListenUnixOnlyReplacesASocket(t *testing.T) {
	dir := shortDir(t)
	sock := filepath.Join(dir, "d.sock")
	l, err := ListenUnix(sock)
	if err != nil {
		t.Fatal(err)
	}
	// Left behind by a run that did not clean up: Go removes a socket on Close,
	// so make the file stay.
	ul := l.(*net.UnixListener)
	ul.SetUnlinkOnClose(false)
	_ = l.Close()
	l, err = ListenUnix(sock)
	if err != nil {
		t.Fatalf("a stale socket: %v", err)
	}
	_ = l.Close()

	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(file); err == nil {
		t.Fatal("ListenUnix replaced a file that is not a socket")
	}
}

// The directory of the socket is closed before the socket exists, so there is no
// moment in which another user can connect.
func TestListenUnixClosesItsDirectory(t *testing.T) {
	base := shortDir(t)
	dir := filepath.Join(base, "run")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	l, err := ListenUnix(filepath.Join(dir, "d.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	// Windows has no such mode, and the service only runs in a Linux container.
	if fi, _ := os.Stat(dir); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode %v", fi.Mode().Perm())
	}
	fresh := filepath.Join(base, "new", "d.sock")
	l2, err := ListenUnix(fresh)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l2.Close() }()
	if fi, _ := os.Stat(filepath.Dir(fresh)); runtime.GOOS != "windows" && fi.Mode().Perm() != 0o700 {
		t.Fatalf("new directory mode %v", fi.Mode().Perm())
	}
}

func TestReviewCanRefuseAnAllowedRequestAndNeverAllowsARefusedOne(t *testing.T) {
	var reviewed []string
	var observed []Observation
	cfg := Config{
		Policy: policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"ok.example.com", "private.example.com"}}),
		Review: func(_ context.Context, d netpolicy.Decision) netpolicy.Decision {
			reviewed = append(reviewed, d.Host)
			if d.Host == "private.example.com" {
				return netpolicy.Decision{Code: netpolicy.CodePrivateAddress, Host: d.Host, Port: d.Port}
			}
			// A review that tries to allow is ignored for a refusal, and does nothing for an allowance.
			return netpolicy.Decision{Allow: true, Code: netpolicy.CodeAllowed}
		},
		Observe: func(o Observation) { observed = append(observed, o) },
	}
	_, c := start(t, cfg, nil)
	if out := call(t, c, httpsReq("ok.example.com", "GET", "/x?secret=1", nil)); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Errorf("ok.example.com: %v", out)
	}
	requireRefusal(t, call(t, c, httpsReq("private.example.com", "GET", "/", nil)), netpolicy.CodePrivateAddress)
	requireRefusal(t, call(t, c, httpsReq("unlisted.example.com", "GET", "/", nil)), netpolicy.CodeNotAllowed)
	if len(reviewed) != 2 {
		t.Errorf("Review ran for %v: it must run for allowed requests only", reviewed)
	}
	if len(observed) != 3 {
		t.Fatalf("observed %d decisions", len(observed))
	}
	// The clock of Windows is coarse, and a decision there can take no time that it shows.
	timed := observed[0].Duration > 0 || (runtime.GOOS == "windows" && observed[0].Duration == 0)
	if observed[1].Decision.Code != netpolicy.CodePrivateAddress || observed[0].Method != "GET" || !timed {
		t.Errorf("observations: %+v", observed)
	}
}

func TestAReviewThatHangsOrPanicsIsARefusal(t *testing.T) {
	for name, review := range map[string]func(context.Context, netpolicy.Decision) netpolicy.Decision{
		"panic": func(context.Context, netpolicy.Decision) netpolicy.Decision { panic("boom") },
		"hang": func(ctx context.Context, d netpolicy.Decision) netpolicy.Decision {
			time.Sleep(2 * time.Second)
			return d
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := Config{
				Policy:  policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"ok.example.com"}}),
				Review:  review,
				Timeout: 200 * time.Millisecond,
			}
			_, c := start(t, cfg, nil)
			out := call(t, c, httpsReq("ok.example.com", "GET", "/", nil))
			if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_REJECT {
				t.Fatalf("a failing review allowed the request: %v", out)
			}
		})
	}
}

// The budget is made by the server when the config has none, it is the same one
// after a swap of the policy, and the probe for open connections does not take
// from it.
func TestBudgetSurvivesASwapAndAProbeTakesNothing(t *testing.T) {
	b := netpolicy.NewBudget(netpolicy.BudgetLimits{Domain: 50, Total: 1000}, time.Time{})
	s, c := start(t, Config{Policy: policy(t, netpolicy.Input{Unknown: "allow"}), Project: "p", Budget: b}, nil)
	if s.Budget() != b {
		t.Fatal("the server does not use the budget it was given")
	}
	if out := call(t, c, httpsReq("other.test", "POST", "/", make([]byte, 40))); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Fatalf("a request that fits: %v", out)
	}
	for range 5 {
		if !s.Allows("other.test", 443) {
			t.Fatal("the probe was refused")
		}
	}
	if got := b.Snapshot().Total; got != 41 {
		t.Fatalf("the budget holds %d bytes, want 41: a probe took from it", got)
	}
	s.SetPolicy(policy(t, netpolicy.Input{Unknown: "allow", Deny: []string{"zzz.example.com"}}))
	requireRefusal(t, call(t, c, httpsReq("other.test", "POST", "/", make([]byte, 40))), netpolicy.CodeBudget)

	n, err := New(Config{Policy: policy(t, netpolicy.Input{Unknown: "deny"})})
	if err != nil || n.Budget() == nil {
		t.Fatalf("a server with no budget in its config has none: %v", err)
	}
}

// scoreAsker answers each question with a score, after a delay, and counts them.
type scoreAsker struct {
	score float64
	fail  bool
	wait  time.Duration
	asked int
	last  *netpolicy.Ask
}

func (a *scoreAsker) Ask(ctx context.Context, q *netpolicy.Ask) netpolicy.Verdict {
	a.asked++
	a.last = q
	select {
	case <-time.After(a.wait):
	case <-ctx.Done():
		return netpolicy.Verdict{Failed: true}
	}
	return netpolicy.Verdict{Asked: true, Failed: a.fail, Score: a.score, MAC: "0011223344556677"}
}

func judgePolicy(t *testing.T) *netpolicy.Policy {
	return policy(t, netpolicy.Input{Unknown: "judge", Focus: "Triage.", JudgeURL: "http://judge.test:8000", Allow: []string{"example.com"}})
}

// The service resolves a question with the judge it was given, applies the
// threshold, and sends the refusal of a judge that said no with a reason that
// says so. An earlier refusal never reaches the judge, and Review still runs on
// an allowance of the judge.
func TestJudgeInTheService(t *testing.T) {
	a := &scoreAsker{score: 0.95}
	var observed []Observation
	var reviewed int
	_, c := start(t, Config{
		Policy: judgePolicy(t), Judge: a,
		Review:  func(_ context.Context, d netpolicy.Decision) netpolicy.Decision { reviewed++; return d },
		Observe: func(o Observation) { observed = append(observed, o) },
	}, nil)
	out := call(t, c, httpsReq("other.test", "GET", "/a?b=c", nil))
	if out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE || out.Annotations["ccodolo.code"] != "judge_allowed" {
		t.Fatalf("got %v %v", out.GetAction(), out.Annotations)
	}
	if a.asked != 1 || a.last.URL != "https://other.test/a?b=c" || reviewed != 1 {
		t.Errorf("asked %d, url %q, reviewed %d", a.asked, a.last.URL, reviewed)
	}
	if o := observed[0]; o.Decision.Judge == nil || !o.Decision.Judge.Asked || o.Decision.Judge.Score != 0.95 || !o.Decision.Judge.HasQuery || o.Decision.Judge.HasBody {
		t.Errorf("observation = %+v", o.Decision.Judge)
	}
	// A host in allow is not asked about.
	call(t, c, httpsReq("example.com", "GET", "/", nil))
	if a.asked != 1 {
		t.Errorf("the judge was asked about a host in allow")
	}
	// An earlier refusal (an address) is not asked about.
	requireRefusal(t, call(t, c, httpsReq("10.0.0.1", "GET", "/", nil)), netpolicy.CodeIPAddress)
	if a.asked != 1 {
		t.Errorf("the judge was asked about an address")
	}
	// A body over what is shown is refused without asking.
	requireRefusal(t, call(t, c, httpsReq("other.test", "POST", "/", make([]byte, netpolicy.JudgeBodyShown+1))), netpolicy.CodeJudgeTooLong)
	if a.asked != 1 {
		t.Errorf("the judge was asked about a long body")
	}
	// A review that refuses an allowance of the judge wins.
	a2 := &scoreAsker{score: 1}
	_, c2 := start(t, Config{Policy: judgePolicy(t), Judge: a2,
		Review: func(_ context.Context, d netpolicy.Decision) netpolicy.Decision {
			return netpolicy.Decision{Code: netpolicy.CodePrivateAddress, Host: d.Host}
		}}, nil)
	requireRefusal(t, call(t, c2, httpsReq("other.test", "GET", "/", nil)), netpolicy.CodePrivateAddress)
}

func TestJudgeRefusalsInTheService(t *testing.T) {
	for name, tc := range map[string]struct {
		judge netpolicy.Asker
		code  netpolicy.Code
		want  string
	}{
		"a low score":  {&scoreAsker{score: 0.2}, netpolicy.CodeJudgeRefused, "the judge of this project looked at that request"},
		"a failure":    {&scoreAsker{fail: true}, netpolicy.CodeJudgeFailed, "did not answer"},
		"no judge":     {nil, netpolicy.CodeJudgeUnavailable, "the judge was not asked"},
		"just under":   {&scoreAsker{score: 0.8999}, netpolicy.CodeJudgeRefused, "refused it"},
		"out of range": {&scoreAsker{score: 2}, netpolicy.CodeJudgeFailed, "did not answer"},
	} {
		t.Run(name, func(t *testing.T) {
			_, c := start(t, Config{Policy: judgePolicy(t), Judge: tc.judge, Project: "triage"}, nil)
			out := call(t, c, httpsReq("other.test", "GET", "/", nil))
			requireRefusal(t, out, tc.code)
			body := string(out.GetResponse().GetBody())
			if !strings.Contains(body, tc.want) || !strings.Contains(body, "ccodolo net allow --project triage other.test") {
				t.Errorf("body = %q", body)
			}
		})
	}
	// Exactly the threshold is an allowance.
	_, c := start(t, Config{Policy: judgePolicy(t), Judge: &scoreAsker{score: 0.9}}, nil)
	if out := call(t, c, httpsReq("other.test", "GET", "/", nil)); out.GetAction() != transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE {
		t.Errorf("exactly the threshold was refused")
	}
}

// A judge that never answers is cut off by the answer limit, and a request that
// waits for it is refused with the timeout code.
func TestJudgeThatNeverAnswers(t *testing.T) {
	a := &scoreAsker{score: 1, wait: time.Minute}
	_, c := start(t, Config{Policy: judgePolicy(t), Judge: a, Timeout: 100 * time.Millisecond}, nil)
	start := time.Now()
	requireRefusal(t, call(t, c, httpsReq("other.test", "GET", "/", nil)), netpolicy.CodeTimeout)
	if time.Since(start) > 3*time.Second {
		t.Errorf("took %s", time.Since(start))
	}
}

// The probe of Allows never asks the judge: it is not the agent's request.
func TestAllowsNeverAsksTheJudge(t *testing.T) {
	a := &scoreAsker{score: 1}
	s, _ := start(t, Config{Policy: judgePolicy(t), Judge: a}, nil)
	if s.Allows("other.test", 443) {
		t.Error("an unknown host is allowed by the probe")
	}
	if !s.Allows("example.com", 443) {
		t.Error("a host in allow is not")
	}
	if a.asked != 0 {
		t.Errorf("the probe asked the judge %d times", a.asked)
	}
}

// shortDir is a directory with a short path. A Unix socket path is limited to
// about 100 bytes, and t.TempDir on macOS is longer than that with the name of
// the test in it.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ccd")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if r, err := filepath.EvalSymlinks(d); err == nil {
		d = r
	}
	return d
}
