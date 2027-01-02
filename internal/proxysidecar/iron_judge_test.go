package proxysidecar

// unknown = "judge" through the real, pinned iron-proxy (CCODOLO_TEST_IRON_PROXY,
// which scripts/verify.sh proxy sets), with a fake judge on loopback in the shape
// of Strands Decider. It shows the whole path: an unknown host is asked about
// once, allowed at the threshold and refused below it, with a refusal that says
// what happened; a second identical request is answered from memory; a reload
// drops the memory; and the judge's key goes to the judge and nowhere else.

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/logline"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// ruleScore is the fake judge's rule, from the URL line of the question.
func ruleScore(state string) float64 {
	switch {
	case strings.Contains(state, "url: https://other.test") && strings.Contains(state, "/exact"):
		return 0.9
	case strings.Contains(state, "/fine"):
		return 0.97
	}
	return 0.1
}

// publicOther makes the guard of private addresses see other.test as a public address, while
// iron-proxy's own resolver still leads it to the test server on loopback, which up.test in
// allow carves out for it. A name that leads to loopback is refused by the guard, as it must
// be, so without this no unknown host could ever reach the server in a test.
func publicOther(o *Options) {
	base := o.Lookup
	o.Lookup = func(ctx context.Context, host string) ([]netipAddr, error) {
		if host == "other.test" {
			return []netipAddr{netip.MustParseAddr("203.0.113.5")}, nil
		}
		return base(ctx, host)
	}
}

func judgeSidecar(t *testing.T, j *fakeJudge, key string) (*sidecar, *upstream, string) {
	t.Helper()
	var up *upstream
	s := startSidecarWithUpstream(t, &up, func(port int) sidecarOpts {
		return sidecarOpts{unknown: "judge", judge: j, judgeKey: key, allow: []string{"up.test:" + strconv.Itoa(port)}, opts: publicOther}
	}, nil)
	s.mustLoad()
	s.holdLifeline("")
	return s, up, strconv.Itoa(up.port)
}

func TestSidecar_JudgeAllowsAtTheThresholdAndRefusesBelow(t *testing.T) {
	j := newFakeJudge(t, ruleScore)
	s, up, p := judgeSidecar(t, j, "")
	c := s.client("https", false)
	url := func(path string) string { return "https://other.test" + path }
	status := func(path string) (int, string, string) {
		t.Helper()
		resp, body, err := get(t, c, url(path), "b")
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader), body
	}
	// The launch asked one test question.
	if n := j.calls.Load(); n != 1 {
		t.Fatalf("%d questions at launch, want the one test question", n)
	}
	if st, code, _ := status("/fine?x=1"); st == 403 || code != "" {
		t.Fatalf("a good request: %d %q", st, code)
	}
	if j.calls.Load() != 2 {
		t.Fatalf("calls = %d", j.calls.Load())
	}
	// Exactly the threshold is an allowance.
	if st, _, _ := status("/exact"); st == 403 {
		t.Fatalf("exactly the threshold: %d", st)
	}
	// Under it is a refusal that says the judge refused, and what to do.
	st, code, body := status("/other")
	if st != 403 || code != "judge_refused" {
		t.Fatalf("a bad request: %d %q", st, code)
	}
	for _, want := range []string{"the judge of this project looked at that request", "ccodolo net allow --project triage other.test"} {
		if !strings.Contains(body, want) {
			t.Errorf("the refusal %q lacks %q", body, want)
		}
	}
	if strings.Contains(body, "/other") {
		t.Error("the refusal repeats the request")
	}
	hits := up.count()
	if st, _, _ := status("/other"); st != 403 || up.count() != hits {
		t.Fatal("a refused request reached the server")
	}

	// The question is the focus first, then the marked request.
	qs := j.questions()
	if len(qs) < 3 {
		t.Fatalf("%d questions", len(qs))
	}
	q := qs[1]
	if !strings.HasPrefix(q, "Focus of this session, written by the user: Triage and refine tickets.\n") ||
		!strings.Contains(q, "\nmethod: GET\nurl: https://other.test/fine?x=1\n") || !strings.Contains(q, "\nbody: none\n") {
		t.Errorf("the question is %q", q)
	}

	// A second identical request is answered from memory, and so is the refusal.
	calls := j.calls.Load()
	status("/fine?x=1")
	status("/other")
	status("/exact")
	if j.calls.Load() != calls {
		t.Errorf("identical requests asked the judge %d more times", j.calls.Load()-calls)
	}
	// A longer path, or another query, is another question.
	status("/fine?x=2")
	status("/fine/more")
	if j.calls.Load() != calls+2 {
		t.Errorf("two new URLs asked the judge %d times", j.calls.Load()-calls)
	}

	// A reload drops the memory, whatever it changed.
	calls = j.calls.Load()
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", allow: []string{"up.test:" + p}, deny: []string{"zzz.example.com"}})); err != nil {
		t.Fatal(err)
	}
	status("/fine?x=1")
	if j.calls.Load() != calls+1 {
		t.Errorf("after a reload the same request was answered from memory")
	}

	// The log has the judge's part as numbers, flags and a hash: no URL.
	s.p.log.Close()
	var saw int
	var macs = map[string]bool{}
	for _, raw := range strings.Split(s.log.String(), "\n") {
		if strings.Contains(raw, "/fine") || strings.Contains(raw, "x=1") || strings.Contains(raw, "/other") {
			t.Errorf("the log holds request text: %s", raw)
		}
		l, ok := logline.Parse([]byte(raw))
		if !ok || l.Kind != logline.KindDecision || l.URLMAC == "" {
			continue
		}
		saw++
		macs[l.URLMAC] = true
		if l.Code == "judge_allowed" && (l.JudgeScore < 0.9 || l.Rule != "judge") {
			t.Errorf("a judged line: %+v", l)
		}
	}
	if saw < 5 || len(macs) < 4 {
		t.Errorf("%d judged lines with %d different hashes", saw, len(macs))
	}
}

func TestSidecar_JudgeSeesNoRealCredentialAndTheKeyGoesOnlyToIt(t *testing.T) {
	const key = "judge-key-0123456789abcdef"
	j := newFakeJudge(t, ruleScore)
	s, _, _ := judgeSidecar(t, j, key)
	c := s.client("https", false)
	resp, body, err := get(t, c, "https://other.test/fine", "b")
	if err != nil || resp.StatusCode == 403 {
		t.Fatalf("%v %v %s", resp, err, body)
	}
	if got := j.auths(); len(got) < 2 || got[0] != "Bearer "+key || got[1] != "Bearer "+key {
		t.Errorf("authorization headers: %q", got)
	}
	for _, q := range j.questions() {
		if strings.Contains(q, key) {
			t.Error("the judge's key is in a question")
		}
	}
	s.p.log.Close()
	if strings.Contains(s.log.String(), key) {
		t.Error("the judge's key is in the log")
	}
}

// A request with a body is asked each time and never remembered. A body over what
// the judge is shown is refused without asking.
func TestSidecar_JudgeBodies(t *testing.T) {
	j := newFakeJudge(t, ruleScore)
	s, _, _ := judgeSidecar(t, j, "")
	c := s.client("https", false)
	post := func(path string, body []byte) (int, string) {
		t.Helper()
		resp, err := c.Post("https://other.test"+path, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader)
	}
	calls := j.calls.Load()
	for range 2 {
		if st, _ := post("/fine", []byte(`{"a":1}`)); st == 403 {
			t.Fatalf("status %d", st)
		}
	}
	if j.calls.Load() != calls+2 {
		t.Errorf("a request with a body was answered from memory")
	}
	q := j.questions()[len(j.questions())-1]
	if !strings.Contains(q, "body (7 bytes, all shown): {\"a\":1}\n") {
		t.Errorf("question = %q", q)
	}
	st, code := post("/fine", bytes.Repeat([]byte("x"), netpolicy.JudgeBodyShown+1))
	if st != 403 || code != "judge_too_long" || j.calls.Load() != calls+2 {
		t.Errorf("a body over what is shown: %d %q, and %d questions", st, code, j.calls.Load()-calls-2)
	}
}

// A judge that is down gives refusals, and the breaker stops the questions.
func TestSidecar_JudgeDownIsRefusedAndStopsBeingAsked(t *testing.T) {
	j := newFakeJudge(t, ruleScore)
	s, _, _ := judgeSidecar(t, j, "")
	c := s.client("https", false)
	j.fail.Store(500)
	var codes []string
	for i := range 8 {
		_, code, _ := func() (int, string, string) {
			resp, body, err := get(t, c, "https://other.test/fine"+strconv.Itoa(i), "b")
			if err != nil {
				t.Fatal(err)
			}
			return resp.StatusCode, resp.Header.Get(netpolicy.DeniedHeader), body
		}()
		codes = append(codes, code)
	}
	for _, code := range codes {
		if code != "judge_failed" {
			t.Fatalf("codes = %v", codes)
		}
	}
	// One test question at launch, five failures, and then no more.
	if n := j.calls.Load(); n != 6 {
		t.Errorf("the judge was asked %d times, want 1 + 5", n)
	}
}

// A launch whose judge gives no useful answer stops, and says which judge and why. The
// key is not in what it says.
func TestSidecar_LoadStopsForABadJudge(t *testing.T) {
	const key = "judge-key-0123456789abcdef"
	j := newFakeJudge(t, ruleScore)
	j.fail.Store(503)
	s := startSidecar(t, sidecarOpts{unknown: "judge", judge: j, judgeKey: key})
	if s.loadEr == nil {
		t.Fatal("the load went on with a judge that does not answer")
	}
	msg := s.loadEr.Error()
	if !strings.Contains(msg, j.srv.URL) || !strings.Contains(msg, "status 503") || strings.Contains(msg, key) {
		t.Errorf("the message is %q", msg)
	}
	if strings.Contains(s.log.String(), key) {
		t.Error("the key is in the log")
	}
}

// With unknown = "deny" or "allow" nothing about the judge is started, even when the
// config has a [network.judge] table.
func TestSidecar_NoJudgeWithoutUnknownJudge(t *testing.T) {
	j := newFakeJudge(t, ruleScore)
	for _, unknown := range []string{"deny", "allow"} {
		s := startSidecar(t, sidecarOpts{unknown: unknown, judgeURL: j.srv.URL, focus: "x", judgeKey: "k-0123456789"})
		s.mustLoad()
		if s.p.judge != nil {
			t.Errorf("%s: a judge was made", unknown)
		}
	}
	if j.calls.Load() != 0 {
		t.Errorf("the judge was asked %d times", j.calls.Load())
	}
}

// A reload cannot change the judge: the client and its key were made at load.
func TestSidecar_ReloadCannotChangeTheJudge(t *testing.T) {
	j := newFakeJudge(t, ruleScore)
	s, _, p := judgeSidecar(t, j, "")
	other := newFakeJudge(t, ruleScore)
	pol := newPolicy(t, sidecarOpts{unknown: "judge", judgeURL: other.srv.URL, focus: "x", allow: []string{"up.test:" + p}})
	if _, err := s.reload(pol); err == nil || !strings.Contains(err.Error(), "the judge's URL needs a new session") {
		t.Fatalf("err = %v", err)
	}
	if got := s.p.srv.Policy().Judge.URL; got != j.srv.URL {
		t.Errorf("the judge changed to %s", got)
	}
	// A threshold or focus change is fine.
	pol = newPolicy(t, sidecarOpts{unknown: "judge", judgeURL: j.srv.URL, focus: "Something else.", threshold: 0.5, allow: []string{"up.test:" + p}})
	if _, err := s.reload(pol); err != nil {
		t.Fatal(err)
	}
	if got := s.p.srv.Policy().Judge.Threshold; got != 0.5 {
		t.Errorf("threshold = %v", got)
	}
	_ = http.StatusOK
}

// The test question at launch has to fit inside the exchange of the control socket, with room for
// the rest of the load: ctlsock.IOTimeout is 10 seconds for the whole of it, and the question gets half.
func TestJudgeProbeFitsInsideTheControlSocket(t *testing.T) {
	if DefaultProbeWait*2 > ctlsock.IOTimeout {
		t.Errorf("the test question may take %s, and the whole exchange %s: no room is left for the rest of the load", DefaultProbeWait, ctlsock.IOTimeout)
	}
	if DefaultProbeWait < 2*time.Second {
		t.Errorf("%s is too short for a judge that has to load a model", DefaultProbeWait)
	}
}

// A judge that answers just inside the limit launches, and one that answers just outside it gives
// the judge's own message through the real control socket, with the address and no key.
func TestSidecar_JudgeProbeLimit(t *testing.T) {
	const key = "judge-key-0123456789abcdef"
	const limit = 600 * time.Millisecond
	withLimit := func(o *Options) { o.JudgeProbeWait = limit }
	t.Run("just inside", func(t *testing.T) {
		j := newFakeJudge(t, ruleScore)
		j.delay.Store(int64(limit - 250*time.Millisecond))
		s := startSidecar(t, sidecarOpts{unknown: "judge", judge: j, judgeKey: key, opts: withLimit})
		s.mustLoad()
	})
	t.Run("just outside", func(t *testing.T) {
		j := newFakeJudge(t, ruleScore)
		j.delay.Store(int64(limit + 400*time.Millisecond))
		start := time.Now()
		s := startSidecar(t, sidecarOpts{unknown: "judge", judge: j, judgeKey: key, opts: withLimit})
		if s.loadEr == nil {
			t.Fatal("the load went on with a judge that did not answer in time")
		}
		msg := s.loadEr.Error()
		if !strings.Contains(msg, j.srv.URL) || !strings.Contains(msg, "did not answer in time") || strings.Contains(msg, key) || strings.Contains(msg, "i/o timeout") {
			t.Errorf("the message is %q", msg)
		}
		if time.Since(start) > 5*time.Second {
			t.Errorf("the load took %s", time.Since(start))
		}
	})
}

// A session that was started with --focus reports its focus in status, so that a reload
// can be built with it. A reload without the marker ends the report.
func TestSidecar_StatusReportsTheFocus(t *testing.T) {
	s := startSidecar(t, sidecarOpts{unknown: "judge", focus: "Research a new feature.", fromFlag: true})
	if st := s.status(t); st.SessionFocus != "Research a new feature." {
		t.Errorf("status after the load: focus %q", st.SessionFocus)
	}
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", focus: "Research a new feature.", fromFlag: true, allow: []string{"docs.example.com"}})); err != nil {
		t.Fatal(err)
	}
	if st := s.status(t); st.SessionFocus != "Research a new feature." {
		t.Errorf("status after a reload with the focus: focus %q", st.SessionFocus)
	}
	if _, err := s.reload(s.policy(sidecarOpts{unknown: "judge", focus: "From the file."})); err != nil {
		t.Fatal(err)
	}
	if st := s.status(t); st.SessionFocus != "" {
		t.Errorf("status after a reload from the file: focus %q", st.SessionFocus)
	}
}
