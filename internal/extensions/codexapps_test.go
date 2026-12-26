package extensions

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"

	"github.com/skwashd/ccodolo/internal/agent"
	"github.com/skwashd/ccodolo/internal/config"
)

// namedFixture is a fixture whose project directory has a fixed name, which
// a notice (and so a golden file) quotes.
func namedFixture(t *testing.T) fixture {
	t.Helper()
	f := newFixture(t)
	f.project = filepath.Join(f.project, "myproject")
	if err := os.MkdirAll(f.project, 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

func codexApps(t *testing.T, f fixture, rows ...Connector) {
	t.Helper()
	if err := WriteConnectors(f.project, agent.Codex, rows); err != nil {
		t.Fatal(err)
	}
}

func appsCfg(names ...string) *config.Config {
	return &config.Config{Agent: "codex", AccountConnectors: config.ConnectorsList(names...)}
}

var hubGmail = []Connector{{Name: "HubSpot", ID: "connector_hubspot"}, {Name: "Gmail", ID: "connector_gmail"}}

// The listed app is on and everything else is off. The repository sets
// _default, the unlisted app and the listed one: only the unlisted one is
// named, because _default is set already and the listed one stays on. A list
// needs no mcp.
func TestCodexAppsList(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[apps._default]\nenabled = true\n\n[apps.connector_gmail]\nenabled = true\n\n[apps.connector_hubspot]\nenabled = false\n")
	l := f.plan(t, agent.Codex, appsCfg("HubSpot"))
	golden(t, "codex-apps-list", f, l)
	if hasArg(l.Args, "apps") {
		t.Errorf("--disable apps with a resolved name: %v", l.Args)
	}
	if len(l.Changes) != 0 {
		t.Errorf("changes = %v", l.Changes)
	}
}

// The list is in list order, and the first of two rows
// with one name wins.
func TestCodexAppsOrderDuplicatesFirstWins(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, Connector{Name: "HubSpot", ID: "connector_hubspot"}, Connector{Name: "Gmail", ID: "connector_gmail"}, Connector{Name: "Gmail", ID: "connector_gmail_second"})
	l := f.plan(t, agent.Codex, appsCfg("Gmail", "HubSpot"))
	want := []string{"-c", `apps={_default={enabled=false},"connector_gmail"={enabled=true},"connector_hubspot"={enabled=true}}`}
	if strings.Join(l.Args, "\n") != strings.Join(want, "\n") {
		t.Errorf("args = %q, want %q", l.Args, want)
	}
}

// A name that is not in the table stays off and gets a notice; the others
// work.
func TestCodexAppsMissingName(t *testing.T) {
	f := namedFixture(t)
	codexApps(t, f, hubGmail...)
	l := f.plan(t, agent.Codex, appsCfg("HubSpot", "Slack"))
	golden(t, "codex-apps-missing-name", f, l)
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], `"Slack"`) || !strings.Contains(l.Notices[0], "for codex") {
		t.Errorf("notices = %q", l.Notices)
	}
}

// With no listed name in the table the launch is what false gives, plus the
// notices. An empty list, an empty table and a missing file are the same.
func TestCodexAppsNothingResolvesIsOff(t *testing.T) {
	for name, rows := range map[string][]Connector{
		"other names":       hubGmail,
		"empty table":       {},
		"no id":             {{Name: "Slack"}},
		"the default key":   {{Name: "Slack", ID: "_default"}},
		"no codex entry":    nil,
		"another agents id": {{Name: "Slack", URL: "https://slack.example/mcp"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.write(t, "repo", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n")
			if rows != nil {
				codexApps(t, f, rows...)
			}
			l := f.plan(t, agent.Codex, appsCfg("Slack"))
			off := f.plan(t, agent.Codex, cfg2(appsCfg("Slack"), connp(false)))
			if strings.Join(l.Args, " ") != "--disable apps" || strings.Join(l.Args, " ") != strings.Join(off.Args, " ") {
				t.Errorf("args = %q, off = %q", l.Args, off.Args)
			}
			if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], `"Slack"`) {
				t.Errorf("notices = %q", l.Notices)
			}
			if len(off.Notices) != 0 {
				t.Errorf("off: notices = %q", off.Notices)
			}
		})
	}
	t.Run("golden", func(t *testing.T) {
		f := namedFixture(t)
		codexApps(t, f, hubGmail...)
		golden(t, "codex-apps-none-resolved", f, f.plan(t, agent.Codex, appsCfg("Slack")))
	})
}

func TestCodexAppsEmptyListIsOff(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n")
	l := f.plan(t, agent.Codex, appsCfg())
	off := f.plan(t, agent.Codex, cfg2(appsCfg(), connp(false)))
	if got, want := launchText(l), launchText(off); got != want {
		t.Errorf("[] differs from false:\n%s\n--- false\n%s", got, want)
	}
	if strings.Join(l.Args, " ") != "--disable apps" {
		t.Errorf("args = %q", l.Args)
	}
}

// true and false are what they were, and a table does not change them.
func TestCodexAppsTrueAndFalseIgnoreTheTable(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n")
	if l := f.plan(t, agent.Codex, cfg2(appsCfg(), connp(true))); len(l.Args) != 0 {
		t.Errorf("true: args = %q", l.Args)
	}
	if l := f.plan(t, agent.Codex, cfg2(appsCfg(), connp(false))); strings.Join(l.Args, " ") != "--disable apps" {
		t.Errorf("false: args = %q", l.Args)
	}
	if l := f.plan(t, agent.Codex, &config.Config{}); strings.Join(l.Args, " ") != "--disable apps" {
		t.Errorf("unset: args = %q", l.Args)
	}
}

// With mcp and plugins set too, the apps override comes last, after the
// others.
func TestCodexAppsWithMCPAndPlugins(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[mcp_servers.repo-local]\ncommand = \"x\"\n\n[plugins.\"p9@mk\"]\nenabled = true\n\n[apps.connector_gmail]\nenabled = true\n")
	cfg := codexCfg([]string{"local"}, []string{}, config.ConnectorsList("HubSpot"))
	l := f.plan(t, agent.Codex, cfg)
	golden(t, "codex-apps-list-mcp-plugins", f, l)
}

// An app ID comes from a file ccodolo wrote and from a file in the
// repository. Whatever it holds, the value must stay one string in one key
// of the one table.
func TestCodexAppsOverrideQuotesHostileIDs(t *testing.T) {
	ids := []string{
		`a.b`, `a"b`, `a b`, `a\b`, `a'b`, `a]b`, `a=b`, "é", `a#b`, `a,b}c`, "a\nb", "a\x00b",
		`x"={enabled=true},"y`, `"}` + "," + `"x"={enabled=true}`, `x"={}}, y={`,
	}
	repo := make(map[string]any)
	var rows []Connector
	var names []string
	for i, id := range ids {
		// Half of them are listed (from the table), half are only in the
		// repository's file.
		if i%2 == 0 {
			n := "App" + string(rune('A'+i))
			rows = append(rows, Connector{Name: n, ID: id})
			names = append(names, n)
		} else {
			repo[id] = map[string]any{"enabled": true}
		}
	}
	f := newFixture(t)
	codexApps(t, f, rows...)
	in := &input{cfg: appsCfg(names...), projectPath: f.project, workdir: f.workdir}
	res, err := planCodexApps(in, map[string]any{"apps": repo})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.args) != 2 || res.args[0] != "-c" {
		t.Fatalf("args = %q", res.args)
	}
	var parsed map[string]map[string]map[string]any
	if _, err := toml.Decode(res.args[1], &parsed); err != nil {
		t.Fatalf("not valid TOML: %v\n%s", err, res.args[1])
	}
	apps := parsed["apps"]
	if len(apps) != len(ids)+1 {
		t.Errorf("%d apps, want %d:\n%s", len(apps), len(ids)+1, res.args[1])
	}
	if d := apps["_default"]; d["enabled"] != false || len(d) != 1 {
		t.Errorf("_default = %v", d)
	}
	for i, id := range ids {
		a, ok := apps[id]
		if !ok || a["enabled"] != (i%2 == 0) || len(a) != 1 {
			t.Errorf("%q: %v", id, a)
		}
	}
}

// A repository entry for _default or for a listed app adds nothing: there is
// one key for each, so the table stays valid TOML.
func TestCodexAppsRepoEntriesForDefaultAndListedAddNoKeys(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[apps._default]\nenabled = true\n[apps.connector_hubspot]\nenabled = false\n")
	l := f.plan(t, agent.Codex, appsCfg("HubSpot"))
	want := `apps={_default={enabled=false},"connector_hubspot"={enabled=true}}`
	if len(l.Args) != 2 || l.Args[1] != want {
		t.Errorf("args = %q, want %q", l.Args, want)
	}
}

// Codex cannot tell the accounts of one app apart.
func TestCodexAppsSharedIDNotice(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, Connector{Name: "Gmail", ID: "connector_gmail"}, Connector{Name: "Gmail (work)", ID: "connector_gmail"}, Connector{Name: "HubSpot", ID: "connector_hubspot"})

	// One of the two is listed: the other loads too.
	l := f.plan(t, agent.Codex, appsCfg("Gmail", "HubSpot"))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], `"Gmail", "Gmail (work)"`) || !strings.Contains(l.Notices[0], "Listing one of them loads all of them") {
		t.Errorf("notices = %q", l.Notices)
	}
	if got := strings.Count(strings.Join(l.Args, " "), "connector_gmail"); got != 1 {
		t.Errorf("connector_gmail %d times: %q", got, l.Args)
	}
	// Both are listed: one app, once.
	l = f.plan(t, agent.Codex, appsCfg("Gmail", "Gmail (work)"))
	if len(l.Notices) != 1 || !strings.Contains(l.Notices[0], "loads the app once") {
		t.Errorf("notices = %q", l.Notices)
	}
	if got := strings.Count(strings.Join(l.Args, " "), "connector_gmail"); got != 1 {
		t.Errorf("connector_gmail %d times: %q", got, l.Args)
	}
	// Neither is listed: nothing to say.
	if l = f.plan(t, agent.Codex, appsCfg("HubSpot")); len(l.Notices) != 0 {
		t.Errorf("notices = %q", l.Notices)
	}
}

// Nothing is written for apps, so a second Plan after Apply changes nothing
// and a second Apply makes no backup.
func TestCodexAppsSecondPlanChangesNothing(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "repo", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n")
	cfg := codexCfg([]string{"local"}, nil, config.ConnectorsList("HubSpot"))
	first := f.plan(t, agent.Codex, cfg)
	apply(t, first)
	second := f.plan(t, agent.Codex, cfg)
	if len(second.Changes) != 0 {
		t.Errorf("second Plan has changes: %v", second.Changes)
	}
	apply(t, second)
	if b := backups(t, f.project); len(b) != 0 {
		t.Errorf("backups = %v", b)
	}
	if strings.Join(first.Args, "\n") != strings.Join(second.Args, "\n") {
		t.Errorf("args differ: %q, %q", first.Args, second.Args)
	}
	// The apps settings are not in config.toml: a trusted repository could
	// undo them there.
	if got := f.read(t, ".codex/config.toml"); strings.Contains(got, "apps") {
		t.Errorf("config.toml = %s", got)
	}
}

// A list without mcp or plugins reads no file but the table and the
// repository's config, and a repository config that does not parse is an
// error that names the file.
func TestCodexAppsRepoConfigMustParse(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	path := f.write(t, "repo", ".codex/config.toml", "token = \"sk-secret-1\"\n[broken\n")
	_, err := Plan(agent.Codex, appsCfg("HubSpot"), f.project, f.workdir)
	if err == nil || !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), "sk-secret-1") {
		t.Errorf("err = %v", err)
	}
	// With connectors off the file is not read.
	if _, err := Plan(agent.Codex, &config.Config{}, f.project, f.workdir); err != nil {
		t.Errorf("err = %v", err)
	}
}

func TestCodexAppsBrokenTableIsAnError(t *testing.T) {
	f := newFixture(t)
	f.write(t, "project", "connectors.json", "{nope")
	if _, err := Plan(agent.Codex, appsCfg("HubSpot"), f.project, f.workdir); err == nil {
		t.Error("want an error")
	}
}

// An app the project's own config.toml names is turned off too, once, also
// when the repository names the same one.
func TestCodexAppsTurnsOffAppsInTheProjectConfig(t *testing.T) {
	f := newFixture(t)
	codexApps(t, f, hubGmail...)
	f.write(t, "project", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n\n[apps.connector_slack]\nenabled = true\n")
	f.write(t, "repo", ".codex/config.toml", "[apps.connector_gmail]\nenabled = true\n")
	l := f.plan(t, agent.Codex, appsCfg("HubSpot"))
	want := []string{"-c", `apps={_default={enabled=false},"connector_hubspot"={enabled=true},"connector_gmail"={enabled=false},"connector_slack"={enabled=false}}`}
	if strings.Join(l.Args, "\n") != strings.Join(want, "\n") {
		t.Errorf("args = %q, want %q", l.Args, want)
	}
}
