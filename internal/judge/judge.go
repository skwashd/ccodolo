// Package judge asks an endpoint that the user chose whether a request fits the
// purpose of the session. It is the network side of unknown = "judge": the
// question is built by netpolicy (BuildJudgeState, a pure function), and the
// final decision is made by netpolicy.Resolve, which applies the threshold. This
// package sends the question and keeps what makes it safe to depend on: a time
// limit, a limit on questions at once, a breaker for a judge that is down, and a
// memory of answers.
//
// It runs in the proxy sidecar, before the swap of credentials, so a question
// holds placeholders and never a real credential. The judge's own key comes in
// the load document, goes into the Authorization header of the questions and
// nowhere else, and is in no error, log or file.
//
// # The protocol
//
// The /v1/systemone API of Strands Decider. Read at
// https://github.com/strands-labs/strands-decider, commit
// 27a3ddabc496440ed8677b3253e0b5a598d4e640 (22 December 2026): README.md
// ("Running as a server") and src/strands_decider/schema.py.
//
//	POST /v1/systemone
//	{"state": <string>, "questions": {"<name>": {"type": "noul", "instructions": <string>}}}
//	-> {"model": ..., "answers": {"<name>": {"type": "noul", "noul": <float>}}, "usage": {...}}
//
// What the files say, and what they leave out:
//   - "noul" is the yes or no question. Its answer is the probability that the
//     statement is true, a float. The schema does not give a range, but a
//     probability is from 0 to 1, and an answer outside it is refused here.
//   - "model" is optional in the request. It is not sent, so the server's own is used.
//   - The README's example response also has "latency_ms", which the schema does
//     not list. Unknown fields are ignored.
//   - How an error is expressed is in neither file. Anything but a 200 with a
//     document of this shape is an error here.
//   - There is no authentication in either file. A key is sent as
//     "Authorization: Bearer <key>", for a gateway in front of the server. That is
//     this program's choice and not Strands Decider's.
//   - The README says the models read a context of 32,768 tokens. The question is
//     under 20 KB.
//
// The task file's example (a request with "state" and "questions.allow", and a
// response of {"answers": {"allow": {"type": "noul", "noul": 0.93}}}) is what this
// code sends and reads, with the extra fields above accepted.
package judge

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The limits. The task fixes them, and a Config can change them so that a test
// runs in milliseconds.
const (
	DefaultTimeout     = 10 * time.Second
	DefaultConcurrency = 4
	DefaultFailures    = 5
	DefaultPause       = 30 * time.Second
	DefaultMemoryTTL   = 10 * time.Minute
	DefaultMemoryMax   = 1000
	// maxAnswerBytes is the most of an answer that is read. A real answer is under 1 KB.
	maxAnswerBytes = 64 << 10
	// Path is the endpoint, appended to the judge's URL.
	Path = "/v1/systemone"
	// questionName is the name of the one question in each request.
	questionName = "allow"
)

// Config is what a Client is made from.
type Config struct {
	// URL is the base URL of the judge. Path is added to it.
	URL string
	// Key is the judge's key, or nil for none. The Client keeps it, and it is
	// never written anywhere else.
	Key []byte
	// HTTP is the client to send with. Nil makes one for the URL: a redirect is
	// never followed, and a plain http judge is only dialled at a private or
	// loopback address. A test passes its own, and its CheckRedirect is replaced.
	HTTP *http.Client
	// Now is the clock, for the memory and the breaker. Nil is time.Now.
	Now func() time.Time
	// The limits. Zero is the default.
	Timeout     time.Duration
	Concurrency int
	Failures    int
	Pause       time.Duration
	MemoryTTL   time.Duration
	MemoryMax   int
	// MACKey is the key of the hash of the URL. Nil makes a random one, which is
	// what production uses. A test sets one to know the hash.
	MACKey []byte
	// Rand is where the codes of the marker lines come from. Nil is crypto/rand. A test sets one to
	// know the code that is about to be used.
	Rand io.Reader
}

// Client asks the judge. It is safe for concurrent use, and it implements
// netpolicy.Asker.
type Client struct {
	endpoint string
	key      []byte
	http     *http.Client
	now      func() time.Time
	timeout  time.Duration
	sem      chan struct{}
	failures int
	pause    time.Duration
	ttl      time.Duration
	max      int
	mac      []byte
	rand     io.Reader

	mu       sync.Mutex
	streak   int       // failures in a row
	openTill time.Time // the breaker refuses until then
	memory   map[[32]byte]remembered
}

type remembered struct {
	score float64
	at    time.Time
	// seen is the standard header lines (a hash of name and value) that the judge was shown with
	// this request. See Ask.StdHeaders.
	seen map[[32]byte]bool
}

// New makes a Client. It does not contact the judge.
func New(cfg Config) (*Client, error) {
	u, err := url.Parse(cfg.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("the judge's URL is not an http or https URL with a host and nothing else")
	}
	c := &Client{
		endpoint: strings.TrimRight(cfg.URL, "/") + Path, key: cfg.Key, now: cfg.Now,
		timeout: cfg.Timeout, failures: cfg.Failures, pause: cfg.Pause, ttl: cfg.MemoryTTL, max: cfg.MemoryMax,
		mac: cfg.MACKey, memory: map[[32]byte]remembered{}, rand: cfg.Rand,
	}
	if c.rand == nil {
		c.rand = rand.Reader
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.timeout <= 0 {
		c.timeout = DefaultTimeout
	}
	if c.failures <= 0 {
		c.failures = DefaultFailures
	}
	if c.pause <= 0 {
		c.pause = DefaultPause
	}
	if c.ttl <= 0 {
		c.ttl = DefaultMemoryTTL
	}
	if c.max <= 0 {
		c.max = DefaultMemoryMax
	}
	n := cfg.Concurrency
	if n <= 0 {
		n = DefaultConcurrency
	}
	c.sem = make(chan struct{}, n)
	if len(c.mac) == 0 {
		c.mac = make([]byte, 32)
		if _, err := rand.Read(c.mac); err != nil {
			return nil, errors.New("no random numbers for the session key")
		}
	}
	c.http = cfg.HTTP
	if c.http == nil {
		c.http = &http.Client{Transport: newTransport(u.Scheme == "http", u.Hostname())}
	}
	// A redirect is never followed: the judge has no reason to send one, and a
	// redirect that leads somewhere else would send the question there.
	hc := *c.http
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.http = &hc
	return c, nil
}

// Reset drops the memory. The proxy calls it on a reload. The breaker is kept: a
// judge that is down is down whatever the policy says.
func (c *Client) Reset() {
	c.mu.Lock()
	c.memory = map[[32]byte]remembered{}
	c.mu.Unlock()
}

// Remembered is how many answers are in the memory, for a test and the log.
func (c *Client) Remembered() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.memory)
}

// hmacOf is the keyed hash that the memory and the log use.
func (c *Client) hmacOf(parts ...string) [32]byte {
	m := hmac.New(sha256.New, c.mac)
	for _, p := range parts {
		var n [8]byte
		l := uint64(len(p))
		for i := range n {
			n[i] = byte(l >> (8 * i))
		}
		m.Write(n[:])
		m.Write([]byte(p))
	}
	var out [32]byte
	copy(out[:], m.Sum(nil))
	return out
}

// URLMAC is the hash of a whole URL for the log: an HMAC with the key of the
// session, cut to 8 bytes, in hex. The key is made for the process, held in
// memory only, and never written, so a hash cannot be checked by guessing a URL
// and the hashes can only be compared within one session.
func (c *Client) URLMAC(u string) string {
	h := c.hmacOf("url", u)
	return hex.EncodeToString(h[:8])
}

// memoKey is what an answer is remembered for: the exact request, which is the
// method, the whole URL, the purpose and the headers that are not standard.
// There is no body in it, because a request with a body is never remembered.
//
// The standard headers that the judge was shown are kept beside the answer (stdSeen), and an
// answer is used only when every standard line that this request shows is one the judge has
// seen with this request before. The budget charges a standard header when it is new or changed
// for the domain, and the judge is shown what the budget charged, so a request that repeats the
// headers of its last one shows none and is answered from memory, and a Referer or a User-Agent
// that the judge has not seen with this URL is asked again.
func (c *Client) memoKey(a *netpolicy.Ask) [32]byte {
	parts := []string{"memo", a.Method, a.URL, a.Purpose}
	for _, h := range a.Headers {
		parts = append(parts, h.Name, h.Value)
	}
	return c.hmacOf(parts...)
}

// stdSeen is the hashes of the standard header lines that a question shows.
func (c *Client) stdSeen(a *netpolicy.Ask) [][32]byte {
	var out [][32]byte
	for _, h := range a.StdHeaders {
		out = append(out, c.hmacOf("std", h.Name, h.Value))
	}
	return out
}

// Ask asks the judge about one request, or answers from memory. It returns a
// failed verdict for anything that is not a usable score.
func (c *Client) Ask(ctx context.Context, a *netpolicy.Ask) netpolicy.Verdict {
	v := netpolicy.Verdict{Failed: true, MAC: c.URLMAC(a.URL)}
	remember := !a.HasBody
	var key [32]byte
	seen := c.stdSeen(a)
	if remember {
		key = c.memoKey(a)
		if score, ok := c.recall(key, seen); ok {
			return netpolicy.Verdict{Score: score, MAC: v.MAC}
		}
	}
	if c.broken() {
		return v
	}
	select {
	case c.sem <- struct{}{}:
		defer func() { <-c.sem }()
	case <-ctx.Done():
		return v
	}
	// A question that waited may find the breaker open, or the answer in memory,
	// because another one finished.
	if remember {
		if score, ok := c.recall(key, seen); ok {
			return netpolicy.Verdict{Score: score, MAC: v.MAC}
		}
	}
	if c.broken() {
		return v
	}
	state, ok := c.question(a)
	if !ok {
		return v
	}
	start := c.now()
	score, err := c.send(ctx, state)
	v.Asked = true
	v.Milliseconds = float64(c.now().Sub(start).Microseconds()) / 1000
	if err != nil {
		// The caller giving up (the answer limit) is not the judge failing.
		if ctx.Err() == nil {
			c.fail()
		}
		return v
	}
	c.succeed()
	v.Failed, v.Score = false, score
	if remember {
		c.remember(key, score, seen)
	}
	return v
}

func (c *Client) recall(key [32]byte, seen [][32]byte) (float64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.memory[key]
	if !ok {
		return 0, false
	}
	if c.now().Sub(e.at) >= c.ttl {
		delete(c.memory, key)
		return 0, false
	}
	for _, h := range seen {
		if !e.seen[h] {
			return 0, false
		}
	}
	return e.score, true
}

// maxNonceTries is how many codes are tried when the agent's text holds the one that was
// chosen. A request is never refused for that: it is a coincidence of 2^-64, or the agent
// guessing, and either way the next code is another.
const maxNonceTries = 8

// maxSeen is the most standard header lines that one remembered answer keeps.
const maxSeen = 256

// question builds the text of a question with a code that the text does not hold.
func (c *Client) question(a *netpolicy.Ask) (string, bool) {
	for range maxNonceTries {
		nonce := make([]byte, 8)
		if _, err := io.ReadFull(c.rand, nonce); err != nil {
			return "", false
		}
		state, err := netpolicy.BuildJudgeState(a, hex.EncodeToString(nonce))
		if errors.Is(err, netpolicy.ErrNonceInText) {
			continue
		}
		return state, err == nil
	}
	return "", false
}

// remember keeps a score, and evicts when the memory is full: the entries that
// have expired first, and then the oldest one. The memory holds scores that were
// answered, low ones as well as high. A failure is never kept. A refusal that is
// remembered saves a question and cannot leak anything. An approval that is
// remembered is the risk, and it is bound to the exact request, so it opens
// nothing else.
func (c *Client) remember(key [32]byte, score float64, seen [][32]byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if _, ok := c.memory[key]; !ok && len(c.memory) >= c.max {
		var oldest [32]byte
		var oldestAt time.Time
		first := true
		for k, e := range c.memory {
			if now.Sub(e.at) >= c.ttl {
				delete(c.memory, k)
				continue
			}
			if first || e.at.Before(oldestAt) {
				oldest, oldestAt, first = k, e.at, false
			}
		}
		if len(c.memory) >= c.max {
			delete(c.memory, oldest)
		}
	}
	e := remembered{score: score, at: now, seen: map[[32]byte]bool{}}
	for _, h := range seen {
		e.seen[h] = true
	}
	// An answer that is asked again with more headers keeps what it showed before.
	if old, ok := c.memory[key]; ok && now.Sub(old.at) < c.ttl {
		for h := range old.seen {
			e.seen[h] = true
		}
	}
	// Each line that was shown was charged to the budget, so the number of them is bounded already.
	// This is a second bound, on what an entry holds: past it the entry starts again from what was just shown.
	if len(e.seen) > maxSeen {
		e.seen = map[[32]byte]bool{}
		for _, h := range seen {
			e.seen[h] = true
		}
	}
	c.memory[key] = e
}

func (c *Client) broken() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now().Before(c.openTill)
}

// fail counts a failure. After Failures in a row the breaker opens for Pause.
// When it closes again one more failure opens it again at once, so a judge that
// is still down costs one question for each pause and not a whole run of them.
func (c *Client) fail() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.streak++
	if c.streak >= c.failures {
		c.openTill = c.now().Add(c.pause)
		c.streak = c.failures - 1
	}
}

func (c *Client) succeed() {
	c.mu.Lock()
	c.streak = 0
	c.mu.Unlock()
}

// request and response are the wire types. See the package comment.
type request struct {
	State     string              `json:"state"`
	Questions map[string]question `json:"questions"`
}

type question struct {
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

type response struct {
	Answers map[string]struct {
		Type string   `json:"type"`
		Noul *float64 `json:"noul"`
	} `json:"answers"`
}

// send makes one call, with the time limit, and returns the score. Its errors
// are fixed text with no key and no part of the request.
func (c *Client) send(ctx context.Context, state string) (float64, error) {
	body, err := json.Marshal(request{State: state, Questions: map[string]question{
		questionName: {Type: "noul", Instructions: netpolicy.JudgeQuestion},
	}})
	if err != nil {
		return 0, errors.New("the question could not be written")
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, errors.New("the judge's URL could not be used")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "ccodolo-proxy")
	if len(c.key) > 0 {
		req.Header.Set("Authorization", "Bearer "+string(c.key))
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, errors.New(describe(ctx, err))
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("the judge answered with status %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswerBytes+1))
	if err != nil {
		return 0, errors.New(describe(ctx, err))
	}
	if len(raw) > maxAnswerBytes {
		return 0, errors.New("the judge's answer is too long")
	}
	return parseAnswer(raw)
}

// parseAnswer reads the score from an answer, or says why it cannot.
func parseAnswer(raw []byte) (float64, error) {
	var r response
	if err := json.Unmarshal(raw, &r); err != nil {
		return 0, errors.New("the judge's answer is not JSON of the form that was expected")
	}
	a, ok := r.Answers[questionName]
	if !ok || a.Type != "noul" || a.Noul == nil {
		return 0, errors.New("the judge's answer has no noul number for the question")
	}
	if n := *a.Noul; math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 1 {
		return 0, errors.New("the judge's number is not from 0 to 1")
	}
	return *a.Noul, nil
}

// describe says what went wrong with a call, with no URL: the error of net/http
// quotes it.
func describe(ctx context.Context, err error) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		return "the judge did not answer in time"
	case errors.Is(err, errNotPrivate):
		return "the judge's address is not private or loopback, so it is not used over plain http"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "the judge did not answer in time"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	var oe *net.OpError
	if errors.As(err, &oe) {
		// The system's own reason (connection refused, network is unreachable) holds no
		// URL and no name, and tells a closed port from a missing route.
		var errno syscall.Errno
		if errors.As(oe.Err, &errno) {
			return "the judge could not be reached: " + oe.Op + " failed: " + errno.Error()
		}
		var de *net.DNSError
		if errors.As(oe.Err, &de) {
			return "the judge could not be reached: its name could not be looked up"
		}
		return "the judge could not be reached: " + oe.Op + " failed"
	}
	return "the judge could not be reached"
}

// Probe asks one test question: a harmless request. It is for the launch. It
// returns an error that says what is wrong when the judge does not give a usable
// number. It counts for neither the memory nor the breaker. The error holds the
// URL of the judge, which cannot hold a user part, a query or a fragment, and
// never the key.
func (c *Client) Probe(ctx context.Context) error {
	a := &netpolicy.Ask{
		Purpose: "Check that the judge answers.", Method: "GET", URL: "https://example.com/", Threshold: 1,
	}
	state, err := netpolicy.BuildJudgeState(a, "0123456789abcdef")
	if err != nil {
		return err
	}
	if _, err := c.send(ctx, state); err != nil {
		return fmt.Errorf("the judge at %s gave no useful answer to a test question: %w", strings.TrimSuffix(c.endpoint, Path), err)
	}
	return nil
}
