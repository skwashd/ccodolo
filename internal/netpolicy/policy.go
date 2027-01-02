package netpolicy

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strconv"

	"github.com/skwashd/ccodolo/internal/gitrules"
)

// WireVersion is the version of the JSON that Policy marshals to. The proxy
// sidecar and the decision service refuse a policy with another version.
const WireVersion = 1

// Reasons say why a rule is in the policy. A preset is its own name with the
// "@".
const (
	ReasonAllow = "allow"
	ReasonAgent = "agent"
	ReasonMCP   = "mcp"
	// ReasonConnector is added to the reason "agent" of the agent's connector host,
	// which relays to servers that the user never listed. A held secret is not
	// swapped there.
	ReasonConnector = "connector"
	ReasonDeny      = "deny"
)

// Policy is the full set of rules for one launch, in the form the proxy
// sidecar loads. It holds names and hosts, never a value of a secret, and it
// depends on nothing but its Input, so the same Input gives the same bytes.
type Policy struct {
	Version int    `json:"version"`
	Agent   string `json:"agent"`
	// Unknown is what happens to a host that no rule names: "deny", "judge"
	// or "allow".
	Unknown string `json:"unknown"`
	Focus   string `json:"focus,omitempty"`
	// Focus is true when Focus was given to this one session with --focus. A reload that is
	// built from the config files has to keep that focus: the files do not hold it.
	FocusFromFlag bool `json:"focus_flag,omitempty"`
	// Allow is the inspected web traffic: the entries of allow, the presets
	// in it, and the hosts of the agent and of the MCP servers. A rule that
	// Deny covers entirely is not here.
	Allow []Rule `json:"allow"`
	// TCP is raw connections that are not inspected.
	TCP []TCPRule `json:"tcp"`
	// Deny is every entry of deny, presets written out. It always wins over
	// Allow and TCP, and is checked first. A rule with no port is for every
	// port.
	Deny []Rule `json:"deny"`
	// Credentials are the hosts that each variable's placeholder is swapped
	// at. They hold names and hosts only.
	Credentials []Credential `json:"credentials,omitempty"`
	Judge       *Judge       `json:"judge,omitempty"`
	// Git is the repository rules of [git], for Git over HTTPS. It is absent
	// when [git] is off. The decision service applies it before Allow, with
	// gitrules, so a preset such as @github does not go round it. It was added
	// to version 1 as an optional field: a policy without it still parses, and
	// an older reader refuses one that has it, which fails closed.
	Git []GitHost `json:"git,omitempty"`
	// AllowRuntimeSocket is true when the user allowed a container runtime
	// socket in the agent container.
	AllowRuntimeSocket bool `json:"allow_runtime_socket,omitempty"`

	// Warnings are for the launch to print. They are not part of the JSON.
	Warnings []string `json:"-"`
}

// Rule is a host that an entry of allow or deny names.
type Rule struct {
	Host     string `json:"host"`
	Wildcard bool   `json:"wildcard,omitempty"`
	// Port 0 is the web ports, 443 and 80, in Allow, and every port in Deny.
	Port int `json:"port,omitempty"`
	// Reasons are why the rule is here, sorted: "allow", "@npm", "agent",
	// "mcp" and "deny".
	Reasons []string `json:"reasons"`
}

// TCPRule is a raw connection to one host and port.
type TCPRule struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// IP is true when Host is an IPv4 address.
	IP bool `json:"ip,omitempty"`
}

// Credential is a variable and the hosts its real value goes to.
type Credential struct {
	Name  string   `json:"name"`
	Hosts []string `json:"hosts"`
}

// GitHost is one [[git.hosts]] entry in the policy. Its fields are those of
// gitrules.Host.
type GitHost struct {
	Host   string   `json:"host"`
	Port   int      `json:"port,omitempty"`
	Push   []string `json:"push,omitempty"`
	Fetch  []string `json:"fetch,omitempty"`
	Public bool     `json:"public,omitempty"`
}

// Judge is the endpoint that decides unknown hosts.
type Judge struct {
	URL       string  `json:"url"`
	Threshold float64 `json:"threshold"`
}

// AgentHosts is what Build needs to know about the agent's own hosts. It is
// the content of agent.Meta.Network, copied by the caller so this package
// does not import ccodolo's.
type AgentHosts struct {
	// Observed is false when nobody has watched the agent: Always is then
	// empty because it is not known.
	Observed   bool
	Always     []string
	Connectors []string
	// Undecided are contacted but refused until a session shows whether the
	// agent works without them. The user's own allow, a preset included, or an
	// mcp server, lets one through. Never are refused whatever the user allows.
	Undecided []string
	Never     []string
}

// MCPServer is a server of `mcp`, already resolved. Only a remote server has
// a URL. A local server has none and adds nothing.
type MCPServer struct {
	Name string
	URL  string
}

// Input is everything Build reads. The config package fills it in.
type Input struct {
	Agent string
	Hosts AgentHosts
	// Connectors is true when account_connectors allows at least one.
	Connectors bool
	// MCPServers are the servers in `mcp`.
	MCPServers []MCPServer

	Unknown          string
	Allow, TCP, Deny []string
	Focus            string
	// Focus is true when Focus came from --focus and not from the config.
	FocusFromFlag      bool
	AllowRuntimeSocket bool
	// Credentials maps a variable name to its hosts.
	Credentials map[string][]string
	JudgeURL    string
	// Git is the repository rules of [git], empty when [git] is off.
	Git gitrules.Rules
	// JudgeThreshold is 0 when unset, which means the default, 0.9.
	JudgeThreshold float64
}

// DefaultJudgeThreshold is the threshold of a judge that sets none.
const DefaultJudgeThreshold = 0.9

// Build works out the rules for one launch. It is pure: it reads no
// environment, no file and no network, and it changes nothing.
//
// deny always wins. An entry of deny removes the allow entries, tcp entries,
// preset members and MCP hosts that it covers, and it removes the hosts of the
// agent too. A user who denies a host that the agent needs gets a warning,
// because the agent will probably not work: the warnings are in
// Policy.Warnings. Deny is also kept whole in the policy, so that a deny that
// covers part of a wildcard, or one port, still takes effect.
//
// An error means the input is not valid. The config package has already
// checked that, so it is a safety net.
func Build(in Input) (Policy, error) {
	switch in.Unknown {
	case "deny", "judge", "allow":
	default:
		return Policy{}, fmt.Errorf(`unknown must be "deny", "judge" or "allow"`)
	}
	p := Policy{
		Version:            WireVersion,
		Agent:              in.Agent,
		Unknown:            in.Unknown,
		Focus:              in.Focus,
		FocusFromFlag:      in.FocusFromFlag && in.Focus != "",
		AllowRuntimeSocket: in.AllowRuntimeSocket,
		Allow:              []Rule{},
		TCP:                []TCPRule{},
		Deny:               []Rule{},
	}

	rules := newRuleSet()
	add := func(host string, wildcard bool, port int, reason string) {
		rules.add(Rule{Host: host, Wildcard: wildcard, Port: port}, reason)
	}
	expand := func(e Entry, into *ruleSet, reason string) {
		if e.Preset == "" {
			into.add(Rule{Host: e.Pattern.Host, Wildcard: e.Pattern.Wildcard, Port: e.Pattern.Port}, reason)
			return
		}
		for _, h := range presets[e.Preset] {
			into.add(Rule{Host: h}, "@"+e.Preset)
		}
	}

	for _, s := range in.Allow {
		e, err := ParseAllow(s)
		if err != nil {
			return Policy{}, err
		}
		expand(e, rules, ReasonAllow)
	}

	deny := newRuleSet()
	for _, s := range in.Deny {
		e, err := ParseDeny(s)
		if err != nil {
			return Policy{}, err
		}
		if e.Preset != "" {
			for _, h := range presets[e.Preset] {
				deny.add(Rule{Host: h}, "@"+e.Preset)
			}
			continue
		}
		deny.add(Rule{Host: e.Pattern.Host, Wildcard: e.Pattern.Wildcard, Port: e.Pattern.Port}, ReasonDeny)
	}
	for _, s := range in.MCPServers {
		if s.URL == "" {
			continue
		}
		host, port, err := urlHostPort(s.URL)
		if err != nil {
			p.Warnings = append(p.Warnings, fmt.Sprintf("mcp server %s has a url that is not an http or https URL with a host, so it gets no allow rule. A variable reference is not read. Add its host to allow", s.Name))
			continue
		}
		n, err := NormalizeHost(host)
		if err != nil || AddressLike(n) {
			p.Warnings = append(p.Warnings, fmt.Sprintf("mcp server %s is at an IP address or a name that is read as one. allow cannot inspect it: put it in tcp as \"address:port\"", s.Name))
			continue
		}
		add(n, false, port, ReasonMCP)
	}

	// What the user named, before the agent's hosts are added: an undecided
	// host of the agent is let through when one of these covers it.
	userNamed := func(host string) bool {
		for k := range rules.byKey {
			if Pattern(k).Matches(host, 443) {
				return true
			}
		}
		return false
	}

	// The agent's own hosts, and the connector hosts when a connector is on.
	// Hosts it must not reach are denied, whatever unknown is: the connector
	// host when no connector is allowed, the ones that are never allowed, and
	// the undecided ones unless the user named them.
	refuse := func(h string, why string, userWins bool) error {
		host, err := NormalizeHost(h)
		if err != nil {
			return fmt.Errorf("a host of the agent %s is not valid", in.Agent)
		}
		if userNamed(host) {
			if userWins {
				return nil
			}
			p.Warnings = append(p.Warnings, fmt.Sprintf("you allowed %s, but %s %s, so it stays denied", host, in.Agent, why))
		}
		deny.add(Rule{Host: host}, ReasonAgent)
		return nil
	}
	for _, h := range in.Hosts.Always {
		host, err := NormalizeHost(h)
		if err != nil {
			return Policy{}, fmt.Errorf("a host of the agent %s is not valid", in.Agent)
		}
		add(host, false, 0, ReasonAgent)
	}
	for _, h := range in.Hosts.Connectors {
		if in.Connectors {
			host, err := NormalizeHost(h)
			if err != nil {
				return Policy{}, fmt.Errorf("a host of the agent %s is not valid", in.Agent)
			}
			add(host, false, 0, ReasonAgent)
			add(host, false, 0, ReasonConnector)
		} else if err := refuse(h, "reaches it only for account connectors, and none is allowed", false); err != nil {
			return Policy{}, err
		}
	}
	for _, h := range in.Hosts.Never {
		if err := refuse(h, "never needs it", false); err != nil {
			return Policy{}, err
		}
	}
	for _, h := range in.Hosts.Undecided {
		if err := refuse(h, "", true); err != nil {
			return Policy{}, err
		}
	}
	if !in.Hosts.Observed {
		p.Warnings = append(p.Warnings, UnobservedWarning(in.Agent))
	}
	p.Deny = deny.list()

	// deny wins. Drop what it covers entirely, and say so when it drops
	// something the user asked for by naming the agent or a server.
	var kept []Rule
	for _, r := range rules.list() {
		if denied, by := coveredBy(r, p.Deny); denied {
			if slices.ContainsFunc(r.Reasons, func(s string) bool { return s == ReasonAgent || s == ReasonMCP }) {
				what := "the agent " + in.Agent + " needs"
				if !slices.Contains(r.Reasons, ReasonAgent) {
					what = "an MCP server in mcp uses"
				}
				p.Warnings = append(p.Warnings, fmt.Sprintf("you denied %s, which %s (deny entry %s). It will probably not work", r.pattern(), what, by))
			}
			continue
		}
		kept = append(kept, r)
	}
	p.Allow = kept
	if p.Allow == nil {
		p.Allow = []Rule{}
	}

	seenTCP := make(map[TCPEntry]bool)
	for _, s := range in.TCP {
		t, err := ParseTCP(s)
		if err != nil {
			return Policy{}, err
		}
		if seenTCP[t] {
			continue
		}
		seenTCP[t] = true
		if denied, _ := coveredBy(Rule{Host: t.Host, Port: t.Port}, p.Deny); denied {
			continue
		}
		p.TCP = append(p.TCP, TCPRule(t))
	}
	sort.Slice(p.TCP, func(i, j int) bool {
		if p.TCP[i].Host != p.TCP[j].Host {
			return p.TCP[i].Host < p.TCP[j].Host
		}
		return p.TCP[i].Port < p.TCP[j].Port
	})

	for _, name := range sortedKeys(in.Credentials) {
		c := Credential{Name: name}
		for _, h := range in.Credentials[name] {
			host, err := ParseCredentialHost(h)
			if err != nil {
				return Policy{}, fmt.Errorf("credentials %s: %w", name, err)
			}
			c.Hosts = append(c.Hosts, host)
		}
		sort.Strings(c.Hosts)
		c.Hosts = slices.Compact(c.Hosts)
		p.Credentials = append(p.Credentials, c)
	}

	for _, h := range in.Git {
		p.Git = append(p.Git, GitHost{Host: h.Name, Port: h.Port, Push: slices.Clone(h.Push), Fetch: slices.Clone(h.Fetch), Public: h.Public})
	}

	if in.JudgeURL != "" || in.Unknown == "judge" {
		t := in.JudgeThreshold
		if t == 0 {
			t = DefaultJudgeThreshold
		}
		p.Judge = &Judge{URL: in.JudgeURL, Threshold: t}
	}
	return p, nil
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// urlHostPort returns the host of a URL, and its port when it is not the
// default of its scheme (0 then). It never puts the URL in an error: a URL can
// hold a token.
func urlHostPort(raw string) (string, int, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", 0, fmt.Errorf("the url is not an http or https URL with a host")
	}
	port := 0
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", 0, fmt.Errorf("the url has an invalid port")
		}
		if (u.Scheme != "https" || n != 443) && (u.Scheme != "http" || n != 80) {
			port = n
		}
	}
	return u.Hostname(), port, nil
}

// ruleSet collects rules and the reasons for each.
// ruleKey is a Rule without its reasons, which makes it comparable.
type ruleKey struct {
	Host     string
	Wildcard bool
	Port     int
}

type ruleSet struct {
	byKey map[ruleKey]map[string]bool
}

func newRuleSet() *ruleSet { return &ruleSet{byKey: make(map[ruleKey]map[string]bool)} }

func (s *ruleSet) add(r Rule, reason string) {
	k := ruleKey{r.Host, r.Wildcard, r.Port}
	if s.byKey[k] == nil {
		s.byKey[k] = make(map[string]bool)
	}
	s.byKey[k][reason] = true
}

// list returns the rules sorted by host, then wildcard (exact first), then
// port, each with its reasons sorted.
func (s *ruleSet) list() []Rule {
	out := make([]Rule, 0, len(s.byKey))
	for k, reasons := range s.byKey {
		out = append(out, Rule{Host: k.Host, Wildcard: k.Wildcard, Port: k.Port, Reasons: sortedKeys(reasons)})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Host != b.Host {
			return a.Host < b.Host
		}
		if a.Wildcard != b.Wildcard {
			return !a.Wildcard
		}
		return a.Port < b.Port
	})
	if len(out) == 0 {
		return []Rule{}
	}
	return out
}

func (r Rule) patternOf() Pattern {
	return Pattern{Host: r.Host, Wildcard: r.Wildcard, Port: r.Port}
}

func (r Rule) pattern() string { return r.patternOf().String() }

// coveredBy reports whether one deny rule covers x entirely, and which.
func coveredBy(x Rule, deny []Rule) (bool, string) {
	for _, d := range deny {
		if d.patternOf().Covers(x.patternOf()) {
			return true, d.pattern()
		}
	}
	return false, ""
}

// Denied reports whether an entry of deny names host at port. host must be in
// the form NormalizeHost returns. The decision service checks this first.
func (p *Policy) Denied(host string, port int) bool {
	return slices.ContainsFunc(p.Deny, func(r Rule) bool { return r.patternOf().MatchesDeny(host, port) })
}

// Allowed reports whether the policy lets host at port through as inspected web
// traffic, after deny. It is true for the rules in Allow only: unknown is
// for the caller. host must be in the form NormalizeHost returns.
func (p *Policy) Allowed(host string, port int) (Rule, bool) {
	if p.Denied(host, port) {
		return Rule{}, false
	}
	for _, r := range p.Allow {
		if r.patternOf().Matches(host, port) {
			return r, true
		}
	}
	return Rule{}, false
}

// AllowedTCP reports whether host and port is a raw connection that the policy
// allows, after deny.
func (p *Policy) AllowedTCP(host string, port int) bool {
	if p.Denied(host, port) {
		return false
	}
	return slices.ContainsFunc(p.TCP, func(t TCPRule) bool { return t.Host == host && t.Port == port })
}

// AllowsHost reports whether any inspected rule allows host on any port.
func (p *Policy) AllowsHost(host string) bool {
	for _, r := range p.Allow {
		if r.patternOf().allowsHost(host) && !p.Denied(host, firstPort(r)) {
			return true
		}
	}
	return false
}

func firstPort(r Rule) int {
	if r.Port == 0 {
		return 443
	}
	return r.Port
}

// Marshal returns the JSON of the policy, indented and ending in a newline, so
// the same policy is always the same bytes.
func (p Policy) Marshal() ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ParsePolicy reads the JSON that Marshal wrote. It refuses another version.
func ParsePolicy(data []byte) (Policy, error) {
	var p Policy
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&p); err != nil {
		return Policy{}, fmt.Errorf("reading the network policy: %w", err)
	}
	if p.Version != WireVersion {
		return Policy{}, fmt.Errorf("the network policy is version %d, and this program reads version %d", p.Version, WireVersion)
	}
	return p, nil
}

// GitRules returns the repository rules of the policy in the form the git
// gateway uses, so the HTTPS check and the SSH check run the same code.
func (p *Policy) GitRules() gitrules.Rules {
	if len(p.Git) == 0 {
		return nil
	}
	rules := make(gitrules.Rules, 0, len(p.Git))
	for _, h := range p.Git {
		rules = append(rules, gitrules.Host{Name: h.Host, Port: h.Port, Push: h.Push, Fetch: h.Fetch, Public: h.Public})
	}
	return rules
}

// Digest is a short name for the policy: the first 16 hex digits of the SHA-256
// of its JSON. The proxy stamps it on each line of its log, and `ccodolo net
// status` compares the digest of the saved rules with the one each running
// proxy has loaded. Warnings are not part of the JSON, so they are not part of
// it. A policy that is parsed and marshalled again has the same digest.
func (p Policy) Digest() string {
	b, err := p.Marshal()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// UnobservedWarning is the warning of an agent whose hosts nobody has watched.
// The launch replaces it with one message that also says which steps were not
// run, so it needs the text to find it.
func UnobservedWarning(agent string) string {
	return fmt.Sprintf("the hosts that %s contacts have not been observed, so none is allowed for it. It probably cannot reach its model provider: add the hosts to allow", agent)
}
