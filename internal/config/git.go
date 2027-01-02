package config

import (
	"encoding/base64"
	"fmt"
	"net"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// GitConfig is the [git] section: the SSH key the agent uses without holding
// it, the identity for commits, and which repositories it may fetch from and
// push to. Nothing here runs yet: see GitEnabled.
//
// A nil *GitConfig means the section is absent, and Save then writes nothing
// for it. Every field is unset until a file sets it, so Merge can tell a
// project that leaves a value alone from one that changes it.
type GitConfig struct {
	// Enabled is only useful as false, to turn a global section off for one
	// project. Nil and true are the same.
	Enabled *bool `toml:"enabled,omitempty"`

	// Key is the switch: an "op://..." reference, or a path that is absolute
	// or starts with "~/". SigningKey is optional, and Key signs without it.
	Key        string `toml:"key,omitempty"`
	SigningKey string `toml:"signing_key,omitempty"`

	Name  string `toml:"name,omitempty"`
	Email string `toml:"email,omitempty"`

	// Sign defaults to true: see SignOn.
	Sign *bool `toml:"sign,omitempty"`

	// GatewayImage names where the sidecar image comes from. It does not
	// turn the section on.
	GatewayImage string `toml:"gateway_image,omitempty"`

	Hosts []GitHost `toml:"hosts,omitempty"`
}

// GitHost is one [[git.hosts]] entry. Push, Fetch and Public replace the
// global value for the same host when a project sets them. They do not merge.
// Nil Push or Fetch means unset, and an empty list means none.
type GitHost struct {
	Host    string   `toml:"host"`
	Port    int      `toml:"port,omitempty"` // 0 means unset, which is 22
	HostKey string   `toml:"host_key,omitempty"`
	Push    []string `toml:"push"`
	Fetch   []string `toml:"fetch"`
	Public  *bool    `toml:"public,omitempty"` // nil means false
}

// DefaultGitPort is the SSH port of a [[git.hosts]] entry that sets none.
const DefaultGitPort = 22

// GitEnabled reports whether the [git] section is on: it has a key, and has
// not been turned off with enabled = false.
func (cfg *Config) GitEnabled() bool {
	return cfg.Git.On()
}

// On is GitEnabled for the section. It is safe on a nil section.
func (g *GitConfig) On() bool {
	return g != nil && g.Key != "" && (g.Enabled == nil || *g.Enabled)
}

// SignOn reports whether commits are signed. Unset means they are.
func (g *GitConfig) SignOn() bool {
	return g == nil || g.Sign == nil || *g.Sign
}

// SigningKeyRef returns the key that signs: signing_key, or key when that is
// not set.
func (g *GitConfig) SigningKeyRef() string {
	if g.SigningKey != "" {
		return g.SigningKey
	}
	return g.Key
}

// EffectivePort returns the host's SSH port, 22 when it sets none.
func (h GitHost) EffectivePort() int {
	if h.Port == 0 {
		return DefaultGitPort
	}
	return h.Port
}

// Address is the host name for port 22, and "host:port" for any other port.
// Access finds a host by it.
func (h GitHost) Address() string {
	if h.EffectivePort() == DefaultGitPort {
		return h.Host
	}
	return net.JoinHostPort(h.Host, strconv.Itoa(h.EffectivePort()))
}

// gitHostKey identifies a host for the merge and the duplicate check. Host
// names are not case sensitive.
func gitHostKey(h GitHost) string {
	return strings.ToLower(h.Host) + ":" + strconv.Itoa(h.EffectivePort())
}

// Access says what the agent may do with one repository on one host. It is
// the one rule, used for SSH by the gateway and for HTTPS by the decision
// service.
//
// host is the Address of a [[git.hosts]] entry: the name alone for port 22,
// else "host:port". repository is "owner/repository", with more levels for
// GitLab groups. NormalizeRepository says how it is compared. A repository
// that is not a valid name (see validateGitRepo) is refused, public or not.
//
// read is true when the repository is listed in push or fetch. write is true
// when it is in push. viaPublic is true when it is not listed and the host has
// public = true: the agent may fetch it only if it is public, which the caller
// has to check, so read is false until it has.
//
// A host that is not listed, or a section that is not on, allows nothing.
func (g *GitConfig) Access(host, repository string) (read, write, viaPublic bool) {
	if !g.On() {
		return false, false, false
	}
	var h *GitHost
	for i := range g.Hosts {
		if strings.EqualFold(g.Hosts[i].Address(), host) {
			h = &g.Hosts[i]
			break
		}
	}
	if h == nil {
		return false, false, false
	}
	known := KnownForge(h.Address())
	repository = NormalizeRepository(known, repository)
	if validateGitRepo(h.Host, "request", repository) != nil {
		return false, false, false
	}
	listed := func(list []string) bool {
		return slices.ContainsFunc(list, func(r string) bool { return NormalizeRepository(known, r) == repository })
	}
	if listed(h.Push) {
		return true, true, false
	}
	if listed(h.Fetch) {
		return true, false, false
	}
	if h.Public != nil && *h.Public {
		return false, false, true
	}
	return false, false, false
}

// knownForges are the hosts whose SSH host keys ship with ccodolo. They are
// the forges where repository names are not case sensitive.
var knownForges = []string{"github.com", "gitlab.com", "bitbucket.org", "codeberg.org"}

// KnownForge reports whether address, in the form of GitHost.Address, is a
// forge whose host key ships with ccodolo. A known forge on a port other than
// 22 is not one: its address has a port, so it does not match.
func KnownForge(address string) bool {
	return slices.Contains(knownForges, strings.ToLower(address))
}

// NormalizeRepository is the one rule for comparing repository names, for
// the gateway (SSH) and the decision service (HTTPS) alike. On a known forge
// it drops one leading "/" and a trailing ".git" and folds ASCII case. On any
// other host it drops only a trailing ".git" and compares exactly, because
// "Team/App" can be a different repository from "team/app" on a self hosted
// server.
func NormalizeRepository(knownForge bool, repository string) string {
	repository = strings.TrimSuffix(repository, ".git")
	if !knownForge {
		return repository
	}
	repository = strings.TrimPrefix(repository, "/")
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, repository)
}

// mergeGit combines the two [git] sections. A single value comes from the
// project when it sets one, else from the global file. Hosts are a union by
// host and port. For a host in both, each field that the project sets
// replaces the global one, push, fetch and public included, and an empty list
// means none. A field that the project leaves unset keeps the global value.
//
// The result shares nothing with its inputs. It is nil when both are nil, so
// a config without [git] stays without one.
func mergeGit(global, project *GitConfig) (*GitConfig, *GitOrigins) {
	if global == nil && project == nil {
		return nil, nil
	}
	if global == nil {
		global = &GitConfig{}
	}
	if project == nil {
		project = &GitConfig{}
	}
	m := &GitConfig{}
	o := &GitOrigins{Fields: make(map[string]StepOrigin)}

	str := func(field string, dst *string, g, p string) {
		switch {
		case p != "":
			*dst, o.Fields[field] = p, OriginProject
		case g != "":
			*dst, o.Fields[field] = g, OriginGlobal
		}
	}
	flag := func(field string, dst **bool, g, p *bool) {
		switch {
		case p != nil:
			v := *p
			*dst, o.Fields[field] = &v, OriginProject
		case g != nil:
			v := *g
			*dst, o.Fields[field] = &v, OriginGlobal
		}
	}
	str("key", &m.Key, global.Key, project.Key)
	str("signing_key", &m.SigningKey, global.SigningKey, project.SigningKey)
	str("name", &m.Name, global.Name, project.Name)
	str("email", &m.Email, global.Email, project.Email)
	str("gateway_image", &m.GatewayImage, global.GatewayImage, project.GatewayImage)
	flag("enabled", &m.Enabled, global.Enabled, project.Enabled)
	flag("sign", &m.Sign, global.Sign, project.Sign)

	index := make(map[string]int)
	add := func(origin StepOrigin, h GitHost) {
		k := gitHostKey(h)
		i, ok := index[k]
		if !ok {
			i = len(m.Hosts)
			index[k] = i
			m.Hosts = append(m.Hosts, GitHost{Host: h.Host, Port: h.Port})
			o.Hosts = append(o.Hosts, make(map[string]StepOrigin))
			o.Hosts[i]["host"] = origin
		}
		dst, ho := &m.Hosts[i], o.Hosts[i]
		if origin == OriginProject {
			// The project's spelling of the host name wins.
			dst.Host = h.Host
		}
		if h.Port != 0 {
			dst.Port, ho["port"] = h.Port, origin
		}
		if h.HostKey != "" {
			dst.HostKey, ho["host_key"] = h.HostKey, origin
		}
		if h.Push != nil {
			dst.Push, ho["push"] = slices.Clone(h.Push), origin
		}
		if h.Fetch != nil {
			dst.Fetch, ho["fetch"] = slices.Clone(h.Fetch), origin
		}
		if h.Public != nil {
			v := *h.Public
			dst.Public, ho["public"] = &v, origin
		}
	}
	for _, h := range global.Hosts {
		add(OriginGlobal, h)
	}
	for _, h := range project.Hosts {
		add(OriginProject, h)
	}
	return m, o
}

// GitOrigins records which config file each [git] value came from. Merge
// fills it in. It is never saved.
type GitOrigins struct {
	// Fields is keyed by TOML key: "key", "name", "sign" and so on. A key
	// that is not in the merged section has no entry.
	Fields map[string]StepOrigin
	// Hosts runs parallel to GitConfig.Hosts. Each map is keyed by TOML key,
	// and "host" says which file introduced the host.
	Hosts []map[string]StepOrigin
}

// GitOrigin returns the file that [git] key came from, project when origins
// were never filled in: see CustomStepOrigin.
func (cfg *Config) GitOrigin(key string) StepOrigin {
	if cfg.GitOrigins != nil {
		if o, ok := cfg.GitOrigins.Fields[key]; ok {
			return o
		}
	}
	return OriginProject
}

// GitHostOrigin returns the file that field of Git.Hosts[i] came from.
func (cfg *Config) GitHostOrigin(i int, key string) StepOrigin {
	if cfg.GitOrigins != nil && i >= 0 && i < len(cfg.GitOrigins.Hosts) {
		if o, ok := cfg.GitOrigins.Hosts[i][key]; ok {
			return o
		}
	}
	return OriginProject
}

var (
	gitHostNameRegexp = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?(\.[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?)*$`)
	gitSegmentRegexp  = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
	gitHostKeyRegexp  = regexp.MustCompile(`^[a-z0-9]+(?:[-@.][a-z0-9]+)* ([A-Za-z0-9+/]+={0,2})(?: \S.*)?$`)
)

// validGitKeyRef reports whether s is a form that key and signing_key take.
func validGitKeyRef(s string) bool {
	if rest, ok := strings.CutPrefix(s, "op://"); ok {
		return strings.TrimSpace(rest) != "" && !strings.ContainsAny(rest, "\r\n")
	}
	if strings.ContainsAny(s, "\r\n\x00") {
		return false
	}
	if rest, ok := strings.CutPrefix(s, "~/"); ok {
		return rest != ""
	}
	return path.IsAbs(s) || filepath.IsAbs(s)
}

// validateGitKeyRef never puts s in its error: a private key pasted here
// must not reach a terminal or a log.
func validateGitKeyRef(field, s string) error {
	if s == "" || validGitKeyRef(s) {
		return nil
	}
	return fmt.Errorf(`invalid [git] %s: use a 1Password reference ("op://vault/item/field") or a path that is absolute or starts with "~/". The value is not shown, in case it is a key itself`, field)
}

func validateGitRepo(host, list, entry string) error {
	bad := func(why string) error {
		return fmt.Errorf(`invalid [[git.hosts]] %s %s entry %q: %s. Use "owner/repository", or "group/subgroup/repository" on GitLab`, host, list, entry, why)
	}
	switch {
	case entry == "":
		return bad("it is empty")
	case strings.HasPrefix(entry, "/"):
		return bad("it starts with /")
	case strings.HasSuffix(entry, ".git"):
		return bad("leave off the trailing .git")
	case strings.ContainsAny(entry, "*?[]{}"):
		return bad("wildcards are not supported, so list each repository")
	}
	parts := strings.Split(entry, "/")
	if len(parts) < 2 {
		return bad("it has no owner")
	}
	for _, p := range parts {
		switch {
		case p == "":
			return bad("it has an empty part")
		case p == "." || p == "..":
			return bad(`"." and ".." are not allowed`)
		case !gitSegmentRegexp.MatchString(p):
			return bad("it has a character that a repository path does not")
		}
	}
	return nil
}

func validateGitHost(h GitHost) error {
	if h.Host == "" {
		return fmt.Errorf("a [[git.hosts]] entry has no host")
	}
	if net.ParseIP(h.Host) == nil && (!gitHostNameRegexp.MatchString(h.Host) || len(h.Host) > 253) {
		return fmt.Errorf(`invalid [[git.hosts]] host %q: use a plain host name or IP address, with no scheme, user, port or path. Set the port with "port"`, h.Host)
	}
	if net.ParseIP(h.Host) == nil {
		// A resolver reads 127.1, 2130706433 and 0x7f.1 as addresses.
		labels := strings.Split(h.Host, ".")
		last := labels[len(labels)-1]
		numeric := strings.Trim(last, "0123456789") == ""
		for _, l := range labels {
			if strings.HasPrefix(strings.ToLower(l), "0x") {
				numeric = true
			}
		}
		if numeric {
			return fmt.Errorf("invalid [[git.hosts]] host %q: a host name whose last part is a number, or has a part that starts with 0x, can be read as an address. Write an IP address in full, such as 10.0.0.5", h.Host)
		}
	}
	if h.Port < 0 || h.Port > 65535 {
		return fmt.Errorf("invalid [[git.hosts]] %s port %d: a port must be between 1 and 65535", h.Host, h.Port)
	}
	if h.HostKey != "" {
		m := gitHostKeyRegexp.FindStringSubmatch(h.HostKey)
		if m == nil {
			return fmt.Errorf(`invalid [[git.hosts]] %s host_key: it must look like "<type> <base64>", for example "ssh-ed25519 AAAA...", as ssh-keyscan prints it`, h.Host)
		}
		if _, err := base64.StdEncoding.DecodeString(m[1]); err != nil {
			return fmt.Errorf("invalid [[git.hosts]] %s host_key: the key is not valid base64", h.Host)
		}
	}
	for _, l := range []struct {
		name string
		list []string
	}{{"push", h.Push}, {"fetch", h.Fetch}} {
		for _, entry := range l.list {
			if err := validateGitRepo(h.Host, l.name, entry); err != nil {
				return err
			}
		}
	}
	return nil
}

// validateGit holds the checks that are true of one file, so it is safe on a
// project only config. The ones that need the merged section are in
// validateGitMerged.
func validateGit(g *GitConfig) error {
	if g == nil {
		return nil
	}
	if err := validateGitKeyRef("key", g.Key); err != nil {
		return err
	}
	if err := validateGitKeyRef("signing_key", g.SigningKey); err != nil {
		return err
	}
	if g.GatewayImage != "" && !validImageRef(g.GatewayImage) {
		return fmt.Errorf("invalid [git] gateway_image %q: use an image reference, such as \"registry.example.com:5000/path/name\", with an optional :tag and @sha256:digest", g.GatewayImage)
	}
	for _, f := range []struct{ name, value string }{{"name", g.Name}, {"email", g.Email}} {
		if strings.ContainsAny(f.value, "<>") || strings.IndexFunc(f.value, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return fmt.Errorf("invalid [git] %s %q: it cannot hold a newline, a control character, < or >", f.name, f.value)
		}
	}
	seen := make(map[string]bool)
	for _, h := range g.Hosts {
		if err := validateGitHost(h); err != nil {
			return err
		}
		k := gitHostKey(h)
		if seen[k] {
			return fmt.Errorf("[[git.hosts]] lists %s more than once in one file: merge the entries into one", h.Address())
		}
		seen[k] = true
	}
	return nil
}

// validateGitMerged checks what a launch will use. A section that is turned
// off needs nothing more.
func validateGitMerged(g *GitConfig) error {
	if g == nil || (g.Enabled != nil && !*g.Enabled) {
		return nil
	}
	if g.Key == "" {
		var set []string
		for _, f := range []struct {
			name string
			set  bool
		}{
			{"signing_key", g.SigningKey != ""},
			{"name", g.Name != ""},
			{"email", g.Email != ""},
			{"sign", g.Sign != nil},
			{"hosts", len(g.Hosts) > 0},
		} {
			if f.set {
				set = append(set, f.name)
			}
		}
		if len(set) > 0 {
			return fmt.Errorf(`[git] sets %s but has no key, so nothing would be protected. Set key = "op://vault/item/field" or key = "~/.ssh/id_ed25519", or remove these settings, or set enabled = false`, strings.Join(set, ", "))
		}
		return nil
	}
	if g.Name == "" {
		return fmt.Errorf(`[git] has a key but no name: set name = "Your Name", the name on the agent's commits`)
	}
	if g.Email == "" {
		return fmt.Errorf(`[git] has a key but no email: set email = "you@example.com", the address on the agent's commits`)
	}
	if len(g.Hosts) == 0 && !g.SignOn() {
		return fmt.Errorf("[git] has a key, but sign = false and no [[git.hosts]], so it would do nothing. Set sign = true, add a host, or remove key")
	}
	return nil
}

var imageRefRegexp = regexp.MustCompile(`^(?:[A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?(?::[0-9]+)?/)?[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*(?::[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(?:@[A-Za-z][A-Za-z0-9]*(?:[-_+.][A-Za-z][A-Za-z0-9]*)*:[0-9a-fA-F]{32,})?$`)

// validImageRef reports whether s has the shape [registry[:port]/]path[:tag][@digest].
// It refuses whitespace, control characters and a leading "-", so a value
// cannot pass for an option of the runtime's command.
func validImageRef(s string) bool {
	return len(s) <= 512 && imageRefRegexp.MatchString(s)
}

// ValidateGitFiles runs the checks for one file on each of the global and
// project [git] sections, before they are merged. Merging folds a host that
// one file lists twice, so only this sees it. Call it wherever both files are
// loaded.
func ValidateGitFiles(global, project *Config) error {
	if err := validateGit(global.Git); err != nil {
		return fmt.Errorf("global config: %w", err)
	}
	if err := validateGit(project.Git); err != nil {
		return fmt.Errorf("project config: %w", err)
	}
	return nil
}
