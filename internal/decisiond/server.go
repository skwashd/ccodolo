package decisiond

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/ctlsock"
	"github.com/skwashd/ccodolo/internal/decisiond/transformv1"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// The limits that the proxy sidecar and this server have to agree on. Task 10
// writes MaxRequestBodyBytes into iron-proxy's config as max_request_body_bytes
// and uses these two numbers nowhere else.
const (
	// MaxRequestBodyBytes is the body size that iron-proxy shows this service.
	// iron-proxy cuts a larger body here and still sends the rest on, so this
	// is also the limit that netpolicy treats a body as possibly cut at.
	MaxRequestBodyBytes = netpolicy.DefaultBodyLimit

	// MaxReceiveMessageBytes is the largest request message this server takes.
	// It is above the body limit, because the message holds the headers too,
	// and gRPC's default of 4 MiB is below it. A larger message is not
	// answered: gRPC fails the call, and iron-proxy refuses the request with a
	// 502.
	MaxReceiveMessageBytes = MaxRequestBodyBytes + 2<<20

	// AnswerTimeout is how long a decision may take. iron-proxy sets no limit
	// of its own, so a request that this service never answers would hang.
	AnswerTimeout = 20 * time.Second
)

// Config is what a Server is made from.
type Config struct {
	Policy *netpolicy.Policy
	// Project is the name that the refusal text gives to `ccodolo net allow`.
	Project string
	// Secrets is netpolicy.State.Secrets. It is the same for every policy that a
	// reload sets: the swap was set up at load.
	Secrets *netpolicy.SecretSet
	// DeferConnect is netpolicy.State.DeferConnect.
	DeferConnect bool
	// Budget is netpolicy.State.Budget. Nil makes one with the default limits, so
	// a session always has a budget. It is the same for every policy that a reload
	// sets, which is how a reload keeps the counts.
	Budget *netpolicy.Budget
	// Lists is netpolicy.State.Lists: the bad site and repository lists. The proxy swaps
	// them when it refreshes them, with SetLists. Nil is none.
	Lists *blocklist.Set
	// Timeout is how long a decision may take. Zero means AnswerTimeout.
	Timeout time.Duration
	// Review is called with each decision that allows a request, and may turn it
	// into a refusal. It is how the proxy sidecar refuses a name that leads to a
	// private address that the user listed under another name, which a pure
	// Decide cannot see. It runs inside the time limit, and a panic or a late
	// answer is a refusal. It must never turn a refusal into an allowance: a
	// decision that it returns with Allow set is used only when the one it was
	// given had Allow set.
	Review func(ctx context.Context, d netpolicy.Decision) netpolicy.Decision
	// Judge asks the judge for a request that every check passed and no rule names,
	// when unknown is "judge" (netpolicy.Resolve). Nil is no judge: such a request is
	// refused with judge_unavailable. It is called inside the time limit with the
	// context of the request, so it must return when that ends.
	Judge netpolicy.Asker
	// Observe is called after each decision, whatever its answer, for the log.
	// It must not block.
	Observe func(Observation)
}

// Server answers iron-proxy's TransformService from a policy. It decides with
// netpolicy.Decide, and turns an error, a panic or a late answer into a
// refusal: it never allows because something went wrong. It is safe for
// concurrent use.
type Server struct {
	transformv1.UnimplementedTransformServiceServer

	project      string
	deferConnect bool
	secrets      *netpolicy.SecretSet
	budget       *netpolicy.Budget
	timeout      time.Duration
	review       func(ctx context.Context, d netpolicy.Decision) netpolicy.Decision
	observe      func(Observation)
	judge        netpolicy.Asker

	// smu serialises the writers of state, so a swap of the policy and a swap of the
	// lists cannot undo each other. A reader takes no lock.
	smu   sync.Mutex
	gmu   sync.Mutex
	grpc  *grpc.Server
	state atomic.Pointer[netpolicy.State]
	// decide is netpolicy.Decide. A test replaces it.
	decide func(netpolicy.Request, *netpolicy.State) netpolicy.Decision
}

// New makes a Server. A Config without a policy is an error.
func New(cfg Config) (*Server, error) {
	if cfg.Policy == nil {
		return nil, errors.New("the decision service needs a policy")
	}
	s := &Server{
		project:      cfg.Project,
		deferConnect: cfg.DeferConnect,
		secrets:      cfg.Secrets,
		budget:       cfg.Budget,
		timeout:      cfg.Timeout,
		review:       cfg.Review,
		observe:      cfg.Observe,
		judge:        cfg.Judge,
		decide:       netpolicy.Decide,
	}
	if s.timeout <= 0 {
		s.timeout = AnswerTimeout
	}
	if s.budget == nil {
		s.budget = netpolicy.NewBudget(netpolicy.DefaultBudgetLimits(), time.Now())
	}
	s.SetPolicy(cfg.Policy)
	if cfg.Lists != nil {
		s.SetLists(cfg.Lists)
	}
	return s, nil
}

// SetPolicy swaps the policy for the next request. A request that is being
// decided finishes on the old one. The server keeps p and does not copy it, so
// the caller must not change it afterwards. A nil policy is ignored: the old
// one stays.
func (s *Server) SetPolicy(p *netpolicy.Policy) {
	if p == nil {
		return
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	var lists *blocklist.Set
	if old := s.state.Load(); old != nil {
		lists = old.Lists
	}
	s.state.Store(&netpolicy.State{
		Policy:       p,
		Project:      s.project,
		BodyLimit:    MaxRequestBodyBytes,
		DeferConnect: s.deferConnect,
		Secrets:      s.secrets,
		Budget:       s.budget,
		Lists:        lists,
	})
}

// Budget returns the budget of the session, for the proxy to tell about a
// reload and to write to the log.
func (s *Server) Budget() *netpolicy.Budget { return s.budget }

// SetLists swaps the lists for the next request, and keeps the policy. A nil set
// is ignored: the old lists stay, because a refresh that failed must not turn them
// off. A request that is being decided finishes on the old ones.
func (s *Server) SetLists(l *blocklist.Set) {
	if l == nil {
		return
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	old := s.state.Load()
	if old == nil {
		return
	}
	next := *old
	next.Lists = l
	s.state.Store(&next)
}

// Lists returns the lists that are loaded now, or nil.
func (s *Server) Lists() *blocklist.Set {
	if st := s.state.Load(); st != nil {
		return st.Lists
	}
	return nil
}

// Register adds the service to a gRPC server.
func (s *Server) Register(g grpc.ServiceRegistrar) {
	transformv1.RegisterTransformServiceServer(g, s)
}

// Serve answers on l until it is closed or stopped. It makes the gRPC server
// with the receive limit that a large body needs.
func (s *Server) Serve(l net.Listener) error {
	g := grpc.NewServer(grpc.MaxRecvMsgSize(MaxReceiveMessageBytes))
	s.Register(g)
	s.gmu.Lock()
	s.grpc = g
	s.gmu.Unlock()
	return g.Serve(l)
}

// Stop closes the listener and every connection, and answers nothing more.
// The proxy sidecar calls it when it stops, and a test calls it to stand in for
// a service that has died.
func (s *Server) Stop() {
	s.gmu.Lock()
	g := s.grpc
	s.gmu.Unlock()
	if g != nil {
		g.Stop()
	}
}

// ListenUnix listens on a Unix socket at path, which only its owner can use. The
// directory is made 0700 before the socket exists, so there is no moment in
// which another user can reach it. It replaces a socket left by an earlier run,
// and nothing else. It is ctlsock.Listen, so both sidecar sockets are made the
// same way.
func ListenUnix(path string) (net.Listener, error) { return ctlsock.Listen(path) }

// contentType is the type of the body of a refusal.
const contentType = "text/plain"

// TransformRequest decides one request. It never returns an error: an error
// makes iron-proxy answer 502 with no reason, so every failure is a refusal
// here, with a reason the agent can read.
func (s *Server) TransformRequest(ctx context.Context, in *transformv1.TransformRequestRequest) (out *transformv1.TransformRequestResponse, err error) {
	defer func() {
		if recover() != nil {
			out, err = s.respond(netpolicy.Decision{Code: netpolicy.CodeInternal}), nil
		}
	}()
	start := time.Now()
	req := toRequest(in)
	d := s.within(ctx, req)
	if s.observe != nil {
		s.observe(s.observation(req, d, time.Since(start)))
	}
	return s.respond(d), nil
}

// Observation is what Observe gets: the decision, the method and the time of the
// request, and the request target (Target, "/path?query" or an absolute URL) as
// the agent wrote it. The target is for the log, which must run it through
// logline.RedactPath before it writes anything: it can hold a secret and
// escape codes. InAllow says whether the host is in allow, which is when the
// log keeps a path. Nothing else of the request is here: no header, no body.
type Observation struct {
	Decision netpolicy.Decision
	Method   string
	Duration time.Duration
	Target   string
	InAllow  bool
}

// observation makes the Observation of one decision.
func (s *Server) observation(req netpolicy.Request, d netpolicy.Decision, took time.Duration) Observation {
	o := Observation{Decision: d, Method: req.Method, Duration: took, Target: req.URL}
	if st := s.state.Load(); st != nil && st.Policy != nil && d.Host != "" {
		_, o.InAllow = st.Policy.Allowed(d.Host, d.Port)
	}
	return o
}

// TransformResponse lets every response through. This service decides requests
// and never touches a response. iron-proxy still sends it the request, with its
// body, for each response.
func (s *Server) TransformResponse(context.Context, *transformv1.TransformResponseRequest) (*transformv1.TransformResponseResponse, error) {
	return &transformv1.TransformResponseResponse{Action: transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE}, nil
}

// within runs the decision with a time limit, and recovers a panic. A decision
// that does not come in time is a refusal, and the goroutine that is still
// running is left to end by itself.
func (s *Server) within(ctx context.Context, req netpolicy.Request) netpolicy.Decision {
	ctx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	st := s.state.Load()
	done := make(chan netpolicy.Decision, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- netpolicy.Decision{Code: netpolicy.CodeInternal}
			}
		}()
		d := s.decide(req, st)
		// The judge is a network call, and Decide is pure, so Decide only builds the
		// question and the answer is made here. A decision with no question is left as it is.
		d = netpolicy.Resolve(ctx, d, s.judge)
		if d.Allow && s.review != nil {
			if r := s.review(ctx, d); !r.Allow {
				d = r
			}
		}
		done <- d
	}()
	select {
	case d := <-done:
		return d
	case <-ctx.Done():
		code := netpolicy.CodeTimeout
		if errors.Is(ctx.Err(), context.Canceled) {
			code = netpolicy.CodeInternal
		}
		return netpolicy.Decision{Code: code}
	}
}

// toRequest reads what iron-proxy sent. Every getter is safe on a nil message,
// so a request with parts missing is an empty one, and Decide refuses it.
func toRequest(in *transformv1.TransformRequestRequest) netpolicy.Request {
	r := in.GetRequest()
	req := netpolicy.Request{
		Method: r.GetMethod(),
		URL:    r.GetUrl(),
		Host:   r.GetHost(),
		SNI:    in.GetContext().GetSni(),
		Target: in.GetContext().GetTunnel().GetTarget(),
		Body:   r.GetBody(),
	}
	if h := r.GetHeaders(); len(h) > 0 {
		req.Headers = make(map[string][]string, len(h))
		for k, v := range h {
			req.Headers[k] = v.GetValues()
		}
	}
	return req
}

// respond turns a decision into iron-proxy's answer. A refusal is a 403 with
// the reason in a header and the text for the agent in the body. The
// annotations are fixed words and flags, for iron-proxy's audit log.
func (s *Server) respond(d netpolicy.Decision) *transformv1.TransformRequestResponse {
	out := &transformv1.TransformRequestResponse{Annotations: map[string]string{"ccodolo.code": string(d.Code)}}
	if d.NotFullyChecked || d.Unreadable {
		out.Annotations["ccodolo.not_fully_checked"] = "true"
	}
	if d.Unreadable {
		out.Annotations["ccodolo.body_unreadable"] = "true"
	}
	if d.Allow {
		out.Action = transformv1.TransformAction_TRANSFORM_ACTION_CONTINUE
		return out
	}
	out.Action = transformv1.TransformAction_TRANSFORM_ACTION_REJECT
	out.Response = &transformv1.HttpResponse{
		StatusCode: netpolicy.RefusalStatus,
		Headers: map[string]*transformv1.HeaderValues{
			"Content-Type":           {Values: []string{contentType}},
			netpolicy.DeniedHeader:   {Values: []string{string(d.Code)}},
			"Cache-Control":          {Values: []string{"no-store"}},
			"X-Content-Type-Options": {Values: []string{"nosniff"}},
		},
		Body: []byte(d.Message(s.project)),
	}
	return out
}

// Allows reports whether the policy that is loaded now would let a request
// through to host on port: the first request of a connection, a GET of "/",
// with no body and no secret in it. The proxy asks it, before a reload and after,
// to find the open connections that a reload has made unwelcome. It decides with
// netpolicy.Decide and nothing else, so it does not count what the guard of
// private addresses would add.
func (s *Server) Allows(host string, port int) bool {
	st := s.state.Load()
	if st == nil {
		return false
	}
	hostHeader := host
	if port != 443 {
		hostHeader = net.JoinHostPort(host, strconv.Itoa(port))
	}
	// A probe takes nothing from the budget: it is not a request of the agent.
	probe := *st
	probe.Budget = nil
	return s.decide(netpolicy.Request{Method: "GET", URL: "/", Host: hostHeader, SNI: host}, &probe).Allow
}

// Policy returns the policy that is loaded now.
func (s *Server) Policy() *netpolicy.Policy {
	if st := s.state.Load(); st != nil {
		return st.Policy
	}
	return nil
}
