package config

import (
	"fmt"
	"maps"
	"net/url"
	"slices"
	"sort"
	"strings"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxymem"
)

// NetworkConfig is the [network] section: which hosts the agent's container
// may reach. Nothing here is enforced yet: see NetworkEnabled.
//
// A nil *NetworkConfig means the section is absent, and Save then writes
// nothing for it. Every field is unset until a file sets it, so Merge can tell
// a project that leaves a value alone from one that changes it.
type NetworkConfig struct {
	// Enabled is only useful as false, to turn a global section off for a
	// project. Nil and true are the same.
	Enabled *bool `toml:"enabled,omitempty"`

	// Unknown is the switch: what happens to a host that no rule names. It is
	// "deny", "judge" or "allow".
	Unknown string `toml:"unknown,omitempty"`

	// Allow is web traffic, which is inspected. TCP is raw connections, which
	// are not. Deny wins over both. The forms are in netpolicy.ParseAllow and
	// netpolicy.ParseTCP.
	Allow []string `toml:"allow,omitempty"`
	TCP   []string `toml:"tcp,omitempty"`
	Deny  []string `toml:"deny,omitempty"`

	// AllowRuntimeSocket lets the agent container mount a container runtime
	// socket, which is a way out of the limits. Nil means false.
	AllowRuntimeSocket *bool `toml:"allow_runtime_socket,omitempty"`

	// Credentials maps a variable name to the hosts its real value is sent
	// to. The agent gets a placeholder. The map holds names and hosts, never
	// a value.
	Credentials map[string][]string `toml:"credentials,omitempty"`

	// Purpose says what the session is for. The judge needs it.
	// Blocklists are HTTPS URLs of lists of bad sites and repositories. They do not
	// turn the section on: with [network] off they apply to Git alone. See
	// internal/blocklist for the formats.
	Blocklists []string `toml:"blocklists,omitempty"`

	Purpose string `toml:"purpose,omitempty"`

	// ProxyImage names where the proxy sidecar image comes from. It does not
	// turn the section on.
	ProxyImage string `toml:"proxy_image,omitempty"`

	// ProxyMemory is the memory limit of the proxy sidecar, in the form of the top level
	// memory key. Empty means the default, which is worked out from the proxy's limits
	// (proxymem.DefaultMiB). It does not turn the section on.
	ProxyMemory string `toml:"proxy_memory,omitempty"`

	// MaxConnections is the most connections open at once through the proxy's
	// listeners for inspected traffic. 0 means the default, proxymem.DefaultConns.
	// The proxy's memory is worked out from it unless proxy_memory is set. It does
	// not turn the section on.
	MaxConnections int `toml:"max_connections,omitempty"`

	Judge *NetworkJudge `toml:"judge,omitempty"`
}

// Connections returns max_connections, or 0 when it is not set. It is safe on a nil
// section.
func (n *NetworkConfig) Connections() int {
	if n == nil {
		return 0
	}
	return n.MaxConnections
}

// NetworkJudge is the [network.judge] table.
type NetworkJudge struct {
	URL string `toml:"url,omitempty"`
	// Threshold is over 0 and up to 1. Nil means DefaultJudgeThreshold.
	Threshold *float64 `toml:"threshold,omitempty"`
	// Key is the NAME of a variable that holds the judge's key, in [secrets] or in the
	// environment of the shell that runs ccodolo. It is a name and never a value. The key goes
	// to the proxy sidecar only, which sends it to the judge as a bearer token, and the agent
	// never gets it. Empty means the judge needs no key.
	Key string `toml:"key,omitempty"`
}

// DefaultJudgeThreshold is the threshold of a judge that sets none.
const DefaultJudgeThreshold = netpolicy.DefaultJudgeThreshold

// NetworkEnabled reports whether the [network] section is on: it has
// unknown, and has not been turned off with enabled = false.
func (cfg *Config) NetworkEnabled() bool {
	return cfg.Network.On()
}

// On is NetworkEnabled for the section. It is safe on a nil section.
func (n *NetworkConfig) On() bool {
	return n != nil && n.Unknown != "" && (n.Enabled == nil || *n.Enabled)
}

// BlocklistSources returns the lists in blocklists. It is safe on a nil section.
// Having them does not turn [network] on: see the launch.
func (n *NetworkConfig) BlocklistSources() []string {
	if n == nil {
		return nil
	}
	return slices.Clone(n.Blocklists)
}

// RuntimeSocketAllowed reports whether allow_runtime_socket is true.
func (n *NetworkConfig) RuntimeSocketAllowed() bool {
	return n != nil && n.AllowRuntimeSocket != nil && *n.AllowRuntimeSocket
}

// JudgeThreshold returns the threshold of the judge, 0.9 when none is set.
func (n *NetworkConfig) JudgeThreshold() float64 {
	if n == nil || n.Judge == nil || n.Judge.Threshold == nil {
		return DefaultJudgeThreshold
	}
	return *n.Judge.Threshold
}

// CredentialNames returns the variable names in [network.credentials], sorted.
// It is safe on a nil section.
func (n *NetworkConfig) CredentialNames() []string {
	if n == nil {
		return nil
	}
	return slices.Sorted(maps.Keys(n.Credentials))
}

// MissingCredentialValues returns, sorted, the names for which hasValue is
// false. hasValue says whether a name has a value that is set and not empty:
// the caller looks that up, in the secrets it fetched and then in the
// environment, so this function sees names and never a value. A launch with
// [network.credentials] stops when any is missing: CheckCredentialValues.
func MissingCredentialValues(names []string, hasValue func(name string) bool) []string {
	var missing []string
	for _, name := range names {
		if !hasValue(name) {
			missing = append(missing, name)
		}
	}
	sort.Strings(missing)
	return slices.Compact(missing)
}

// CheckCredentialValues returns an error that names each variable of
// [network.credentials] that has no value, or nil. The message holds names
// only. See MissingCredentialValues.
func CheckCredentialValues(names []string, hasValue func(name string) bool) error {
	missing := MissingCredentialValues(names, hasValue)
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("[network.credentials] names %s, which has no value or an empty one. Set each in [secrets], or in the environment of the shell that runs ccodolo, or remove it from [network.credentials]", strings.Join(missing, ", "))
}

// NetworkOrigins records which config file each [network] value came from.
// Merge fills it in. It is never saved.
type NetworkOrigins struct {
	// Fields is keyed by TOML key: "unknown", "purpose", "enabled" and so on,
	// and "judge.url" and "judge.threshold".
	Fields map[string]StepOrigin
	// Allow, TCP and Deny run parallel to the lists of the merged section. An
	// entry that both files list is marked global.
	Allow, TCP, Deny []StepOrigin
	// Blocklists runs parallel to the merged blocklists.
	Blocklists []StepOrigin
	// Credentials is keyed by variable name.
	Credentials map[string]StepOrigin
	// RemovedCredentials holds the global hosts of each credential that the
	// project removed with an empty list, for dump.
	RemovedCredentials map[string][]string
	// Passthrough and Environment record the file of each passthrough_vars
	// entry and [environment] key, so that a clash with a credential can name
	// both files.
	Passthrough, Environment map[string]StepOrigin
}

// NetworkOrigin returns the file that [network] key came from, project when
// origins were never filled in: see CustomStepOrigin.
func (cfg *Config) NetworkOrigin(key string) StepOrigin {
	if cfg.NetworkOrigins != nil {
		if o, ok := cfg.NetworkOrigins.Fields[key]; ok {
			return o
		}
	}
	return OriginProject
}

func listOrigin(origins []StepOrigin, i int) StepOrigin {
	if i < 0 || i >= len(origins) {
		return OriginProject
	}
	return origins[i]
}

// NetworkListOrigin returns the file of entry i of allow ("allow"), tcp or
// deny in the merged section.
func (cfg *Config) NetworkListOrigin(list string, i int) StepOrigin {
	if cfg.NetworkOrigins == nil {
		return OriginProject
	}
	switch list {
	case "allow":
		return listOrigin(cfg.NetworkOrigins.Allow, i)
	case "tcp":
		return listOrigin(cfg.NetworkOrigins.TCP, i)
	case "blocklists":
		return listOrigin(cfg.NetworkOrigins.Blocklists, i)
	default:
		return listOrigin(cfg.NetworkOrigins.Deny, i)
	}
}

// NetworkCredentialOrigin returns the file that decided the hosts of a
// credential.
func (cfg *Config) NetworkCredentialOrigin(name string) StepOrigin {
	if cfg.NetworkOrigins != nil {
		if o, ok := cfg.NetworkOrigins.Credentials[name]; ok {
			return o
		}
	}
	return OriginProject
}

// entryKey is how two entries of a list are compared, so that "Docs.Example.com."
// and "docs.example.com" are one. An entry that does not parse compares as
// written.
func entryKey(list, s string) string {
	switch list {
	case "blocklists":
		// The scheme and the host are not case sensitive, and the path and the query are: Bad.txt and
		// bad.txt are two files, and a merge must not drop one for the other.
		if u, err := url.Parse(s); err == nil && u.Host != "" {
			u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
			return u.String()
		}
		return s
	case "tcp":
		if e, err := netpolicy.ParseTCP(s); err == nil {
			return e.String()
		}
	case "deny":
		if e, err := netpolicy.ParseDeny(s); err == nil {
			return e.String()
		}
	default:
		if e, err := netpolicy.ParseAllow(s); err == nil {
			return e.String()
		}
	}
	return s
}

// mergeNetwork combines the two [network] sections. A single value comes from
// the project when it sets one, else from the global file. allow, tcp and deny
// are unions. Credentials merge by name, and the project's hosts replace the
// global ones. deny wins over allow and tcp when the policy is built, not
// here: the merge keeps every entry, so a dump shows what each file said.
//
// The result shares nothing with its inputs. It is nil when both are nil, so a
// config without [network] stays without one.
func mergeNetwork(global, project *Config) (*NetworkConfig, *NetworkOrigins) {
	if global.Network == nil && project.Network == nil {
		return nil, nil
	}
	g, p := global.Network, project.Network
	if g == nil {
		g = &NetworkConfig{}
	}
	if p == nil {
		p = &NetworkConfig{}
	}
	m := &NetworkConfig{}
	o := &NetworkOrigins{Fields: make(map[string]StepOrigin)}

	str := func(field string, dst *string, gv, pv string) {
		switch {
		case pv != "":
			*dst, o.Fields[field] = pv, OriginProject
		case gv != "":
			*dst, o.Fields[field] = gv, OriginGlobal
		}
	}
	num := func(field string, dst *int, gv, pv int) {
		switch {
		case pv != 0:
			*dst, o.Fields[field] = pv, OriginProject
		case gv != 0:
			*dst, o.Fields[field] = gv, OriginGlobal
		}
	}
	flag := func(field string, dst **bool, gv, pv *bool) {
		switch {
		case pv != nil:
			v := *pv
			*dst, o.Fields[field] = &v, OriginProject
		case gv != nil:
			v := *gv
			*dst, o.Fields[field] = &v, OriginGlobal
		}
	}
	str("unknown", &m.Unknown, g.Unknown, p.Unknown)
	str("purpose", &m.Purpose, g.Purpose, p.Purpose)
	str("proxy_image", &m.ProxyImage, g.ProxyImage, p.ProxyImage)
	str("proxy_memory", &m.ProxyMemory, g.ProxyMemory, p.ProxyMemory)
	num("max_connections", &m.MaxConnections, g.MaxConnections, p.MaxConnections)
	flag("enabled", &m.Enabled, g.Enabled, p.Enabled)
	flag("allow_runtime_socket", &m.AllowRuntimeSocket, g.AllowRuntimeSocket, p.AllowRuntimeSocket)

	union := func(list string, dst *[]string, origins *[]StepOrigin, gl, pl []string) {
		seen := make(map[string]bool)
		for _, e := range gl {
			if k := entryKey(list, e); !seen[k] {
				seen[k] = true
				*dst, *origins = append(*dst, e), append(*origins, OriginGlobal)
			}
		}
		for _, e := range pl {
			if k := entryKey(list, e); !seen[k] {
				seen[k] = true
				*dst, *origins = append(*dst, e), append(*origins, OriginProject)
			}
		}
	}
	union("allow", &m.Allow, &o.Allow, g.Allow, p.Allow)
	union("tcp", &m.TCP, &o.TCP, g.TCP, p.TCP)
	union("deny", &m.Deny, &o.Deny, g.Deny, p.Deny)
	union("blocklists", &m.Blocklists, &o.Blocklists, g.Blocklists, p.Blocklists)

	if len(g.Credentials)+len(p.Credentials) > 0 {
		m.Credentials = make(map[string][]string)
		o.Credentials = make(map[string]StepOrigin)
		for name, hosts := range g.Credentials {
			m.Credentials[name], o.Credentials[name] = slices.Clone(hosts), OriginGlobal
		}
		for name, hosts := range p.Credentials {
			if len(hosts) == 0 && len(g.Credentials[name]) > 0 {
				// The project removes the global credential.
				delete(m.Credentials, name)
				delete(o.Credentials, name)
				if o.RemovedCredentials == nil {
					o.RemovedCredentials = make(map[string][]string)
				}
				o.RemovedCredentials[name] = slices.Clone(g.Credentials[name])
				continue
			}
			m.Credentials[name], o.Credentials[name] = slices.Clone(hosts), OriginProject
		}
		if len(m.Credentials) == 0 {
			m.Credentials, o.Credentials = nil, nil
		}
	}

	if g.Judge != nil || p.Judge != nil {
		m.Judge = &NetworkJudge{}
		gj, pj := g.Judge, p.Judge
		if gj == nil {
			gj = &NetworkJudge{}
		}
		if pj == nil {
			pj = &NetworkJudge{}
		}
		str("judge.url", &m.Judge.URL, gj.URL, pj.URL)
		str("judge.key", &m.Judge.Key, gj.Key, pj.Key)
		switch {
		case pj.Threshold != nil:
			v := *pj.Threshold
			m.Judge.Threshold, o.Fields["judge.threshold"] = &v, OriginProject
		case gj.Threshold != nil:
			v := *gj.Threshold
			m.Judge.Threshold, o.Fields["judge.threshold"] = &v, OriginGlobal
		}
	}

	// The files of the variables that a credential could clash with.
	o.Passthrough = make(map[string]StepOrigin)
	for _, name := range project.PassthroughVars {
		o.Passthrough[name] = OriginProject
	}
	for _, name := range global.PassthroughVars {
		o.Passthrough[name] = OriginGlobal
	}
	o.Environment = make(map[string]StepOrigin)
	for name := range global.Environment {
		o.Environment[name] = OriginGlobal
	}
	for name := range project.Environment {
		o.Environment[name] = OriginProject
	}
	return m, o
}

// validateNetwork holds the checks that are true of one file, so it is safe on
// a project only config. It is also run on the merged section, so it holds
// nothing that a union of two valid files could break: the check that a file
// does not list the same entry in allow and deny is in validateNetworkFile. The
// checks that need both files are in validateNetworkMerged.
//
// Nothing here puts a URL, an image reference or a value of a secret in an
// error.
func validateNetwork(n *NetworkConfig) error {
	if n == nil {
		return nil
	}
	switch n.Unknown {
	case "", "deny", "judge", "allow":
	default:
		return fmt.Errorf(`invalid [network] unknown %q: use "deny", "judge" or "allow"`, n.Unknown)
	}
	for _, e := range n.Allow {
		if _, err := netpolicy.ParseAllow(e); err != nil {
			return fmt.Errorf("[network] %w", err)
		}
	}
	for _, e := range n.TCP {
		if _, err := netpolicy.ParseTCP(e); err != nil {
			return fmt.Errorf("[network] %w", err)
		}
	}
	for _, e := range n.Deny {
		if _, err := netpolicy.ParseDeny(e); err != nil {
			return fmt.Errorf("[network] %w", err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(n.Credentials)) {
		if !envVarNameRegexp.MatchString(name) {
			return fmt.Errorf("invalid name in [network.credentials]: a name is a variable name, such as GH_TOKEN, and must match [A-Za-z_][A-Za-z0-9_]*. The name is not shown, in case it is a pasted value. Put the value in [secrets], and only its name here")
		}
		if IsAWSSigningVar(name) {
			return fmt.Errorf("[network.credentials] cannot hold %s: AWS tools sign each request with it and do not send it, so a placeholder cannot stand in for it. To have the proxy sign AWS requests, fetch AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY from [secrets] and leave them out of [network.credentials]. A session token (AWS_SESSION_TOKEN, from SSO or an assumed role) cannot be held. Other AWS names, such as AWS_BEARER_TOKEN_BEDROCK, which is sent as a bearer token, are fine", name)
		}
		// An empty list is checked with both files: a project can use one to
		// remove a global credential. See checkEmptyCredentials.
		for _, h := range n.Credentials[name] {
			if _, err := netpolicy.ParseCredentialHost(h); err != nil {
				return fmt.Errorf("[network.credentials] %s: %w", name, err)
			}
		}
	}
	if len(n.Blocklists) > blocklist.MaxSources {
		return fmt.Errorf("[network] blocklists names %d lists, and the most is %d", len(n.Blocklists), blocklist.MaxSources)
	}
	for i, s := range n.Blocklists {
		if _, err := blocklist.ParseSource(s); err != nil {
			return fmt.Errorf("invalid [network] blocklists entry %d: %w. The value is not shown", i+1, err)
		}
	}
	if n.ProxyImage != "" && !validImageRef(n.ProxyImage) {
		return fmt.Errorf("invalid [network] proxy_image: use an image reference, such as \"registry.example.com:5000/path/name\", with an optional :tag and @sha256:digest. The value is not shown")
	}
	if n.ProxyMemory != "" {
		if err := validateProxyMemory(n.ProxyMemory); err != nil {
			return err
		}
	}
	if n.MaxConnections != 0 {
		if err := validateMaxConnections(n.MaxConnections); err != nil {
			return err
		}
	}
	if strings.IndexFunc(n.Purpose, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return fmt.Errorf("invalid [network] purpose: it cannot hold a newline or a control character")
	}
	if len(n.Purpose) > 2000 {
		return fmt.Errorf("invalid [network] purpose: it is longer than 2000 bytes")
	}
	if j := n.Judge; j != nil {
		if j.URL != "" {
			if err := validateJudgeURL(j.URL); err != nil {
				return err
			}
		}
		if t := j.Threshold; t != nil && !(*t > 0 && *t <= 1) {
			return fmt.Errorf("invalid [network.judge] threshold %v: it must be over 0 and up to 1", *t)
		}
		if j.Key != "" && !envVarNameRegexp.MatchString(j.Key) {
			return fmt.Errorf("invalid [network.judge] key: it is the NAME of a variable, such as JUDGE_API_KEY, and must match [A-Za-z_][A-Za-z0-9_]*. The value is not shown, in case it is a pasted key. Put the key in [secrets], and only its name here")
		}
	}
	return nil
}

// validateJudgeURL checks the URL of the judge. A URL can hold a user name and
// a token, so no message repeats it.
func validateJudgeURL(raw string) error {
	const (
		shape = "invalid [network.judge] url: use an http or https URL with a host, such as \"http://host.docker.internal:8000\". The value is not shown"
	)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return fmt.Errorf("%s", shape)
	}
	if u.User != nil || strings.ContainsAny(raw, "?#") {
		return fmt.Errorf("invalid [network.judge] url: it has a user name, a password, a query or a fragment, and a key can be in any of them. A URL is a place, and nothing secret goes in it. A key for the judge goes in [secrets] or the environment, and its name in [network.judge] key. The value is not shown")
	}
	if p := u.Port(); p != "" {
		if _, err := netpolicy.ParsePort(p); err != nil {
			return fmt.Errorf("%s", shape)
		}
	}
	return nil
}

// validateNetworkFile holds the checks that are true of one file and that a
// merge would hide or break: the same entry in allow and deny of one file is a
// mistake, though a project may deny what the global file allows. Call it
// through ValidateNetworkFiles.
func validateNetworkFile(n *NetworkConfig) error {
	if n == nil {
		return nil
	}
	deny := make(map[string]bool)
	var denyEntries []netpolicy.Entry
	for _, e := range n.Deny {
		if p, err := netpolicy.ParseDeny(e); err == nil {
			deny[p.String()] = true
			denyEntries = append(denyEntries, p)
		}
	}
	for _, e := range n.Allow {
		if p, err := netpolicy.ParseAllow(e); err == nil && deny[p.String()] {
			return fmt.Errorf("[network] has %q in allow and in deny. deny always wins, so the entry in allow does nothing: remove one of them", e)
		}
	}
	for _, e := range n.TCP {
		t, err := netpolicy.ParseTCP(e)
		if err != nil {
			continue
		}
		for _, d := range denyEntries {
			if d.Preset == "" && d.Pattern.Covers(netpolicy.Pattern{Host: t.Host, Port: t.Port}) {
				return fmt.Errorf("[network] has %q in tcp, and deny has %q, which refuses it. deny always wins, so the entry in tcp does nothing: remove one of them", e, d.String())
			}
		}
	}
	return nil
}

// ValidateNetworkFiles runs the checks for one file on each of the global and
// project [network] sections, before they are merged. Merging cannot tell that
// one file lists the same entry in allow and deny, so only this sees it. Call
// it wherever both files are loaded.
func ValidateNetworkFiles(global, project *Config) error {
	for _, f := range []struct {
		label string
		cfg   *Config
	}{{"global config", global}, {"project config", project}} {
		if err := validateNetwork(f.cfg.Network); err != nil {
			return fmt.Errorf("%s: %w", f.label, err)
		}
		if err := validateNetworkFile(f.cfg.Network); err != nil {
			return fmt.Errorf("%s: %w", f.label, err)
		}
	}
	if err := checkEmptyCredentials(global.Network, project.Network); err != nil {
		return err
	}
	return nil
}

// NetworkInput returns what netpolicy.Build reads for the config: the rules, the
// agent's hosts, and the remote servers in `mcp`, already resolved. It reads
// nothing from the environment and no file. A server that `mcp` names and that
// has no definition (github-mcp-server, Copilot's own) adds nothing.
func (cfg *Config) NetworkInput() (netpolicy.Input, error) {
	a := cfg.Agent
	if a == "" {
		a = "claude" // the default a launch applies
	}
	parsed, err := agent.Parse(a)
	if err != nil {
		return netpolicy.Input{}, err
	}
	meta, err := agent.Get(parsed)
	if err != nil {
		return netpolicy.Input{}, err
	}
	n := cfg.Network
	if n == nil {
		n = &NetworkConfig{}
	}
	in := netpolicy.Input{
		Agent: a,
		Hosts: netpolicy.AgentHosts{
			Observed:   meta.Network.Observed,
			Always:     slices.Clone(meta.Network.Always),
			Connectors: slices.Clone(meta.Network.Connectors),
			Undecided:  slices.Clone(meta.Network.Undecided),
			Never:      slices.Clone(meta.Network.Never),
		},
		Connectors:         cfg.AccountConnectors.IsAll() || len(cfg.AccountConnectors.List()) > 0,
		Unknown:            n.Unknown,
		Allow:              slices.Clone(n.Allow),
		TCP:                slices.Clone(n.TCP),
		Deny:               slices.Clone(n.Deny),
		Purpose:            n.Purpose,
		AllowRuntimeSocket: n.RuntimeSocketAllowed(),
		Credentials:        make(map[string][]string, len(n.Credentials)),
	}
	for name, hosts := range n.Credentials {
		in.Credentials[name] = slices.Clone(hosts)
	}
	if cfg.GitEnabled() {
		in.Git = cfg.Git.Rules()
	}
	if n.Judge != nil {
		in.JudgeURL = n.Judge.URL
		if n.Judge.Threshold != nil {
			in.JudgeThreshold = *n.Judge.Threshold
		}
	}
	for _, name := range cfg.MCP {
		if name == GitHubMCPServer {
			continue
		}
		if s, ok := cfg.MCPServers[name]; ok {
			in.MCPServers = append(in.MCPServers, netpolicy.MCPServer{Name: name, URL: s.URL})
		}
	}
	return in, nil
}

// validateNetworkMerged checks what a launch will use. A section that is
// turned off needs nothing more.
func validateNetworkMerged(cfg *Config) error {
	n := cfg.Network
	if n == nil || (n.Enabled != nil && !*n.Enabled) {
		return nil
	}
	if n.Unknown == "" {
		var set []string
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"allow", len(n.Allow) > 0},
			{"tcp", len(n.TCP) > 0},
			{"deny", len(n.Deny) > 0},
			{"allow_runtime_socket", n.AllowRuntimeSocket != nil},
			{"credentials", len(n.Credentials) > 0},
			{"purpose", n.Purpose != ""},
			{"judge", n.Judge != nil},
			// blocklists is not here, on purpose: it does not turn [network] on, so it needs no
			// unknown. With [network] off it applies to Git alone.
		} {
			if f.set {
				set = append(set, f.name)
			}
		}
		if len(set) > 0 {
			return fmt.Errorf(`[network] sets %s but has no unknown, so nothing would be limited. Set unknown = "deny", "judge" or "allow", or remove these settings, or set enabled = false`, strings.Join(set, ", "))
		}
		return nil
	}
	if n.Unknown == "judge" {
		if n.Judge == nil || n.Judge.URL == "" {
			return fmt.Errorf(`[network] has unknown = "judge" but no [network.judge] url: set url to the endpoint of your judge, or use unknown = "deny"`)
		}
		if n.Purpose == "" {
			return fmt.Errorf(`[network] has unknown = "judge" but no purpose: the judge compares each request with it. Set purpose = "what this session is for"`)
		}
	}

	// A host in tcp is not also in allow: the entry in allow would inspect
	// what tcp passes through, or the other way round.
	allow := make(map[string]string)
	for _, e := range n.Allow {
		if p, err := netpolicy.ParseAllow(e); err == nil && p.Preset == "" && !p.Pattern.Wildcard {
			allow[hostPort(p.Pattern)] = e
		}
	}
	for _, e := range n.TCP {
		if t, err := netpolicy.ParseTCP(e); err == nil {
			if a, ok := allow[t.String()]; ok {
				return fmt.Errorf("[network] has %q in tcp and %q in allow. Raw connections and inspected traffic are different: keep one", e, a)
			}
		}
	}

	if err := checkEmptyCredentials(nil, n); err != nil {
		return err
	}
	if err := validateCredentialClashes(cfg); err != nil {
		return err
	}
	if err := validateJudgeKeyClash(cfg); err != nil {
		return err
	}
	// Build runs whether or not there is a credential, so that what it
	// refuses does not depend on one. What it only warns about, an mcp url
	// that gives no host, does not stop anything.
	in, err := cfg.NetworkInput()
	if err != nil {
		return err
	}
	policy, err := netpolicy.Build(in)
	if err != nil {
		return fmt.Errorf("[network] %w", err)
	}
	for _, name := range n.CredentialNames() {
		for _, h := range n.Credentials[name] {
			host, err := netpolicy.ParseCredentialHost(h)
			if err != nil {
				return fmt.Errorf("[network.credentials] %s: %w", name, err)
			}
			if !policy.AllowsHost(host) {
				return fmt.Errorf("[network.credentials] %s names %s, which allow does not cover. Add the host to allow (or a preset that has it), and take it out of deny, or remove it from the credential", name, host)
			}
		}
	}
	return nil
}

// hostPort writes a pattern's host and port the way a tcp entry would, 443
// when it has none, so that an entry of tcp can be compared with one of allow.
func hostPort(p netpolicy.Pattern) string {
	if p.Port == 0 {
		p.Port = 443
	}
	return p.String()
}

// validateCredentialClashes stops the launch when a name in
// [network.credentials] is also in passthrough_vars or [environment]: one asks
// for the real value in the container, the other for a placeholder. The
// message names the file of each.
func validateCredentialClashes(cfg *Config) error {
	n, o := cfg.Network, cfg.NetworkOrigins
	file := func(m map[string]StepOrigin, name string) string {
		if o != nil {
			if origin, ok := m[name]; ok {
				return string(origin) + " config"
			}
		}
		return "the config"
	}
	for _, name := range n.CredentialNames() {
		credFile := "the config"
		if o != nil {
			credFile = string(cfg.NetworkCredentialOrigin(name)) + " config"
		}
		var other, where string
		switch {
		case slices.Contains(cfg.PassthroughVars, name):
			other, where = "passthrough_vars", file(passthroughOrigins(o), name)
		case hasKey(cfg.Environment, name):
			other, where = "[environment]", file(environmentOrigins(o), name)
		default:
			continue
		}
		return fmt.Errorf("%s is in [network.credentials] (%s) and in %s (%s). %s puts the real value in the container and [network.credentials] gives a placeholder. Remove it from one of them", name, credFile, other, where, other)
	}
	return nil
}

func hasKey(m map[string]string, k string) bool {
	_, ok := m[k]
	return ok
}

func passthroughOrigins(o *NetworkOrigins) map[string]StepOrigin {
	if o == nil {
		return nil
	}
	return o.Passthrough
}

func environmentOrigins(o *NetworkOrigins) map[string]StepOrigin {
	if o == nil {
		return nil
	}
	return o.Environment
}

// checkEmptyCredentials checks the credentials with an empty list of hosts.
// In the project file one removes the global credential of that name, as
// push = [] does for a git host, so it needs a global one to remove. In the
// global file, or with nothing to remove, it would mean nothing, so it is an
// error. With global nil, project is read as a merged section, where an empty
// list is one that nothing removed.
func checkEmptyCredentials(global, project *NetworkConfig) error {
	if global != nil {
		for _, name := range global.CredentialNames() {
			if len(global.Credentials[name]) == 0 {
				return fmt.Errorf("global config: [network.credentials] %s has no hosts. An empty list removes a credential that the global file sets, so it only means something in a project", name)
			}
		}
	}
	if project == nil {
		return nil
	}
	for _, name := range project.CredentialNames() {
		if len(project.Credentials[name]) > 0 {
			continue
		}
		if global != nil && len(global.Credentials[name]) > 0 {
			continue
		}
		return fmt.Errorf("[network.credentials] %s has no hosts. List the hosts that its value is sent to. An empty list in a project removes a credential that the global file sets, and there is none of that name", name)
	}
	return nil
}

// removed returns the credentials that a project removed. It is safe on nil.
func (o *NetworkOrigins) removed() map[string][]string {
	if o == nil {
		return nil
	}
	return o.RemovedCredentials
}

// validateJudgeKeyClash refuses a judge key whose name is also a variable that reaches the
// agent: passthrough_vars and [environment] put the real value in the container, and a name
// in [network.credentials] is a credential with its own placeholder. The judge's key goes
// to the proxy only, so a name that does both is a mistake that would hand it to the agent.
func validateJudgeKeyClash(cfg *Config) error {
	n := cfg.Network
	if n == nil || n.Judge == nil || n.Judge.Key == "" || n.Unknown != "judge" {
		return nil
	}
	name := n.Judge.Key
	var other string
	switch {
	case slices.Contains(cfg.PassthroughVars, name):
		other = "passthrough_vars"
	case hasKey(cfg.Environment, name):
		other = "[environment]"
	case slices.Contains(n.CredentialNames(), name):
		other = "[network.credentials]"
	default:
		return nil
	}
	return fmt.Errorf("%s is the key of [network.judge] and is also in %s. The judge's key goes to the proxy sidecar only, and the agent must not get it. Use another variable for one of them", name, other)
}

// AWSSigningVars are the variables whose values the AWS tools use to sign a request and
// never send. A replacement token cannot stand in for one, because the signature is made from
// the token before the proxy sees the request, so the server would refuse every call. The
// access key ID is in the credential scope that is signed into the Authorization header, and
// the session token is a signed header. The names are those of the AWS CLI's page on
// environment variables,
// https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-envvars.html (read 27 December
// 2026), which lists AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN as the
// credentials that sign, beside settings (AWS_REGION, AWS_PROFILE, endpoint URLs and the like) and
// file paths, none of which signs. The other page that was read for a name that is sent whole,
// https://docs.aws.amazon.com/bedrock/latest/userguide/api-keys-use.html, gives AWS_BEARER_TOKEN_BEDROCK,
// a key that is sent as a bearer token and so is swapped like any other.
//
// What the proxy does with them differs. With [network] on, the access key ID and the secret
// access key can be held together, and iron-proxy's aws_auth transform signs with them
// (netpolicy.AWSAccessKeyIDName and AWSSecretAccessKeyName, IsAWSKeyPairVar). The session token
// cannot be held, because aws_auth's static keys have no session token (AWSSessionTokenVar). And
// [network.credentials] cannot hold any of the three, because it swaps a token and does not sign.
// This is the one list of the three names.
var AWSSigningVars = []string{netpolicy.AWSAccessKeyIDName, netpolicy.AWSSecretAccessKeyName, AWSSessionTokenVar}

// AWSSessionTokenVar is the variable that carries the session token of temporary credentials.
const AWSSessionTokenVar = netpolicy.AWSSessionTokenName

// IsAWSSigningVar reports whether name is one of AWSSigningVars.
func IsAWSSigningVar(name string) bool { return slices.Contains(AWSSigningVars, name) }

// IsAWSKeyPairVar reports whether name is the access key ID or the secret access key: the two
// that the proxy can hold and sign with.
func IsAWSKeyPairVar(name string) bool { return netpolicy.IsAWSKeyPairName(name) }

// validateMaxConnections checks max_connections: a whole number from proxymem.MinConns
// to proxymem.MaxConnsLimit. The proxy refuses the same numbers when it loads
// (proxywire.CheckConnections), and the message is the same. 0 is not a value to set:
// leave the key out for the default. A negative number is refused here.
func validateMaxConnections(n int) error {
	if n < 0 {
		return fmt.Errorf("[network] max_connections is %d. Leave the key out for the default of %d, or give a whole number from %d to %d", n, proxymem.DefaultConns, proxymem.MinConns, proxymem.MaxConnsLimit)
	}
	if n < proxymem.MinConns || n > proxymem.MaxConnsLimit {
		return fmt.Errorf("[network] max_connections is %d, and it has to be from %d to %d. Under %d a session stalls, because it needs several connections at once and one that finds no free slot is refused after two seconds. Over %d is more than an agent needs",
			n, proxymem.MinConns, proxymem.MaxConnsLimit, proxymem.MinConns, proxymem.MaxConnsLimit)
	}
	return nil
}

// validateProxyMemory checks proxy_memory with the same parsing as the top level
// memory key, and refuses a value under the proxy's baseline: a proxy that is
// killed for memory takes the session's web access with it, and nothing restarts it.
func validateProxyMemory(v string) error {
	b, ok := MemoryBytes(v)
	if !ok {
		return fmt.Errorf(`invalid [network] proxy_memory %q: must be a number with a k, m, or g suffix, e.g. "3g"`, v)
	}
	if b < proxymem.BaselineMiB*proxymem.MiB {
		return fmt.Errorf("[network] proxy_memory %q is under %d MiB, which the proxy holds before it carries a single request "+
			"(the search for secrets, the bad site lists while they refresh, the budget, and the programs themselves). "+
			"A proxy that runs out of memory is killed, and the session loses its web access with it. "+
			"Use at least %dm. With nothing set, the proxy gets %dm",
			v, proxymem.BaselineMiB, proxymem.BaselineMiB, proxymem.DefaultMiB())
	}
	return nil
}
