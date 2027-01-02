package judge

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// clock is a clock that a test moves by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)} }

// fake is a judge. reply decides each call.
type fake struct {
	calls atomic.Int64
	last  atomic.Value // request
	auth  atomic.Value // string
	reply func(n int64, w http.ResponseWriter, r *http.Request)
	srv   *httptest.Server
}

func newFake(t *testing.T, reply func(n int64, w http.ResponseWriter, r *http.Request)) *fake {
	f := &fake{reply: reply}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := f.calls.Add(1)
		f.auth.Store(r.Header.Get("Authorization"))
		body, _ := io.ReadAll(r.Body)
		var req request
		_ = json.Unmarshal(body, &req)
		f.last.Store(req)
		if r.URL.Path != Path || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		f.reply(n, w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func score(s string) func(int64, http.ResponseWriter, *http.Request) {
	return func(_ int64, w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"model":"m","answers":{"allow":{"type":"noul","noul":`+s+`}},"usage":{"input_tokens":1,"output_tokens":1},"latency_ms":3.1}`)
	}
}

func ask(url string) *netpolicy.Ask {
	return &netpolicy.Ask{Purpose: "Triage.", Method: "GET", URL: url, Threshold: 0.9}
}

func client(t *testing.T, f *fake, cfg Config) *Client {
	t.Helper()
	cfg.URL = f.srv.URL
	c, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The cases of the task: yes, no, exactly the threshold, slow, broken JSON, a
// number out of range, a refusal to connect. Through Resolve, so the threshold
// is the real one.
func TestFakeJudgeCases(t *testing.T) {
	for name, tc := range map[string]struct {
		reply func(int64, http.ResponseWriter, *http.Request)
		allow bool
		code  netpolicy.Code
	}{
		"yes":                   {score("0.97"), true, netpolicy.CodeJudgeAllowed},
		"no":                    {score("0.12"), false, netpolicy.CodeJudgeRefused},
		"exactly the threshold": {score("0.9"), true, netpolicy.CodeJudgeAllowed},
		"just under":            {score("0.8999"), false, netpolicy.CodeJudgeRefused},
		"slow": {func(_ int64, w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(2 * time.Second):
			case <-r.Context().Done():
			}
			score("0.99")(0, w, r)
		}, false, netpolicy.CodeJudgeFailed},
		"broken JSON": {func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"answers":{"allow":`)
		}, false, netpolicy.CodeJudgeFailed},
		"not JSON": {func(_ int64, w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `yes`) }, false, netpolicy.CodeJudgeFailed},
		"above 1":  {score("1.5"), false, netpolicy.CodeJudgeFailed},
		"below 0":  {score("-0.5"), false, netpolicy.CodeJudgeFailed},
		"a string": {score(`"0.99"`), false, netpolicy.CodeJudgeFailed},
		"null":     {score("null"), false, netpolicy.CodeJudgeFailed},
		"no number": {func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"answers":{"allow":{"type":"noul"}}}`)
		}, false, netpolicy.CodeJudgeFailed},
		"the wrong type": {func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"answers":{"allow":{"type":"choice","noul":0.99}}}`)
		}, false, netpolicy.CodeJudgeFailed},
		"the wrong name": {func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"answers":{"other":{"type":"noul","noul":0.99}}}`)
		}, false, netpolicy.CodeJudgeFailed},
		"status 500": {func(_ int64, w http.ResponseWriter, r *http.Request) { w.WriteHeader(500); score("0.99")(0, w, r) }, false, netpolicy.CodeJudgeFailed},
		"status 204": {func(_ int64, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }, false, netpolicy.CodeJudgeFailed},
		"a redirect to a judge that says yes": {func(_ int64, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
		}, false, netpolicy.CodeJudgeFailed},
		"an answer that is too long": {func(_ int64, w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"answers":{"allow":{"type":"noul","noul":0.99}},"pad":"`+strings.Repeat("x", 70<<10)+`"}`)
		}, false, netpolicy.CodeJudgeFailed},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, tc.reply)
			c := client(t, f, Config{Timeout: 150 * time.Millisecond})
			a := ask("https://example.com/a")
			d := netpolicy.Resolve(context.Background(), netpolicy.Decision{Ask: a, Host: "example.com", Port: 443}, c)
			if d.Allow != tc.allow || d.Code != tc.code {
				t.Errorf("got allow %v code %s, want %v %s", d.Allow, d.Code, tc.allow, tc.code)
			}
			if d.Judge == nil || !d.Judge.Asked || d.Judge.MAC == "" {
				t.Errorf("info = %+v", d.Judge)
			}
		})
	}
	t.Run("a refused connection", func(t *testing.T) {
		f := newFake(t, score("1"))
		c := client(t, f, Config{})
		f.srv.Close()
		d := netpolicy.Resolve(context.Background(), netpolicy.Decision{Ask: ask("https://example.com/")}, c)
		if d.Allow || d.Code != netpolicy.CodeJudgeFailed {
			t.Errorf("got %+v", d)
		}
	})
}

func TestWhatIsSent(t *testing.T) {
	f := newFake(t, score("0.95"))
	c := client(t, f, Config{Key: []byte("sekret-judge-key")})
	a := ask("https://example.com/a?b=c")
	if v := c.Ask(context.Background(), a); v.Failed || v.Score != 0.95 {
		t.Fatalf("verdict %+v", v)
	}
	req := f.last.Load().(request)
	q, ok := req.Questions["allow"]
	if len(req.Questions) != 1 || !ok || q.Type != "noul" || q.Instructions != netpolicy.JudgeQuestion {
		t.Errorf("questions = %+v", req.Questions)
	}
	if !strings.HasPrefix(req.State, "Purpose of this session, written by the user: Triage.\n") || !strings.Contains(req.State, "url: https://example.com/a?b=c\n") {
		t.Errorf("state = %q", req.State)
	}
	if f.auth.Load().(string) != "Bearer sekret-judge-key" {
		t.Error("the key was not sent")
	}
	// With no key, no header.
	f2 := newFake(t, score("0.95"))
	c2 := client(t, f2, Config{})
	c2.Ask(context.Background(), a)
	if f2.auth.Load().(string) != "" {
		t.Error("an Authorization header with no key")
	}
}

// The key is in no error, whatever the judge does, and in no verdict.
func TestKeyIsNeverInAnError(t *testing.T) {
	const key = "sekret-judge-key-1234567890"
	for name, reply := range map[string]func(int64, http.ResponseWriter, *http.Request){
		"echo the headers": func(_ int64, w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(500)
			_, _ = io.WriteString(w, r.Header.Get("Authorization"))
		},
		"junk": func(_ int64, w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, r.Header.Get("Authorization"))
		},
	} {
		f := newFake(t, reply)
		c := client(t, f, Config{Key: []byte(key)})
		err := c.Probe(context.Background())
		if err == nil || strings.Contains(err.Error(), key) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	f := newFake(t, score("1"))
	c := client(t, f, Config{Key: []byte(key)})
	f.srv.Close()
	if err := c.Probe(context.Background()); err == nil || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), "Post") {
		t.Errorf("err = %v", err)
	}
}

func TestMemory(t *testing.T) {
	clk := newClock()
	f := newFake(t, score("0.95"))
	c := client(t, f, Config{Now: clk.now, MACKey: []byte("k")})
	a := ask("https://example.com/a?b=c")
	ctx := context.Background()
	if v := c.Ask(ctx, a); !v.Asked || v.Failed {
		t.Fatalf("first: %+v", v)
	}
	// The same request again: from memory.
	if v := c.Ask(ctx, a); v.Asked || v.Failed || v.Score != 0.95 {
		t.Errorf("second: %+v", v)
	}
	if f.calls.Load() != 1 {
		t.Errorf("calls = %d", f.calls.Load())
	}
	// A different method, URL (a longer path, a query, another host), purpose or header is a new question.
	for name, mut := range map[string]func(*netpolicy.Ask){
		"method":   func(a *netpolicy.Ask) { a.Method = "HEAD" },
		"path":     func(a *netpolicy.Ask) { a.URL = "https://example.com/a/b?b=c" },
		"query":    func(a *netpolicy.Ask) { a.URL = "https://example.com/a?b=d" },
		"host":     func(a *netpolicy.Ask) { a.URL = "https://www.example.com/a?b=c" },
		"purpose":  func(a *netpolicy.Ask) { a.Purpose = "Something else." },
		"a header": func(a *netpolicy.Ask) { a.Headers = []netpolicy.JudgeHeader{{Name: "x-a", Value: "b"}} },
	} {
		before := f.calls.Load()
		b := *a
		mut(&b)
		if v := c.Ask(ctx, &b); !v.Asked {
			t.Errorf("%s: answered from memory", name)
		}
		if f.calls.Load() != before+1 {
			t.Errorf("%s: calls did not grow", name)
		}
	}
	// A request with a body is never remembered nor answered from memory.
	body := *a
	body.HasBody, body.Body = true, []byte("x")
	before := f.calls.Load()
	c.Ask(ctx, &body)
	c.Ask(ctx, &body)
	if f.calls.Load() != before+2 {
		t.Errorf("a body was answered from memory")
	}
	// Ten minutes.
	clk.add(DefaultMemoryTTL - time.Second)
	if v := c.Ask(ctx, a); v.Asked {
		t.Error("forgotten before ten minutes")
	}
	clk.add(2 * time.Second)
	if v := c.Ask(ctx, a); !v.Asked {
		t.Error("remembered after ten minutes")
	}
	// A reload drops it.
	c.Ask(ctx, a)
	if c.Remembered() == 0 {
		t.Fatal("nothing remembered")
	}
	c.Reset()
	if c.Remembered() != 0 {
		t.Error("Reset did not drop the memory")
	}
	if v := c.Ask(ctx, a); !v.Asked {
		t.Error("answered from memory after a reset")
	}
}

func TestMemoryRemembersRefusalsButNotFailures(t *testing.T) {
	f := newFake(t, score("0.1"))
	c := client(t, f, Config{})
	a := ask("https://example.com/low")
	c.Ask(context.Background(), a)
	if v := c.Ask(context.Background(), a); v.Asked || v.Failed || v.Score != 0.1 {
		t.Errorf("a low score was not remembered: %+v", v)
	}
	f2 := newFake(t, func(_ int64, w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) })
	c2 := client(t, f2, Config{})
	c2.Ask(context.Background(), a)
	c2.Ask(context.Background(), a)
	if f2.calls.Load() != 2 || c2.Remembered() != 0 {
		t.Errorf("a failure was remembered: calls %d, remembered %d", f2.calls.Load(), c2.Remembered())
	}
}

func TestMemoryIsBoundedAndHoldsNoURL(t *testing.T) {
	clk := newClock()
	f := newFake(t, score("0.95"))
	c := client(t, f, Config{Now: clk.now, MemoryMax: 3})
	for i := range 5 {
		clk.add(time.Second)
		c.Ask(context.Background(), ask("https://example.com/"+string(rune('a'+i))))
	}
	if c.Remembered() != 3 {
		t.Errorf("remembered %d, want 3", c.Remembered())
	}
	// The oldest went, the newest stayed.
	before := f.calls.Load()
	c.Ask(context.Background(), ask("https://example.com/e"))
	c.Ask(context.Background(), ask("https://example.com/c"))
	if f.calls.Load() != before {
		t.Error("a recent entry was evicted")
	}
	c.Ask(context.Background(), ask("https://example.com/a"))
	if f.calls.Load() != before+1 {
		t.Error("the oldest entry was kept")
	}
	// The table is keyed by a hash: no key is the URL.
	c.mu.Lock()
	defer c.mu.Unlock()
	for k := range c.memory {
		if strings.Contains(string(k[:]), "example") {
			t.Error("a URL in the memory")
		}
	}
}

func TestBreaker(t *testing.T) {
	clk := newClock()
	var healthy atomic.Bool
	f := newFake(t, func(n int64, w http.ResponseWriter, r *http.Request) {
		if healthy.Load() {
			score("0.1")(n, w, r)
			return
		}
		w.WriteHeader(500)
	})
	c := client(t, f, Config{Now: clk.now})
	ctx := context.Background()
	u := func(i int) *netpolicy.Ask { return ask("https://example.com/" + string(rune('a'+i))) }
	for i := range 5 {
		if v := c.Ask(ctx, u(i)); !v.Failed || !v.Asked {
			t.Fatalf("failure %d: %+v", i, v)
		}
	}
	if f.calls.Load() != 5 {
		t.Fatalf("calls = %d", f.calls.Load())
	}
	// Open: refused for 30 seconds without asking.
	if v := c.Ask(ctx, u(6)); !v.Failed || v.Asked {
		t.Errorf("open: %+v", v)
	}
	clk.add(29 * time.Second)
	if v := c.Ask(ctx, u(6)); !v.Failed || v.Asked {
		t.Errorf("open at 29 s: %+v", v)
	}
	if f.calls.Load() != 5 {
		t.Errorf("the judge was asked while the breaker was open: %d", f.calls.Load())
	}
	// A low score is not a failure.
	clk.add(2 * time.Second)
	healthy.Store(true)
	if v := c.Ask(ctx, u(7)); v.Failed || !v.Asked {
		t.Errorf("closed: %+v", v)
	}
	// And the streak starts again: four failures do not open it.
	healthy.Store(false)
	for i := range 4 {
		c.Ask(ctx, u(10+i))
	}
	before := f.calls.Load()
	if v := c.Ask(ctx, u(15)); !v.Asked {
		t.Errorf("four failures opened the breaker: %+v", v)
	}
	if f.calls.Load() != before+1 {
		t.Error("not asked")
	}
}

func TestBreakerNeedsFailuresInARow(t *testing.T) {
	var n atomic.Int64
	f := newFake(t, func(k int64, w http.ResponseWriter, r *http.Request) {
		if n.Add(1)%3 == 0 {
			score("0.1")(k, w, r)
			return
		}
		w.WriteHeader(500)
	})
	c := client(t, f, Config{})
	for i := range 30 {
		if v := c.Ask(context.Background(), ask("https://example.com/"+string(rune('A'+i%26))+string(rune('a'+i/26)))); !v.Asked {
			t.Fatalf("question %d was not asked: failures were not in a row", i)
		}
	}
}

// Four at once, the rest wait, and the wait ends with the context.
func TestConcurrency(t *testing.T) {
	var running, peak atomic.Int64
	release := make(chan struct{})
	f := newFake(t, func(n int64, w http.ResponseWriter, r *http.Request) {
		cur := running.Add(1)
		for {
			p := peak.Load()
			if cur <= p || peak.CompareAndSwap(p, cur) {
				break
			}
		}
		<-release
		running.Add(-1)
		score("0.95")(n, w, r)
	})
	c := client(t, f, Config{Timeout: 5 * time.Second})
	var wg sync.WaitGroup
	results := make(chan netpolicy.Verdict, 10)
	for i := range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- c.Ask(context.Background(), ask("https://example.com/"+string(rune('a'+i))))
		}()
	}
	deadline := time.Now().Add(3 * time.Second)
	for running.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if running.Load() != 4 {
		t.Errorf("running = %d, want 4", running.Load())
	}
	close(release)
	wg.Wait()
	close(results)
	if peak.Load() != 4 {
		t.Errorf("peak = %d, want 4", peak.Load())
	}
	for v := range results {
		if v.Failed {
			t.Errorf("a question failed: %+v", v)
		}
	}
}

func TestWaitingEndsWithTheContext(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(n int64, w http.ResponseWriter, r *http.Request) { <-release; score("0.95")(n, w, r) })
	defer close(release)
	c := client(t, f, Config{Timeout: 5 * time.Second, Concurrency: 1})
	go c.Ask(context.Background(), ask("https://example.com/first"))
	for f.calls.Load() == 0 {
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	start := time.Now()
	v := c.Ask(ctx, ask("https://example.com/second"))
	if !v.Failed || v.Asked || time.Since(start) > time.Second {
		t.Errorf("verdict %+v after %s", v, time.Since(start))
	}
	// A question that gave up because the caller did is not a failure of the judge.
	if c.streak != 0 {
		t.Errorf("streak = %d", c.streak)
	}
}

func TestMACKeyedAndShort(t *testing.T) {
	f := newFake(t, score("1"))
	c1 := client(t, f, Config{})
	c2 := client(t, f, Config{})
	u := "https://example.com/a?b=c"
	m1, m2 := c1.URLMAC(u), c2.URLMAC(u)
	if len(m1) != 16 || m1 == m2 {
		t.Errorf("macs %q %q: want 16 hex digits that differ by session", m1, m2)
	}
	if c1.URLMAC(u) != m1 || c1.URLMAC(u+"x") == m1 {
		t.Error("a mac is not stable for a URL, or does not tell two URLs apart")
	}
	if strings.Contains(m1, "example") {
		t.Error("the URL is in its hash")
	}
	fixed := client(t, f, Config{MACKey: []byte("fixed")})
	if fixed.URLMAC(u) != client(t, f, Config{MACKey: []byte("fixed")}).URLMAC(u) {
		t.Error("the same key gave two hashes")
	}
}

func TestNewRefusesBadURLs(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "http://", "http://u:p@host/", "http://host/?k=v", "http://host/#f", "host:8000"} {
		if _, err := New(Config{URL: u}); err == nil {
			t.Errorf("%q was taken", u)
		}
	}
}

func TestProbe(t *testing.T) {
	f := newFake(t, score("0.5"))
	c := client(t, f, Config{})
	if err := c.Probe(context.Background()); err != nil {
		t.Errorf("a useful answer: %v", err)
	}
	if c.Remembered() != 0 {
		t.Error("the test question was remembered")
	}
	bad := newFake(t, score("7"))
	err := client(t, bad, Config{}).Probe(context.Background())
	if err == nil || !strings.Contains(err.Error(), bad.srv.URL) || !strings.Contains(err.Error(), "0 to 1") {
		t.Errorf("err = %v", err)
	}
}

// seqRand hands out its bytes in order, 8 for each code, and then repeats the last.
type seqRand struct {
	mu   sync.Mutex
	list [][]byte
	i    int
}

func (r *seqRand) Read(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.list[min(r.i, len(r.list)-1)]
	r.i++
	return copy(p, b), nil
}

// Text that holds the code that is about to be used does not refuse the request: another code
// is chosen. Only the question changes.
func TestTextWithTheNextCodeGetsAnotherCode(t *testing.T) {
	f := newFake(t, score("0.95"))
	first := []byte{0xde, 0xad, 0xbe, 0xef, 0x01, 0x02, 0x03, 0x04}
	second := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88}
	c := client(t, f, Config{Rand: &seqRand{list: [][]byte{first, first, second}}})
	a := ask("https://example.com/x?code=deadbeef01020304")
	v := c.Ask(context.Background(), a)
	if v.Failed || v.Score != 0.95 || !v.Asked {
		t.Fatalf("verdict %+v", v)
	}
	state := f.last.Load().(request).State
	if !strings.Contains(state, "-----BEGIN AGENT REQUEST 1122334455667788-----") || strings.Count(state, "deadbeef01020304") != 1 {
		t.Errorf("the question is %q", state)
	}
	// A source that only ever gives codes that the text holds is a failure, after a bounded number of tries, and not an endless loop.
	stuck := client(t, f, Config{Rand: &seqRand{list: [][]byte{first}}})
	if v := stuck.Ask(context.Background(), ask("https://example.com/deadbeef01020304")); !v.Failed || v.Asked {
		t.Errorf("stuck: %+v", v)
	}
	// And sixteen zeros are only text.
	if v := c.Ask(context.Background(), ask("https://example.com/0000000000000000")); v.Failed {
		t.Errorf("zeros: %+v", v)
	}
}

// The standard headers that the judge was shown are tracked beside the answer. A request that
// shows nothing new is answered from memory, one that shows a value that was not seen is asked
// again, and one that shows what was seen before is not.
func TestMemoryTracksTheStandardHeadersThatWereShown(t *testing.T) {
	f := newFake(t, score("0.95"))
	c := client(t, f, Config{})
	ctx := context.Background()
	h := func(name, value string) netpolicy.JudgeHeader { return netpolicy.JudgeHeader{Name: name, Value: value} }
	browser := []netpolicy.JudgeHeader{h("accept", "text/html"), h("accept-language", "en-AU"), h("user-agent", "Mozilla/5.0")}
	with := func(std ...netpolicy.JudgeHeader) *netpolicy.Ask {
		a := ask("https://example.com/page")
		a.StdHeaders = std
		return a
	}
	asked := func(a *netpolicy.Ask) bool { return c.Ask(ctx, a).Asked }
	if !asked(with(browser...)) {
		t.Fatal("the first request was not asked")
	}
	// The same page again, with the same headers: the budget charges none, so none are shown.
	for range 2 {
		if asked(with()) {
			t.Error("a repeat with unchanged headers was asked again")
		}
	}
	if asked(with(browser...)) {
		t.Error("a repeat that shows what was seen was asked again")
	}
	// Another Referer: shown, not seen with this request, asked again, and then remembered.
	r1 := h("referer", "https://example.com/?d=notes")
	if !asked(with(r1)) {
		t.Error("a new Referer was answered from memory")
	}
	if asked(with(r1)) || asked(with()) {
		t.Error("a Referer that was shown was asked again")
	}
	// A User-Agent with data in it is another question.
	if !asked(with(h("user-agent", "Mozilla/5.0 leaked-notes"))) {
		t.Error("a new User-Agent was answered from memory")
	}
	// The first answer is still there for what it showed.
	if asked(with(browser[2])) {
		t.Error("the headers of the first answer were forgotten")
	}
}
