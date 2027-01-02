package config

import (
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/netpolicy"
)

// WriteAnnotated writes merged as TOML, with a comment on each entry naming
// the config file it came from ("global" or "project"). Where a value
// replaced one from the other file, or an earlier entry in the same file,
// the comment shows the value it replaced. global and project are the two
// files Merge built merged from. An agent set in neither file is marked
// "default".
//
// The output decodes back to merged. TestWriteAnnotatedRoundTrip fails when
// a Config field is added without a case here.
func WriteAnnotated(w io.Writer, global, project, merged *Config) error {
	var b strings.Builder

	// Top-level keys first: a key written after a table header belongs to
	// that table.
	writeScalar(&b, "agent", global.Agent, project.Agent, merged.Agent, "default")
	writeScalar(&b, "runtime", global.Runtime, project.Runtime, merged.Runtime, "")
	writeScalar(&b, "memory", global.Memory, project.Memory, merged.Memory, "")
	writeOptional(&b, "cpus", global.CPUs, project.CPUs, merged.CPUs)
	writeOptional(&b, "tmux", global.Tmux, project.Tmux, merged.Tmux)
	writeOptional(&b, "protect_git", global.ProtectGit, project.ProtectGit, merged.ProtectGit)
	writeNameList(&b, "ports", global.Ports, project.Ports, merged.Ports, func(i int) StepOrigin {
		if slices.Contains(project.Ports, merged.Ports[i]) {
			return OriginProject
		}
		return OriginGlobal
	})
	writePassthrough(&b, global, merged)
	writeNameList(&b, "mcp", global.MCP, project.MCP, merged.MCP, merged.MCPOrigin)
	writeNameList(&b, "plugins", global.Plugins, project.Plugins, merged.Plugins, merged.PluginOrigin)
	writeAccountConnectors(&b, global.AccountConnectors, project.AccountConnectors, merged)
	writeTools(&b, global.Tools, project.Tools, merged.Tools)
	writeBuild(&b, merged)
	writeVolumes(&b, global.Volumes, project.Volumes, merged.Volumes)
	writeEnvironment(&b, global.Environment, merged)
	writeSecrets(&b, global.Secrets, merged)
	writeMCPServers(&b, global.MCPServers, project.MCPServers, merged)
	writeGit(&b, global, project, merged)
	writeNetwork(&b, global, project, merged)

	_, err := io.WriteString(w, b.String())
	return err
}

// writeScalar writes a top-level string key. An empty merged value is
// left out, unless both files leave it unset and fallback names where
// the value came from instead.
func writeScalar(b *strings.Builder, key, global, project, merged, fallback string) {
	if merged == "" {
		return
	}
	var note string
	switch {
	case project != "":
		note = overrideNote(OriginProject, global != "", quote(global))
	case global != "":
		note = string(OriginGlobal)
	default:
		note = fallback
	}
	writeLine(b, "", key+" = "+quote(merged), note)
}

// writeOptional writes a top-level key whose nil means unset.
func writeOptional[T bool | int](b *strings.Builder, key string, global, project, merged *T) {
	if merged == nil {
		return
	}
	note := string(OriginGlobal)
	if project != nil {
		prev := ""
		if global != nil {
			prev = fmt.Sprint(*global)
		}
		note = overrideNote(OriginProject, global != nil, prev)
	}
	writeLine(b, "", key+" = "+fmt.Sprint(*merged), note)
}

func writePassthrough(b *strings.Builder, global, merged *Config) {
	if len(merged.PassthroughVars) == 0 {
		return
	}
	b.WriteString("passthrough_vars = [\n")
	for _, name := range merged.PassthroughVars {
		origin := OriginProject
		if slices.Contains(global.PassthroughVars, name) {
			origin = OriginGlobal
		}
		writeLine(b, "  ", quote(name)+",", string(origin))
	}
	b.WriteString("]\n")
}

// writeNameList writes the mcp, plugins or ports list. A list that is present but
// empty is written as [], since it means "none", not "unchanged".
func writeNameList(b *strings.Builder, key string, global, project, merged []string, origin func(int) StepOrigin) {
	if merged == nil {
		return
	}
	if len(merged) == 0 {
		note := string(OriginGlobal)
		if project != nil {
			note = string(OriginProject)
			if len(global) > 0 {
				note += " (turns off global entries: " + quoteList(global) + ")"
			}
		}
		writeLine(b, "", key+" = []", note)
		return
	}
	b.WriteString(key + " = [\n")
	for i, name := range merged {
		writeLine(b, "  ", quote(name)+",", string(origin(i)))
	}
	b.WriteString("]\n")
}

// connectorsText is how a global value reads in an "overrides global" note.
func connectorsText(c *AccountConnectors) string {
	if c.IsList() {
		return "[" + quoteList(c.Names) + "]"
	}
	return strconv.FormatBool(c.IsAll())
}

// writeAccountConnectors writes account_connectors: true or false on one line,
// a list like writeNameList writes mcp, with the origin of each entry.
func writeAccountConnectors(b *strings.Builder, global, project *AccountConnectors, merged *Config) {
	ac := merged.AccountConnectors
	if ac == nil {
		return
	}
	const key = "account_connectors"
	note := string(OriginGlobal)
	if project != nil {
		note = overrideNote(OriginProject, global != nil, connectorsText(global))
	}
	if !ac.IsList() {
		writeLine(b, "", key+" = "+strconv.FormatBool(ac.IsAll()), note)
		return
	}
	if len(ac.Names) == 0 {
		if project != nil && global.IsList() && len(global.Names) > 0 {
			note = string(OriginProject) + " (turns off global entries: " + quoteList(global.Names) + ")"
		}
		writeLine(b, "", key+" = []", note)
		return
	}
	// Each entry carries its origin. The first line only says when a project
	// list replaces a global true or false.
	if project == nil || global == nil || global.IsList() {
		note = ""
	}
	writeLine(b, "", key+" = [", note)
	for i, name := range ac.Names {
		writeLine(b, "  ", quote(name)+",", string(merged.ConnectorOrigin(i)))
	}
	b.WriteString("]\n")
}

// writeMCPServers writes each merged server as a table, with its keys that
// are not tables first, then its env, headers and env_headers tables.
func writeMCPServers(b *strings.Builder, global, project map[string]MCPServer, merged *Config) {
	for _, name := range sortedKeys(merged.MCPServers) {
		s, o := merged.MCPServers[name], merged.MCPServerFieldOrigins(name)
		g, inGlobal := global[name]
		note := ""
		if p, inProject := project[name]; inGlobal && inProject && startsAfresh(g, p) {
			note = "project changes command or url: nothing inherited from the global entry"
		}
		table := "mcp_servers." + bareOrQuoted(name)
		b.WriteString("\n")
		writeLine(b, "", "["+table+"]", note)

		writeServerScalar(b, "command", s.Command, g.Command, o.Command)
		if s.Args != nil {
			prev := "[]"
			if len(g.Args) > 0 {
				prev = "[" + quoteList(g.Args) + "]"
			}
			note := overrideNote(o.Args, o.Args == OriginProject && g.Args != nil, prev)
			if len(s.Args) == 0 {
				writeLine(b, "", "args = []", note)
			} else {
				writeLine(b, "", "args = [", note)
				for _, a := range s.Args {
					writeLine(b, "  ", quote(a)+",", "")
				}
				b.WriteString("]\n")
			}
		}
		if len(s.EnvVars) > 0 {
			b.WriteString("env_vars = [\n")
			for _, v := range s.EnvVars {
				writeLine(b, "  ", quote(v)+",", string(o.EnvVars[v]))
			}
			b.WriteString("]\n")
		}
		writeServerScalar(b, "url", s.URL, g.URL, o.URL)
		writeServerScalar(b, "bearer_token_env", s.BearerTokenEnv, g.BearerTokenEnv, o.BearerTokenEnv)

		writeServerMap(b, table+".env", s.Env, g.Env, o.Env, false)
		writeServerMap(b, table+".headers", s.Headers, g.Headers, o.Headers, true)
		writeServerMap(b, table+".env_headers", s.EnvHeaders, g.EnvHeaders, o.EnvHeaders, true)
	}
}

func writeServerScalar(b *strings.Builder, key, merged, global string, origin StepOrigin) {
	if merged == "" {
		return
	}
	writeLine(b, "", key+" = "+quote(merged), overrideNote(origin, origin == OriginProject && global != "", quote(global)))
}

// writeServerMap writes one server map as a table. foldCase makes the lookup
// of the replaced global value ignore case, as Merge does for header names.
func writeServerMap(b *strings.Builder, table string, merged, global map[string]string, origins map[string]StepOrigin, foldCase bool) {
	if len(merged) == 0 {
		return
	}
	b.WriteString("\n[" + table + "]\n")
	for _, k := range sortedKeys(merged) {
		origin := origins[k]
		var prev string
		var had bool
		for gk, gv := range global {
			if gk == k || (foldCase && strings.EqualFold(gk, k)) {
				prev, had = gv, true
			}
		}
		writeLine(b, "", bareOrQuoted(k)+" = "+quote(merged[k]), overrideNote(origin, origin == OriginProject && had, quote(prev)))
	}
}

func writeTools(b *strings.Builder, global, project, merged map[string]string) {
	if len(merged) == 0 {
		return
	}
	b.WriteString("\n[tools]\n")
	for _, name := range sortedKeys(merged) {
		note := string(OriginGlobal)
		if _, ok := project[name]; ok {
			gv, inGlobal := global[name]
			note = overrideNote(OriginProject, inGlobal, quote(gv))
		}
		writeLine(b, "", bareOrQuoted(name)+" = "+quote(merged[name]), note)
	}
}

func writeBuild(b *strings.Builder, merged *Config) {
	if len(merged.Build.RootSteps)+len(merged.Build.CustomSteps) == 0 {
		return
	}
	b.WriteString("\n[build]\n")
	writeSteps(b, "root_steps", merged.Build.RootSteps, merged.RootStepOrigin)
	writeSteps(b, "custom_steps", merged.Build.CustomSteps, merged.CustomStepOrigin)
}

func writeSteps(b *strings.Builder, key string, steps []string, origin func(int) StepOrigin) {
	if len(steps) == 0 {
		return
	}
	b.WriteString(key + " = [\n")
	for i, step := range steps {
		writeLine(b, "  ", quote(step)+",", string(origin(i)))
	}
	b.WriteString("]\n")
}

// writeVolumes writes merged in order. To note what each entry replaced, it
// replays Merge's union by container path over the two files, including an
// earlier entry for the same path in the same file. Merge keeps a path once
// per global entry for it, so a path the global file lists twice is in
// merged twice. The repeat is written, so the output still decodes to
// merged, and marked, because a launch mounts the path twice and fails.
func writeVolumes(b *strings.Builder, global, project, merged []Volume) {
	type replaced struct {
		origin StepOrigin
		v      Volume
	}
	type entry struct {
		v        Volume
		origin   StepOrigin
		replaced []replaced
		written  bool
	}
	byPath := make(map[string]*entry)
	add := func(origin StepOrigin, vols []Volume) {
		for _, v := range vols {
			if e, ok := byPath[v.Container]; ok {
				e.replaced = append(e.replaced, replaced{e.origin, e.v})
				e.v, e.origin = v, origin
				continue
			}
			byPath[v.Container] = &entry{v: v, origin: origin}
		}
	}
	add(OriginGlobal, global)
	add(OriginProject, project)

	for _, v := range merged {
		var note string
		switch e := byPath[v.Container]; {
		case e == nil:
			// Merge builds merged from the two files, so this is a caller
			// that did not: write the entry without a note.
		case e.written:
			note = string(e.origin) + " (duplicate container path: a launch mounts " +
				quote(v.Container) + " twice and the container fails to start)"
		default:
			e.written = true
			note = string(e.origin)
			if len(e.replaced) > 0 {
				parts := make([]string, len(e.replaced))
				for i, r := range e.replaced {
					from := string(r.origin)
					if r.origin == e.origin {
						from = "earlier " + from
					}
					parts[i] = from + ": host = " + quote(r.v.Host)
					if r.v.ReadOnly {
						parts[i] += ", readonly"
					}
				}
				note += " (overrides " + strings.Join(parts, "; ") + ")"
			}
		}
		b.WriteString("\n")
		writeLine(b, "", "[[volumes]]", note)
		writeLine(b, "", "host = "+quote(v.Host), "")
		writeLine(b, "", "container = "+quote(v.Container), "")
		if v.ReadOnly {
			writeLine(b, "", "readonly = true", "")
		}
	}
}

func writeEnvironment(b *strings.Builder, global map[string]string, merged *Config) {
	if len(merged.Environment) == 0 {
		return
	}
	b.WriteString("\n[environment]\n")
	for _, key := range sortedKeys(merged.Environment) {
		origin := merged.EnvironmentOrigin(key)
		note := string(origin)
		if origin == OriginProject {
			gv, inGlobal := global[key]
			note = overrideNote(origin, inGlobal, quote(gv))
		}
		writeLine(b, "", bareOrQuoted(key)+" = "+quote(merged.Environment[key]), note)
	}
}

func writeSecrets(b *strings.Builder, global map[string]SecretRefs, merged *Config) {
	if len(merged.Secrets) == 0 {
		return
	}
	b.WriteString("\n[secrets]\n")
	for _, provider := range sortedKeys(merged.Secrets) {
		refs := merged.Secrets[provider]
		key := bareOrQuoted(provider)
		if len(refs) == 0 {
			// Only a project file can leave an empty list here: see Merge.
			note := string(OriginProject)
			if len(global[provider]) > 0 {
				note += " (turns off global refs: " + quoteList(global[provider]) + ")"
			}
			writeLine(b, "", key+" = []", note)
			continue
		}
		b.WriteString(key + " = [\n")
		for i, ref := range refs {
			writeLine(b, "  ", quote(ref)+",", string(merged.SecretOrigin(provider, i)))
		}
		b.WriteString("]\n")
	}
}

// overrideNote names origin, and the value it replaced when the other file
// also set the key.
func overrideNote(origin StepOrigin, replaced bool, prev string) string {
	if !replaced {
		return string(origin)
	}
	return fmt.Sprintf("%s (overrides global: %s)", origin, prev)
}

func writeLine(b *strings.Builder, indent, text, note string) {
	b.WriteString(indent + text)
	if note != "" {
		b.WriteString("  # " + note)
	}
	b.WriteString("\n")
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

var bareKeyRegexp = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func bareOrQuoted(key string) string {
	if bareKeyRegexp.MatchString(key) {
		return key
	}
	return quote(key)
}

func quoteList(refs []string) string {
	parts := make([]string, len(refs))
	for i, r := range refs {
		parts[i] = quote(r)
	}
	return strings.Join(parts, ", ")
}

// quote returns s as a TOML basic string. strconv.Quote is close but not
// right: it writes \x escapes, which TOML 1.0 does not have.
func quote(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

// writeGit writes the merged [git] section, then each host as a [[git.hosts]]
// table, with the file each value came from. A value that a project set over
// a global one shows the old value. A project list replaces the global list,
// so the note shows the whole list it replaced.
func writeGit(b *strings.Builder, global, project, merged *Config) {
	g := merged.Git
	if g == nil {
		return
	}
	var gg, pg GitConfig
	if global.Git != nil {
		gg = *global.Git
	}
	if project.Git != nil {
		pg = *project.Git
	}
	b.WriteString("\n[git]\n")

	str := func(key, value, globalValue string) {
		if value == "" {
			return
		}
		origin := merged.GitOrigin(key)
		writeLine(b, "", key+" = "+quote(value), overrideNote(origin, origin == OriginProject && globalValue != "", quote(globalValue)))
	}
	flag := func(key string, value, globalValue *bool) {
		if value == nil {
			return
		}
		origin := merged.GitOrigin(key)
		prev := ""
		if globalValue != nil {
			prev = fmt.Sprint(*globalValue)
		}
		writeLine(b, "", key+" = "+fmt.Sprint(*value), overrideNote(origin, origin == OriginProject && globalValue != nil, prev))
	}
	flag("enabled", g.Enabled, gg.Enabled)
	// A reference or a path, and a private key when one was pasted here.
	str("key", dumpValue(g.Key, validGitKeyRef), dumpValue(gg.Key, validGitKeyRef))
	str("signing_key", dumpValue(g.SigningKey, validGitKeyRef), dumpValue(gg.SigningKey, validGitKeyRef))
	str("name", g.Name, gg.Name)
	str("email", g.Email, gg.Email)
	flag("sign", g.Sign, gg.Sign)
	str("gateway_image", g.GatewayImage, gg.GatewayImage)

	find := func(hosts []GitHost, h GitHost) (GitHost, bool) {
		for _, x := range hosts {
			if gitHostKey(x) == gitHostKey(h) {
				return x, true
			}
		}
		return GitHost{}, false
	}
	for i, h := range g.Hosts {
		gh, inGlobal := find(gg.Hosts, h)
		_, inProject := find(pg.Hosts, h)
		note := string(merged.GitHostOrigin(i, "host"))
		if inGlobal && inProject {
			note = "global and project"
		}
		b.WriteString("\n")
		writeLine(b, "", "[[git.hosts]]", note)
		writeLine(b, "", "host = "+quote(h.Host), "")
		if h.Port != 0 {
			origin := merged.GitHostOrigin(i, "port")
			writeLine(b, "", "port = "+strconv.Itoa(h.Port), overrideNote(origin, origin == OriginProject && gh.Port != 0, strconv.Itoa(gh.Port)))
		}
		if h.HostKey != "" {
			origin := merged.GitHostOrigin(i, "host_key")
			writeLine(b, "", "host_key = "+quote(h.HostKey), overrideNote(origin, origin == OriginProject && gh.HostKey != "", quote(gh.HostKey)))
		}
		list := func(key string, value, globalValue []string) {
			if value == nil {
				return
			}
			origin := merged.GitHostOrigin(i, key)
			prev := "[" + quoteList(globalValue) + "]"
			writeLine(b, "", key+" = ["+quoteList(value)+"]", overrideNote(origin, origin == OriginProject && globalValue != nil, prev))
		}
		list("push", h.Push, gh.Push)
		list("fetch", h.Fetch, gh.Fetch)
		if h.Public != nil {
			origin := merged.GitHostOrigin(i, "public")
			prev := ""
			if gh.Public != nil {
				prev = fmt.Sprint(*gh.Public)
			}
			writeLine(b, "", "public = "+fmt.Sprint(*h.Public), overrideNote(origin, origin == OriginProject && gh.Public != nil, prev))
		}
	}
}

// writeNetwork writes the merged [network] section, then [network.credentials]
// and [network.judge], with the file each value came from. A value that a
// project set over a global one shows the old value. The lists are unions, so
// each entry shows the file that listed it first.
func writeNetwork(b *strings.Builder, global, project, merged *Config) {
	n := merged.Network
	if n == nil {
		return
	}
	var gn, pn NetworkConfig
	if global.Network != nil {
		gn = *global.Network
	}
	if project.Network != nil {
		pn = *project.Network
	}
	b.WriteString("\n[network]\n")

	str := func(key, field, value, globalValue string) {
		if value == "" {
			return
		}
		origin := merged.NetworkOrigin(field)
		writeLine(b, "", key+" = "+quote(value), overrideNote(origin, origin == OriginProject && globalValue != "", quote(globalValue)))
	}
	flag := func(key string, value, globalValue *bool) {
		if value == nil {
			return
		}
		origin := merged.NetworkOrigin(key)
		prev := ""
		if globalValue != nil {
			prev = fmt.Sprint(*globalValue)
		}
		writeLine(b, "", key+" = "+fmt.Sprint(*value), overrideNote(origin, origin == OriginProject && globalValue != nil, prev))
	}
	flag("enabled", n.Enabled, gn.Enabled)
	str("unknown", "unknown", n.Unknown, gn.Unknown)
	for _, l := range []struct {
		key          string
		merged, g, p []string
		ok           func(string) bool
	}{
		{"allow", n.Allow, gn.Allow, pn.Allow, netpolicy.Showable}, {"tcp", n.TCP, gn.TCP, pn.TCP, netpolicy.Showable},
		{"deny", n.Deny, gn.Deny, pn.Deny, netpolicy.Showable}, {"blocklists", n.Blocklists, gn.Blocklists, pn.Blocklists, validBlocklistSource},
	} {
		writeNameList(b, l.key, dumpValues(l.g, l.ok), dumpValues(l.p, l.ok), dumpValues(l.merged, l.ok), func(i int) StepOrigin { return merged.NetworkListOrigin(l.key, i) })
	}
	flag("allow_runtime_socket", n.AllowRuntimeSocket, gn.AllowRuntimeSocket)
	str("focus", "focus", n.Focus, gn.Focus)
	str("proxy_image", "proxy_image", dumpValue(n.ProxyImage, validImageRef), dumpValue(gn.ProxyImage, validImageRef))
	str("proxy_memory", "proxy_memory", n.ProxyMemory, gn.ProxyMemory)
	if n.MaxConnections != 0 {
		origin := merged.NetworkOrigin("max_connections")
		prev := ""
		if gn.MaxConnections != 0 {
			prev = fmt.Sprint(gn.MaxConnections)
		}
		writeLine(b, "", "max_connections = "+fmt.Sprint(n.MaxConnections), overrideNote(origin, origin == OriginProject && gn.MaxConnections != 0, prev))
	}

	if len(n.Credentials) > 0 || len(merged.NetworkOrigins.removed()) > 0 {
		b.WriteString("\n[network.credentials]\n")
		for _, name := range sortedKeys(merged.NetworkOrigins.removed()) {
			// A comment, because an empty list is not valid in a merged config.
			writeLine(b, "", "# "+bareOrQuoted(dumpValue(name, validEnvVarName))+" removed by the project (global: ["+quoteList(dumpValues(merged.NetworkOrigins.removed()[name], netpolicy.Showable))+"])", "")
		}
		for _, name := range sortedKeys(n.Credentials) {
			origin := merged.NetworkCredentialOrigin(name)
			prev, inGlobal := gn.Credentials[name]
			// A name is a variable's name, and a value when one was pasted here.
			writeLine(b, "", bareOrQuoted(dumpValue(name, validEnvVarName))+" = ["+quoteList(dumpValues(n.Credentials[name], netpolicy.Showable))+"]",
				overrideNote(origin, origin == OriginProject && inGlobal, "["+quoteList(dumpValues(prev, netpolicy.Showable))+"]"))
		}
	}
	if j := n.Judge; j != nil {
		var gj NetworkJudge
		if gn.Judge != nil {
			gj = *gn.Judge
		}
		b.WriteString("\n[network.judge]\n")
		str("url", "judge.url", dumpJudgeURL(j.URL), dumpJudgeURL(gj.URL))
		// The name of a variable, and a key when one was pasted here.
		str("key", "judge.key", dumpValue(j.Key, validEnvVarName), dumpValue(gj.Key, validEnvVarName))
		if j.Threshold != nil {
			origin := merged.NetworkOrigin("judge.threshold")
			prev := ""
			if gj.Threshold != nil {
				prev = formatFloat(*gj.Threshold)
			}
			writeLine(b, "", "threshold = "+formatFloat(*j.Threshold), overrideNote(origin, origin == OriginProject && gj.Threshold != nil, prev))
		}
	}
}

// formatFloat writes a float as TOML does: a whole number keeps its ".0".
func formatFloat(f float64) string {
	s := strconv.FormatFloat(f, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// judgeURLHidden stands for a judge URL that dump will not print.
const judgeURLHidden = "(hidden: the url has a user name, a query or a fragment)"

// dumpHidden stands for a value that dump will not print.
const dumpHidden = "(hidden: it is not valid here, so it may be a pasted secret)"

// dumpValue returns a value for dump, or dumpHidden when it is not what its key takes. dump writes
// before it validates, so that an invalid config can still be read, and validation does not show
// such a value either: a key pasted where a name or a path goes must not reach a terminal or a
// bug report. Every value whose validation message says that it is not shown goes through here.
func dumpValue(v string, ok func(string) bool) string {
	if v == "" || ok(v) {
		return v
	}
	return dumpHidden
}

// dumpValues is dumpValue for a list. A nil list stays nil, which dump tells from an empty one.
func dumpValues(vs []string, ok func(string) bool) []string {
	if vs == nil {
		return nil
	}
	out := make([]string, len(vs))
	for i, v := range vs {
		out[i] = dumpValue(v, ok)
	}
	return out
}

func validEnvVarName(s string) bool { return envVarNameRegexp.MatchString(s) }

func validBlocklistSource(s string) bool {
	_, err := blocklist.ParseSource(s)
	return err == nil
}

// dumpJudgeURL returns the URL for dump, or judgeURLHidden when it has a user
// part, a query or a fragment, where a key could be, or dumpHidden when it is
// not a URL that the judge can have.
func dumpJudgeURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil && (u.User != nil || strings.ContainsAny(raw, "?#")) {
		return judgeURLHidden
	}
	if validateJudgeURL(raw) != nil {
		return dumpHidden
	}
	return raw
}
