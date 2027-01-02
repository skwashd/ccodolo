package netpolicy

import (
	"time"

	"github.com/skwashd/ccodolo/internal/blocklist"
)

// DefaultBodyLimit is the number of request body bytes that iron-proxy shows
// the decision service: its max_request_body_bytes. A body this long, or
// longer, may have been cut, and iron-proxy sends the rest on without telling
// the service. The proxy sidecar writes this number into iron-proxy's config.
const DefaultBodyLimit = 8 << 20

// Request is what the decision service knows about one request. Every field
// is what the agent sent, so none of it is trusted: Decide reads it, never
// repeats it, and refuses what it cannot read.
type Request struct {
	Method string
	// URL is the request target as iron-proxy has it: "/path?query" inside a
	// tunnel, an absolute URL for a plain proxy request, and "//host:port" for
	// the CONNECT that opens a tunnel.
	URL string
	// Host is the Host header, with the port when the agent wrote one.
	Host string
	// SNI is the TLS server name, empty when there is no TLS.
	SNI string
	// Target is the CONNECT target of the tunnel the request came through, as
	// "host:port", or empty.
	Target string
	// Headers are the request headers.
	Headers map[string][]string
	// Body is the part of the body that iron-proxy sent.
	Body []byte
}

// State is what Decide needs besides the request. Decide never changes it, so
// one State can serve many requests at once. A later check that keeps counts,
// such as a budget, keeps them behind its own pointer in here and locks it
// itself.
type State struct {
	Policy *Policy
	// Project names the project in the line that tells the agent what to ask
	// the user to run. It comes from the settings of the proxy sidecar, never
	// from a request. Empty leaves the --project flag out.
	Project string
	// BodyLimit is the limit that iron-proxy cuts a request body at. Zero
	// means DefaultBodyLimit.
	BodyLimit int
	// DeferConnect turns a refusal of the CONNECT that opens a tunnel into an
	// answer of "continue", so that the refusal comes on the request inside
	// the tunnel, where the agent can read it. Set it only when the proxy
	// decodes what is inside every tunnel: with SNI only passthrough, the
	// CONNECT is the only request there is.
	DeferConnect bool
	// Lists are the bad site and repository lists of the launch, for the lists check. They are
	// parsed by the host and read by the sidecar from a file, never by Decide. Nil is none. A Set
	// does not change, so the proxy swaps the whole set when it refreshes the lists.
	Lists *blocklist.Set
	// Secrets are the secrets of the session, for the check before deny. They
	// are the real values, so the set lives only in the memory of the proxy
	// sidecar, comes from its load document and never from the policy, and
	// shows a count when it is printed or marshalled. Nil is none.
	Secrets *SecretSet
	// Now is the time for checks that need one. Decide never reads a clock.
	Now time.Time
	// Budget counts what the agent has written to hosts that no rule names. It
	// is the one part of a State that Decide changes, and it has a lock of its
	// own. Every State of a session shares one, so a reload keeps the counts. Nil
	// means no budget is enforced, which only a test and the probe for open
	// connections want.
	Budget *Budget
}

// Code is the reason for a decision. It is a short fixed word, because it
// goes in the X-Ccodolo-Denied header and in the log.
type Code string

// Codes of an allowed request.
const (
	CodeAllowed         Code = "allowed"          // a rule in allow, an agent host or an MCP host
	CodeUnknownAllowed  Code = "unknown_allowed"  // no rule, and unknown is "allow"
	CodeConnectDeferred Code = "connect_deferred" // a CONNECT that is decided on the request inside
	CodeJudgeAllowed    Code = "judge_allowed"    // no rule, unknown is "judge", and the judge's score was at or over the threshold
)

// Codes of a refusal.
const (
	CodeBadRequest       Code = "bad_request"       // a request that cannot be read, or has an invalid host or port
	CodeHostMismatch     Code = "host_mismatch"     // the URL, Host header, TLS name or tunnel target disagree
	CodePort             Code = "port"              // a port that is never allowed
	CodePlainHTTP        Code = "plain_http"        // port 80 with more than a bare GET or HEAD
	CodeIPAddress        Code = "ip_address"        // an address, not a name
	CodeDNSOverHTTPS     Code = "dns_over_https"    // DNS over HTTPS
	CodeDenied           Code = "denied"            // a rule in deny
	CodeGitRepository    Code = "git_repository"    // a repository that [git] does not list
	CodeGitRequest       Code = "git_request"       // a Git request that cannot be read
	CodeListedSite       Code = "listed_site"       // a host or a URL on a list of bad sites
	CodeListedRepository Code = "listed_repository" // a repository on a list, whatever [git] allows
	CodeBodyCut          Code = "body_cut"          // a body that may be cut, to a host not in allow
	CodePrivateAddress   Code = "private_address"   // a name that leads to the address of a private web host listed with its port
	CodeBodyTooLarge     Code = "body_too_large"    // an allowed request whose body the proxy cannot send on whole
	CodeBodyUnreadable   Code = "body_unreadable"   // a body in a coding that cannot be read, to a host not in allow
	CodeLookupFailed     Code = "lookup_failed"     // a name that the proxy could not look up, when it had to
	CodeNotAllowed       Code = "not_allowed"       // no rule, and unknown does not allow it
	CodeJudgeUnavailable Code = "judge_unavailable" // no rule, unknown is "judge", and nobody asked the judge: what Decide gives, and Resolve when it has no judge
	CodeJudgeRefused     Code = "judge_refused"     // the judge's score was under the threshold
	CodeJudgeFailed      Code = "judge_failed"      // the judge gave an error, no answer in time, or an answer that could not be used, or it was not asked after failures
	CodeJudgeTooLong     Code = "judge_too_long"    // a request that is longer than the judge is shown, so it is refused without asking
	CodeBudget           Code = "budget_spent"      // a host that no rule names has had its share of what the agent may send to such hosts
	CodeStream           Code = "stream_uncounted"  // a protocol upgrade or an undecoded tunnel to a host that no rule names: what follows the first request cannot be counted
	CodeHeaders          Code = "headers_excess"    // more header lines or header bytes than any normal client sends, to a host that no rule names
	CodeSecretLeak       Code = "secret_leak"       // a placeholder where it does not belong, or the real value of a credential: a likely leak
	CodeSecretHost       Code = "secret_host"       // a secret that was passed in, to a host that is not in allow
	CodePinned           Code = "credential_pinned" // a credential that is not ours, to a host that has one
	CodeNoDecision       Code = "no_decision"       // no check decided: the answer is no
	CodeInternal         Code = "internal_error"    // Decide or its server failed
	CodeTimeout          Code = "timeout"           // the answer took too long
)

// Codes lists every code, for tests and docs.
func Codes() []Code {
	return []Code{
		CodeAllowed, CodeUnknownAllowed, CodeConnectDeferred, CodeJudgeAllowed, CodeJudgeRefused, CodeJudgeFailed, CodeJudgeTooLong,
		CodeBadRequest, CodeHostMismatch, CodePort, CodePlainHTTP, CodeIPAddress,
		CodeDNSOverHTTPS, CodeDenied, CodeListedSite, CodeListedRepository, CodeGitRepository, CodeGitRequest,
		CodeBodyCut, CodePrivateAddress, CodeBodyTooLarge, CodeLookupFailed, CodeNotAllowed, CodeJudgeUnavailable, CodeNoDecision, CodeBudget, CodeStream, CodeHeaders,
		CodeSecretLeak, CodeSecretHost, CodePinned, CodeBodyUnreadable,
		CodeInternal, CodeTimeout,
	}
}

// Decision is the answer for one request.
type Decision struct {
	Allow bool
	Code  Code
	// Host and Port are the host and port that were checked, in the form
	// NormalizeHost returns, or empty and 0 when the request had none that
	// could be read. It is the only text of the request that a refusal repeats.
	Host string
	Port int
	// Rule is the rule that decided, as text from the policy, or empty.
	Rule string
	// NotFullyChecked is true for an allowed request whose body may have been
	// cut, so the part after the cut was not seen.
	NotFullyChecked bool
	// Unreadable is true for an allowed request whose body is in a coding that the
	// search could not read, or failed to unpack: it was searched as far as it could
	// be. It is not the same as NotFullyChecked, which is a body that was cut, and
	// the proxy refuses an allowed request for that and not for this.
	Unreadable bool
	// Push is true for a refusal of a Git request that needs the right to push.
	Push bool
	// Secret is the name of the variable that a refusal for a secret is about. It
	// is a name from the user's own config and never a value, and it is for the log
	// and the dashboard. The text for the agent does not repeat it.
	Secret string
	// Lists is the version of the lists that decided it, for a refusal by a list, and empty
	// for any other. The log carries it, so a refusal of the proxy and one of the gateway can
	// be compared.
	Lists string
	// Hint is true when adding Host to allow would make the request pass. Only
	// then does the refusal mention `ccodolo net allow`.
	Hint bool
	// Ask is set by the last check, for a request that the judge has to be asked
	// about. The decision is a refusal (judge_unavailable) until Resolve gives the
	// final one. Nothing else reads it.
	Ask *Ask
	// Judge is set once the judge's part is done, for the log. It is nil for a
	// request that never went to the judge.
	Judge *JudgeInfo
}

func refuse(code Code) *Decision { return &Decision{Code: code} }

// Call is one request on its way through the checks. A check reads it and may
// fill in more of it for the checks after it.
type Call struct {
	Req   Request
	State *State
	// Host, Port, TLS and IP are what the request asks to reach, set by the
	// request check before any other. They are meaningless before it runs.
	Host string
	Port int
	// TLS is true when the request came through TLS, as the SNI or the scheme
	// of the URL says.
	TLS bool
	// IP is true when Host is an address, or a name that a resolver reads as
	// one.
	IP bool
	// Path, Query and Header are the request's URL path (decoded), its query
	// and its headers with lower case names.
	Path   string
	Query  string
	Header map[string][]string
	// Unreadable is true when the body is in a coding that the search cannot read, or
	// failed to unpack, so it was searched only as far as it could be. Nothing was cut.
	Unreadable bool
	// busy is true when there was no place to unpack the body in.
	busy bool
	// Truncated is true when the body may have been cut.
	Truncated bool
	// charged is the lines of standard headers that the budget charged this request for, and
	// chargedKnown is true when a budget ran. Without one every standard header counts as new.
	charged      []NamedValue
	chargedKnown bool
}

// Check is one step of the order. Run returns nil when the check has nothing
// to say, and the request goes on to the next check. Any other answer ends it.
// Run must not read the network, a file or a clock, and must not log.
type Check struct {
	Name string
	Run  func(c *Call) *Decision
}

// checks is the order in which a request is decided. Add a check by putting
// it in the place that docs/development/network-controls.md gives it. The
// named no op entries are the places that later tasks fill.
var checks = []Check{
	{"request", checkRequest},
	{"port", checkPort},
	{"ip_address", checkIPAddress},
	{"dns_over_https", checkDNSOverHTTPS},
	{"secrets", checkSecrets}, // task 13: before deny
	{"deny", checkDeny},
	{"lists", checkLists}, // task 16: after deny
	{"git", checkGit},
	{"body_limit", checkBodyLimit},
	{"allow", checkAllow},
	{"unknown", checkUnknown},
	{"budget", checkBudget}, // task 17: after unknown
	{"judge", checkJudge},   // task 18: after budget
}

// CheckNames returns the names of the checks, in order.
func CheckNames() []string {
	names := make([]string, len(checks))
	for i, c := range checks {
		names[i] = c.Name
	}
	return names
}

// Decide answers one request. It is pure: it reads no network, file or clock
// and it logs nothing. Whatever it does not understand, cannot read or fails
// on is a refusal, and it never panics. Decide does not change state.
func Decide(req Request, state *State) Decision {
	return decide(req, state, checks)
}

func decide(req Request, state *State, list []Check) (d Decision) {
	defer func() {
		if recover() != nil {
			d = Decision{Code: CodeInternal}
		}
	}()
	if state == nil || state.Policy == nil {
		return Decision{Code: CodeNoDecision}
	}
	c := &Call{Req: req, State: state}
	for _, check := range list {
		if r := check.Run(c); r != nil {
			d = *r
			// A decision names the host that was checked, when the request
			// check got that far, so the check does not have to.
			if d.Host == "" && c.Host != "" && d.Code != CodeBadRequest && d.Code != CodeHostMismatch {
				d.Host, d.Port = c.Host, c.Port
			}
			return deferConnect(c, d)
		}
	}
	return deferConnect(c, Decision{Code: CodeNoDecision, Host: c.Host, Port: c.Port})
}

// deferConnect turns the refusal of a CONNECT into "continue" when the state
// says the request inside will be decided. A CONNECT that cannot be read at
// all is still refused.
func deferConnect(c *Call, d Decision) Decision {
	if d.Allow || !c.State.DeferConnect || c.Req.Method != "CONNECT" {
		return d
	}
	switch d.Code {
	case CodeBadRequest, CodeHostMismatch, CodeInternal, CodeTimeout, CodeNoDecision:
		return d
	}
	return Decision{Allow: true, Code: CodeConnectDeferred, Host: d.Host, Port: d.Port}
}

// bodyLimit is the limit the state sets, or the default.
func (c *Call) bodyLimit() int {
	if c.State.BodyLimit > 0 {
		return c.State.BodyLimit
	}
	return DefaultBodyLimit
}
