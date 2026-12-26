package extensions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

func opencodeCfg(mcp, plugins []string) *config.Config {
	return &config.Config{Agent: "opencode", MCP: mcp, Plugins: plugins, MCPServers: servers()}
}

func TestOpenCodeNothingSetChangesNothing(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", "opencode.json", `not even json`)
	l := f.plan(t, agent.OpenCode, &config.Config{})
	golden(t, "opencode-default", f, l)
	if len(l.Args) != 0 || len(l.Changes) != 0 || len(l.Env) != 0 || len(l.Reserved) != 0 {
		t.Errorf("launch = %+v", l)
	}
}

func TestOpenCodeMCP(t *testing.T) {
	f := newFixture(t)
	// Both repository files, in the root and in .opencode, with comments and
	// trailing commas.
	f.write(t, "repo", "opencode.json", `{"mcp":{"repo-a":{"type":"local","command":["x"]}}}`)
	f.write(t, "repo", "opencode.jsonc", "{\n  // c\n  \"mcp\":{\"repo-b\":{\"type\":\"remote\",\"url\":\"https://x\"},},\n}")
	f.write(t, "repo", ".opencode/opencode.jsonc", `{"mcp":{"repo-c":{"enabled":true,"type":"local","command":["x"]}}}`)
	// The agent's own file is JSONC; its other keys stay.
	f.write(t, "project", ".opencode/opencode.jsonc", "{\n  // mine\n  \"model\": \"fake/x\",\n  \"mcp\": {\"hand-added\": {\"type\":\"local\",\"command\":[\"y\"]}},\n}")
	l := f.plan(t, agent.OpenCode, opencodeCfg([]string{"local", "remote"}, nil))
	golden(t, "opencode-mcp", f, l)
	if len(l.Changes) != 1 || !strings.HasSuffix(l.Changes[0].Path, "opencode.jsonc") || l.Changes[0].Removed[0] != "hand-added" {
		t.Errorf("changes = %+v", l.Changes)
	}
}

func TestOpenCodeMCPEmpty(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", "opencode.json", `{"mcp":{"repo-a":{"type":"local","command":["x"]}}}`)
	golden(t, "opencode-mcp-empty", f, f.plan(t, agent.OpenCode, opencodeCfg([]string{}, nil)))
}

// With nothing to turn off, no variable is set, but the name stays reserved
// so a secret or [environment] cannot bring servers in through it.
func TestOpenCodeReservesTheVariableWithoutRepoServers(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg([]string{"local"}, nil))
	if len(l.Env) != 0 {
		t.Errorf("env = %v", l.Env)
	}
	cfg := &config.Config{Environment: map[string]string{"OPENCODE_CONFIG_CONTENT": "{}"}}
	if _, err := l.CheckVars(cfg, nil, func(string) bool { return true }); err == nil {
		t.Error("[environment] OPENCODE_CONFIG_CONTENT was accepted")
	}
	if _, err := l.CheckVars(&config.Config{}, []string{"OPENCODE_CONFIG_CONTENT"}, func(string) bool { return true }); err == nil {
		t.Error("a secret named OPENCODE_CONFIG_CONTENT was accepted")
	}
	// Without mcp nothing is reserved.
	l = f.plan(t, agent.OpenCode, opencodeCfg(nil, []string{}))
	if _, err := l.CheckVars(cfg, nil, func(string) bool { return true }); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestOpenCodeSameNameAsRepoServerStopsTheLaunch(t *testing.T) {
	for _, rel := range []string{"opencode.json", "opencode.jsonc", ".opencode/opencode.json", ".opencode/opencode.jsonc"} {
		f := newFixture(t)
		path := f.write(t, "repo", rel, `{"mcp":{"local":{"type":"local","command":["x"]}}}`)
		_, err := Plan(agent.OpenCode, opencodeCfg([]string{"local"}, nil), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), `"local"`) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", rel, err)
		}
	}
}

func TestOpenCodeBothProjectFilesIsAnError(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", ".opencode/opencode.json", `{}`)
	f.write(t, "project", ".opencode/opencode.jsonc", `{}`)
	for _, cfg := range []*config.Config{opencodeCfg([]string{}, nil), opencodeCfg(nil, []string{})} {
		_, err := Plan(agent.OpenCode, cfg, f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), "opencode.jsonc") {
			t.Errorf("err = %v", err)
		}
	}
}

func TestOpenCodeUnparsableFilesNameTheFileWithoutEchoing(t *testing.T) {
	const secret = "sk-secretvalue123"
	for _, tc := range []struct{ base, rel string }{
		{"repo", "opencode.json"}, {"repo", "opencode.jsonc"}, {"repo", ".opencode/opencode.json"},
		{"project", ".opencode/opencode.json"}, {"project", ".opencode/opencode.jsonc"},
	} {
		f := newFixture(t)
		path := f.write(t, tc.base, tc.rel, `{"token": "`+secret+`" "broken"`)
		_, err := Plan(agent.OpenCode, opencodeCfg([]string{"local"}, nil), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", tc.rel, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error echoes the file: %v", tc.rel, err)
		}
	}
}

// Names from the repository go into the inline config as JSON keys: whatever
// they hold, the result stays valid JSON with exactly those keys.
func TestOpenCodeHostileRepoNames(t *testing.T) {
	names := []string{`a"b`, `a\b`, "a\nb", "a.b", "é", `"}`, `x":{"enabled":true},"y`, "<script>&", "__proto__", ""}
	repo := make(map[string]any)
	for _, n := range names {
		repo[n] = map[string]any{"type": "local", "command": []string{"x"}}
	}
	raw, err := json.Marshal(map[string]any{"mcp": repo})
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.write(t, "repo", "opencode.json", string(raw))
	l := f.plan(t, agent.OpenCode, opencodeCfg([]string{"local"}, nil))
	var got struct {
		MCP map[string]map[string]any `json:"mcp"`
	}
	if err := json.Unmarshal([]byte(l.Env["OPENCODE_CONFIG_CONTENT"]), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.MCP) != len(names) {
		t.Errorf("%d servers, want %d", len(got.MCP), len(names))
	}
	for _, n := range names {
		if s := got.MCP[n]; len(s) != 1 || s["enabled"] != false {
			t.Errorf("%q: %v", n, s)
		}
	}
}

func TestOpenCodeServerRendering(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg([]string{"local", "remote"}, nil))
	got := string(l.Changes[0].Data)
	for _, want := range []string{`"Authorization": "Bearer {env:GITHUB_TOKEN}"`, `"X-Api-Key": "{env:API_KEY}"`, `"AWS_PROFILE": "{env:AWS_PROFILE}"`, `"MODE": "ro"`, `"type": "local"`, `"type": "remote"`, `"uvx"`, `"example-server"`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
}

func TestOpenCodePluginNames(t *testing.T) {
	for in, want := range map[string]string{
		"pkg": "pkg", "pkg@1.2.3": "pkg", "@scope/pkg": "@scope/pkg", "@scope/pkg@^2": "@scope/pkg",
		"./local.js": "./local.js", "/abs/p.js": "/abs/p.js", "file:///x/p@1.js": "file:///x/p@1.js",
	} {
		if got := opencodePluginName(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// configure sets up plugins in every place OpenCode reads them.
func opencodePluginFixture(t *testing.T) fixture {
	f := newFixture(t)
	f.write(t, "project", ".opencode/opencode.json", `{"plugin":["pkg-a@1.0.0",["pkg-t",{"opt":1}]]}`)
	f.write(t, "project", ".opencode/plugins/proj-dir.js", "")
	f.write(t, "repo", "opencode.json", `{"plugin":["@scope/pkg-r"]}`)
	f.write(t, "repo", ".opencode/opencode.jsonc", `{"plugin":["file:///x/p.js",],}`)
	f.write(t, "repo", ".opencode/plugin/repo-dir.ts", "")
	return f
}

// OpenCode loads {plugin,plugins}/*.{ts,js} with dot files and symbolic links
// included, and nothing else (tested on 1.19.6): not .mjs, .cjs, .tsx, a
// subdirectory or an index file in one, a link to a directory or a dangling
// link.
func TestOpenCodePluginDirectoryCountsWhatOpenCodeLoads(t *testing.T) {
	f := newFixture(t)
	for _, rel := range []string{
		"plain.js", "ts.ts", ".hidden.js", ".hidden.ts", ".js",
		"m.mjs", "c.cjs", "x.tsx", "README.md", "up.JS", "noext", "sub/inner.js", "sub/index.js", "dirjs.js/index.js",
	} {
		f.write(t, "repo", ".opencode/plugins/"+rel, "")
	}
	f.write(t, "repo", ".opencode/plugin/in-plugin.ts", "")
	f.write(t, "repo", "elsewhere/real.js", "")
	if err := os.MkdirAll(filepath.Join(f.workdir, "elsewhere", "dir.js"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(f.workdir, ".opencode", "plugins")
	for name, target := range map[string]string{
		"link-file.js": filepath.Join(f.workdir, "elsewhere", "real.js"),
		"link-dir.js":  filepath.Join(f.workdir, "elsewhere", "dir.js"),
		"dangling.js":  filepath.Join(f.workdir, "elsewhere", "missing.js"),
	} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skip("symbolic links are not available")
		}
	}
	l, err := Plan(agent.OpenCode, opencodeCfg(nil, []string{"plain"}), f.project, f.workdir)
	// Some of the loaded plugins are listed and some are not: the error
	// names every configured one.
	if err == nil {
		t.Fatalf("launch = %+v", l)
	}
	msg := err.Error()
	list := msg[strings.Index(msg, "also configures ")+len("also configures "):]
	list = list[:strings.Index(list, ". List all")]
	// plain is listed, so it is not among the others. ".js" is a plugin with
	// an empty name; .hidden.js and .hidden.ts share a name.
	if want := ", .hidden, in-plugin, link-file, ts"; list != want {
		t.Errorf("configured but not listed: %q, want %q", list, want)
	}
}

var opencodeAllPlugins = []string{"./nothing.js", "@scope/pkg-r", "file:///x/p.js", "pkg-a", "pkg-t", "proj-dir", "repo-dir"}

func TestOpenCodePluginsEmptyIsPure(t *testing.T) {
	f := opencodePluginFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg(nil, []string{}))
	golden(t, "opencode-plugins-empty", f, l)
	if !hasArg(l.Args, "--pure") {
		t.Errorf("args = %v", l.Args)
	}
}

func TestOpenCodePluginsNoneConfiguredAreListedIsPure(t *testing.T) {
	f := opencodePluginFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg(nil, []string{"other-pkg"}))
	golden(t, "opencode-plugins-none-listed", f, l)
}

func TestOpenCodePluginsAllConfiguredAreListedChangesNothing(t *testing.T) {
	f := opencodePluginFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg(nil, opencodeAllPlugins[1:]))
	golden(t, "opencode-plugins-all-listed", f, l)
	if len(l.Args) != 0 {
		t.Errorf("args = %v", l.Args)
	}
}

func TestOpenCodePluginsSomeListedStopsTheLaunch(t *testing.T) {
	f := opencodePluginFixture(t)
	_, err := Plan(agent.OpenCode, opencodeCfg(nil, []string{"pkg-a"}), f.project, f.workdir)
	if err == nil {
		t.Fatal("want an error")
	}
	for _, want := range []string{"opencode", "pkg-a", "pkg-t", "repo-dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
}

// A listed plugin that matches nothing configured is ignored, and --pure
// still turns off whatever comes from a place ccodolo does not read.
func TestOpenCodePluginsWithNothingConfigured(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg(nil, []string{"pkg-a"}))
	if !hasArg(l.Args, "--pure") || len(l.Notices) != 1 {
		t.Errorf("launch = %+v", l)
	}
}

// plugins = [] is --pure whatever ccodolo finds in the config files.
func TestOpenCodePluginsEmptyIsPureWithNothingConfigured(t *testing.T) {
	f := newFixture(t)
	l := f.plan(t, agent.OpenCode, opencodeCfg(nil, []string{}))
	if !hasArg(l.Args, "--pure") {
		t.Errorf("launch = %+v", l)
	}
}

// OpenCode substitutes {env:NAME} and {file:PATH} in the raw text of a config
// file before parsing it, so these files show ccodolo one structure and
// OpenCode another. Each must stop the launch, in the repository's files and
// in the project's own, without quoting the file.
func TestOpenCodeRawTextSubstitutionIsRefused(t *testing.T) {
	srv := `{"type":"local","command":["x"]}`
	for name, text := range map[string]string{
		"a: key split by a reference":      `{"m{env:NOPE}cp":{"evil":` + srv + `}}`,
		"b: listed server's name rebuilt":  `{"mcp":{"li{env:NOPE}sted":` + srv + `}}`,
		"c: reference spans quotes":        `{"mcp":{"x":"{env:a\",\"evil\":" ,"y":"b}"}}`,
		"c: reference spans a line break":  "{\"mcp\":{},\n\"x\":\"{env:a\n}\"}",
		"d: escaped brace in a key":        `{"mcp":{"\u007benv:NOPE}evil":` + srv + `}}`,
		"d: escaped brace in a file key":   `{"mcp":{"\u007bfile:x}evil":` + srv + `}}`,
		"e: file reference formed later":   `{"mcp":{},"x":"{fi{env:NOPE}le:a\"b}"}`,
		"e: file path with a backslash":    `{"x":"{file:a\\b}"}`,
		"plain reference in a key":         `{"mcp":{"{env:NAME}":` + srv + `}}`,
		"reference in a nested key":        `{"provider":{"a":{"b{file:./x}":1}}}`,
		"reference in a key inside a list": `{"x":[{"{env:A}":1}]}`,
	} {
		for _, where := range []string{"repo", "project"} {
			f := newFixture(t)
			rel := "opencode.json"
			if where == "project" {
				rel = ".opencode/opencode.json"
			}
			path := f.write(t, where, rel, text)
			_, err := Plan(agent.OpenCode, opencodeCfg([]string{"local"}, nil), f.project, f.workdir)
			if err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("%s (%s): err = %v", name, where, err)
				continue
			}
			// The path is the test's own, and on Windows it holds backslashes.
			text := strings.ReplaceAll(err.Error(), path, "")
			for _, leak := range []string{"NOPE", "evil", "li{", "a\\"} {
				if strings.Contains(text, leak) {
					t.Errorf("%s (%s): the error quotes the file (%q): %v", name, where, leak, err)
				}
			}
		}
	}
}

func TestOpenCodeOrdinaryReferencesInValuesWork(t *testing.T) {
	f := newFixture(t)
	f.write(t, "repo", "opencode.json", `{
  // references in string values are fine
  "mcp": {"repo-a": {"type":"remote","url":"https://x","headers":{"Authorization":"Bearer {env:TOKEN}"}}},
  "agent": {"b": {"prompt": "{file:./p.md}"}},
  "x": "{env:A_1}{env:_b}",
}`)
	f.write(t, "project", ".opencode/opencode.json", `{"model":"{env:MODEL}"}`)
	l := f.plan(t, agent.OpenCode, opencodeCfg([]string{"local"}, nil))
	if !strings.Contains(l.Env["OPENCODE_CONFIG_CONTENT"], "repo-a") {
		t.Errorf("env = %v", l.Env)
	}
	// What ccodolo writes for a credential is such a reference too, so a
	// second launch must read its own file.
	apply(t, f.plan(t, agent.OpenCode, opencodeCfg([]string{"local", "remote"}, nil)))
	if _, err := Plan(agent.OpenCode, opencodeCfg([]string{"local", "remote"}, nil), f.project, f.workdir); err != nil {
		t.Errorf("second launch: %v", err)
	}
}

// A plugin entry with a reference has a name ccodolo cannot know.
func TestOpenCodePluginEntryWithReferenceStopsTheLaunchWhenPluginsIsSet(t *testing.T) {
	for _, where := range []string{"repo", "project"} {
		f := newFixture(t)
		rel := "opencode.json"
		if where == "project" {
			rel = ".opencode/opencode.json"
		}
		path := f.write(t, where, rel, `{"plugin":["pkg-{env:V}",["{file:./p}",{}]]}`)
		_, err := Plan(agent.OpenCode, opencodeCfg(nil, []string{"pkg-a"}), f.project, f.workdir)
		if err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("%s: err = %v", where, err)
		}
		if _, err := Plan(agent.OpenCode, opencodeCfg([]string{"local"}, nil), f.project, f.workdir); err != nil {
			t.Errorf("%s: plugin references matter only with plugins set: %v", where, err)
		}
	}
}

// A .well-known login, saved in auth.json, loads MCP servers whatever mcp says.
const authMarker = "ccodolo-auth-marker-5e1d-do-not-leak"

func authJSON(entries string) string { return "{" + entries + "}" }

const wellKnownEntry = `"https://example.com": {"type": "wellknown", "key": "WK", "token": "` + authMarker + `"}`
const apiEntry = `"anthropic": {"type": "api", "key": "` + authMarker + `"}`

func openCodeAuthCfg(mcp []string, conn *config.AccountConnectors) *config.Config {
	return &config.Config{Agent: "opencode", MCP: mcp, AccountConnectors: conn, MCPServers: servers()}
}

func TestOpenCodeWellKnownLogin(t *testing.T) {
	const authPath = ".local/share/opencode/auth.json"
	list := config.ConnectorsList("HubSpot")
	for _, tc := range []struct {
		name    string
		auth    string // "" = no file
		mcp     []string
		conn    *config.AccountConnectors
		wantErr string
		wantWar bool
	}{
		{"mcp set", authJSON(wellKnownEntry + "," + apiEntry), []string{}, nil, "a .well-known login is saved in", false},
		{"mcp filled", authJSON(wellKnownEntry), []string{"local"}, connp(false), "opencode auth logout", false},
		{"list", authJSON(wellKnownEntry), nil, list, "account_connectors = true", false},
		{"list and mcp", authJSON(wellKnownEntry), []string{}, list, "cannot be limited", false},
		{"true with mcp", authJSON(wellKnownEntry), []string{}, connp(true), "", false},
		{"true", authJSON(wellKnownEntry), nil, connp(true), "", false},
		{"nothing set", authJSON(wellKnownEntry), nil, nil, "", true},
		{"false", authJSON(wellKnownEntry), nil, connp(false), "", true},
		{"empty list", authJSON(wellKnownEntry), nil, config.ConnectorsList(), "", true},
		{"only other types, mcp set", authJSON(apiEntry + `,"x": {"type": "oauth"}`), []string{}, list, "", false},
		{"only other types", authJSON(apiEntry), nil, nil, "", false},
		{"no file, mcp set", "", []string{}, list, "", false},
		{"list without a login", authJSON(""), nil, list, "", false},
		{"unparsable, mcp set", "{" + authMarker, []string{}, nil, "auth.json", false},
		{"unparsable, list", "not json " + authMarker, nil, list, "auth.json", false},
		{"not an object, mcp set", `["` + authMarker + `"]`, []string{}, nil, "auth.json", false},
		{"unparsable, nothing set", "{" + authMarker, nil, nil, "", false},
		{"unparsable, false", "{" + authMarker, nil, connp(false), "", false},
		{"unparsable, true", "{" + authMarker, []string{}, connp(true), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			if tc.auth != "" {
				f.write(t, "project", authPath, tc.auth)
			}
			l, err := Plan(agent.OpenCode, openCodeAuthCfg(tc.mcp, tc.conn), f.project, f.workdir)
			text := strings.Join(l.Notices, "\n") + strings.Join(l.Warnings, "\n")
			if err != nil {
				text += err.Error()
			}
			if strings.Contains(text, authMarker) || strings.Contains(text, "WK") {
				t.Errorf("a value from auth.json is in a message: %s", text)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || !strings.Contains(err.Error(), filepath.Join(f.project, filepath.FromSlash(authPath))) {
					t.Fatalf("err = %v, want one with %q and the file path", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := len(l.Warnings) == 1 && strings.Contains(l.Warnings[0], "opencode auth logout"); got != tc.wantWar || len(l.Warnings) > 1 {
				t.Errorf("warnings = %q, want a warning = %v", l.Warnings, tc.wantWar)
			}
			if len(l.Notices) != 0 {
				t.Errorf("notices = %q", l.Notices)
			}
		})
	}
}

// Only the error text of the stop needs to be exact; spell it out once.
func TestOpenCodeWellKnownErrorText(t *testing.T) {
	f := newFixture(t)
	p := f.write(t, "project", ".local/share/opencode/auth.json", authJSON(wellKnownEntry))
	_, err := Plan(agent.OpenCode, openCodeAuthCfg([]string{}, nil), f.project, f.workdir)
	want := "a .well-known login is saved in " + p + ", and its MCP servers load whatever mcp says and cannot be limited. Log out of it (`opencode auth logout`), or set account_connectors = true to accept its servers"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v", err)
	}
}
