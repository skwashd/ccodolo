package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// testHostKey is shaped like an ed25519 host key and is nobody's.
const testHostKey = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIExampleExampleExampleExampleExampleExampleE"

func bptr(b bool) *bool { return &b }

// gitOn is a section that is on and valid, with one host.
func gitOn() *GitConfig {
	return &GitConfig{
		Key: "op://Private/GitHub/private key", Name: "Dave Example", Email: "dave@example.com",
		Hosts: []GitHost{{Host: "github.com", Push: []string{"me/app"}}},
	}
}

func TestGitEnabled(t *testing.T) {
	for _, tc := range []struct {
		name string
		g    *GitConfig
		want bool
	}{
		{"absent", nil, false},
		{"empty", &GitConfig{}, false},
		{"only gateway_image", &GitConfig{GatewayImage: "mirror.example.com/gw"}, false},
		{"key", &GitConfig{Key: "~/.ssh/id_ed25519"}, true},
		{"key, enabled true", &GitConfig{Key: "~/.ssh/id_ed25519", Enabled: bptr(true)}, true},
		{"key, enabled false", &GitConfig{Key: "~/.ssh/id_ed25519", Enabled: bptr(false)}, false},
		{"enabled alone", &GitConfig{Enabled: bptr(true)}, false},
	} {
		if got := (&Config{Git: tc.g}).GitEnabled(); got != tc.want {
			t.Errorf("%s: GitEnabled = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestGitSignDefaultsOn(t *testing.T) {
	if !(&GitConfig{}).SignOn() || !(&GitConfig{Sign: bptr(true)}).SignOn() || (&GitConfig{Sign: bptr(false)}).SignOn() {
		t.Error("sign should default to true")
	}
	g := &GitConfig{Key: "k"}
	if g.SigningKeyRef() != "k" {
		t.Error("key should sign when signing_key is unset")
	}
	g.SigningKey = "s"
	if g.SigningKeyRef() != "s" {
		t.Error("signing_key should win")
	}
}

func TestMergeGitAbsentStaysAbsent(t *testing.T) {
	m := Merge(&Config{Agent: "claude"}, &Config{})
	if m.Git != nil || m.GitOrigins != nil {
		t.Errorf("Git = %+v, origins = %+v: a config with no [git] should merge to none", m.Git, m.GitOrigins)
	}
}

func TestMergeGitSingleValues(t *testing.T) {
	global := &Config{Git: &GitConfig{
		Key: "g-key", SigningKey: "g-sign", Name: "G Name", Email: "g@x", Sign: bptr(true),
		GatewayImage: "g/img", Enabled: bptr(true),
	}}
	project := &Config{Git: &GitConfig{
		Key: "p-key", SigningKey: "p-sign", Name: "P Name", Email: "p@x", Sign: bptr(false),
		GatewayImage: "p/img", Enabled: bptr(false),
	}}
	m := Merge(global, project)
	want := *project.Git
	if !reflect.DeepEqual(*m.Git, want) {
		t.Errorf("project did not override every key: %+v", *m.Git)
	}
	for _, k := range []string{"key", "signing_key", "name", "email", "sign", "gateway_image", "enabled"} {
		if m.GitOrigin(k) != OriginProject {
			t.Errorf("origin of %s = %s, want project", k, m.GitOrigin(k))
		}
	}

	// A project that sets nothing leaves the global values.
	m = Merge(global, &Config{Git: &GitConfig{}})
	if !reflect.DeepEqual(*m.Git, *global.Git) {
		t.Errorf("merge changed the global values: %+v", *m.Git)
	}
	if m.GitOrigin("key") != OriginGlobal || m.GitOrigin("sign") != OriginGlobal {
		t.Error("origins should be global")
	}
	m = Merge(global, &Config{})
	if !reflect.DeepEqual(*m.Git, *global.Git) {
		t.Errorf("no project [git]: %+v", *m.Git)
	}
}

func TestMergeGitEnabledFalseTurnsGlobalOff(t *testing.T) {
	global := &Config{Git: gitOn()}
	m := Merge(global, &Config{Git: &GitConfig{Enabled: bptr(false)}})
	if m.GitEnabled() {
		t.Error("enabled = false in the project should turn the global section off")
	}
	if err := ValidateMerged(m); err != nil {
		t.Errorf("a section that is off should validate: %v", err)
	}
	// And the other way: a global off with no project section stays off.
	off := gitOn()
	off.Enabled = bptr(false)
	if Merge(&Config{Git: off}, &Config{}).GitEnabled() {
		t.Error("a global section that is off should stay off")
	}
}

func TestMergeGitHosts(t *testing.T) {
	global := &Config{Git: &GitConfig{Hosts: []GitHost{
		{Host: "github.com", Push: []string{"g/push"}, Fetch: []string{"g/fetch"}, Public: bptr(true), HostKey: testHostKey},
		{Host: "git.example.com", Port: 2222, Push: []string{"g/other"}},
	}}}
	project := &Config{Git: &GitConfig{Hosts: []GitHost{
		{Host: "GitHub.com", Push: []string{"p/push"}},
		{Host: "git.example.com", Push: []string{"p/other-port"}}, // port 22: a different host
		{Host: "gitlab.com", Fetch: []string{"grp/sub/repo"}},
	}}}
	m := Merge(global, project)
	if len(m.Git.Hosts) != 4 {
		t.Fatalf("hosts = %+v, want 4 (a host is its name and port)", m.Git.Hosts)
	}

	gh := m.Git.Hosts[0]
	if gh.Host != "GitHub.com" || !slices.Equal(gh.Push, []string{"p/push"}) {
		t.Errorf("project push should replace the global list: %+v", gh)
	}
	if !slices.Equal(gh.Fetch, []string{"g/fetch"}) || gh.Public == nil || !*gh.Public || gh.HostKey != testHostKey {
		t.Errorf("fields the project does not set should keep the global value: %+v", gh)
	}
	for key, want := range map[string]StepOrigin{"push": OriginProject, "fetch": OriginGlobal, "public": OriginGlobal, "host_key": OriginGlobal} {
		if got := m.GitHostOrigin(0, key); got != want {
			t.Errorf("origin of github.com %s = %s, want %s", key, got, want)
		}
	}

	// A host the project does not mention is kept whole.
	if h := m.Git.Hosts[1]; h.Host != "git.example.com" || h.Port != 2222 || !slices.Equal(h.Push, []string{"g/other"}) {
		t.Errorf("global only host = %+v", h)
	}
	if m.GitHostOrigin(1, "push") != OriginGlobal || m.GitHostOrigin(1, "port") != OriginGlobal {
		t.Error("global only host should be global")
	}
	if h := m.Git.Hosts[2]; h.Port != 0 || !slices.Equal(h.Push, []string{"p/other-port"}) {
		t.Errorf("same name, other port = %+v", h)
	}
	if h := m.Git.Hosts[3]; h.Host != "gitlab.com" || !slices.Equal(h.Fetch, []string{"grp/sub/repo"}) || m.GitHostOrigin(3, "host") != OriginProject {
		t.Errorf("project only host = %+v", h)
	}
}

func TestMergeGitPushInOneFileAndInBoth(t *testing.T) {
	host := func(push []string) *Config {
		return &Config{Git: &GitConfig{Hosts: []GitHost{{Host: "github.com", Push: push}}}}
	}
	for _, tc := range []struct {
		name            string
		global, project []string
		want            []string
	}{
		{"global only", []string{"a/b"}, nil, []string{"a/b"}},
		{"project only", nil, []string{"c/d"}, []string{"c/d"}},
		{"both: replaced, not united", []string{"a/b", "a/c"}, []string{"c/d"}, []string{"c/d"}},
		{"project empty list means none", []string{"a/b"}, []string{}, []string{}},
		{"neither", nil, nil, nil},
	} {
		got := Merge(host(tc.global), host(tc.project)).Git.Hosts[0].Push
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: push = %#v, want %#v", tc.name, got, tc.want)
		}
	}
}

func TestMergeGitSharesNothing(t *testing.T) {
	global := &Config{Git: &GitConfig{Sign: bptr(true), Hosts: []GitHost{{Host: "github.com", Push: []string{"a/b"}, Public: bptr(true)}}}}
	m := Merge(global, &Config{})
	m.Git.Hosts[0].Push[0] = "changed/it"
	*m.Git.Hosts[0].Public = false
	*m.Git.Sign = false
	if global.Git.Hosts[0].Push[0] != "a/b" || !*global.Git.Hosts[0].Public || !*global.Git.Sign {
		t.Error("Merge changed its input")
	}
}

func TestGitAccess(t *testing.T) {
	g := &GitConfig{Key: "k", Hosts: []GitHost{
		{Host: "github.com", Push: []string{"me/app"}, Fetch: []string{"org/lib", "Org/Mixed"}, Public: bptr(true)},
		{Host: "git.example.com", Port: 2222, Push: []string{"grp/sub/repo"}},
		{Host: "closed.example.com", Push: []string{"me/x"}, Public: bptr(false)},
	}}
	for _, tc := range []struct {
		name, host, repo       string
		read, write, viaPublic bool
	}{
		{"in push", "github.com", "me/app", true, true, false},
		{"in push, .git and slash", "github.com", "/me/app.git", true, true, false},
		{"in push, other case", "github.com", "ME/App", true, true, false},
		{"only in fetch", "github.com", "org/lib", true, false, false},
		{"fetch, other case", "github.com", "org/mixed", true, false, false},
		{"unlisted with public", "github.com", "stranger/repo", false, false, true},
		{"unlisted, public false", "closed.example.com", "stranger/repo", false, false, false},
		{"unlisted, no public", "git.example.com:2222", "me/app", false, false, false},
		{"group path in push", "git.example.com:2222", "grp/sub/repo", true, true, false},
		{"port is part of the host", "git.example.com", "grp/sub/repo", false, false, false},
		{"unknown host", "evil.example.com", "me/app", false, false, false},
		{"a prefix is not a match", "github.com", "me/app2", false, false, true},
	} {
		read, write, via := g.Access(tc.host, tc.repo)
		if read != tc.read || write != tc.write || via != tc.viaPublic {
			t.Errorf("%s: Access(%q, %q) = %v %v %v, want %v %v %v", tc.name, tc.host, tc.repo, read, write, via, tc.read, tc.write, tc.viaPublic)
		}
	}
	off := *g
	off.Enabled = bptr(false)
	if r, w, v := off.Access("github.com", "me/app"); r || w || v {
		t.Error("a section that is off allows nothing")
	}
	if r, w, v := (*GitConfig)(nil).Access("github.com", "me/app"); r || w || v {
		t.Error("no section allows nothing")
	}
}

// Two projects can use one key, and neither can reach the other's repositories.
func TestGitAccessTwoProjectsOneKey(t *testing.T) {
	global := &Config{Git: &GitConfig{Key: "op://Private/GitHub/key", Name: "N", Email: "e@x"}}
	projectA := Merge(global, &Config{Git: &GitConfig{Hosts: []GitHost{{Host: "github.com", Push: []string{"client-a/app"}}}}})
	projectB := Merge(global, &Config{Git: &GitConfig{Hosts: []GitHost{{Host: "github.com", Push: []string{"client-b/app"}}}}})
	if projectA.Git.Key != projectB.Git.Key {
		t.Fatal("the projects should share a key")
	}
	if r, w, _ := projectA.Git.Access("github.com", "client-a/app"); !r || !w {
		t.Error("project A should reach its own repository")
	}
	if r, w, v := projectA.Git.Access("github.com", "client-b/app"); r || w || v {
		t.Error("project A reached project B's repository")
	}
	if r, w, v := projectB.Git.Access("github.com", "client-a/app"); r || w || v {
		t.Error("project B reached project A's repository")
	}
}

func TestValidateGit(t *testing.T) {
	long := strings.Repeat("a", 254)
	for _, tc := range []struct {
		name   string
		mutate func(g *GitConfig)
		want   string // empty means valid
	}{
		{"valid", func(g *GitConfig) {}, ""},
		{"key as home path", func(g *GitConfig) { g.Key = "~/.ssh/id_ed25519" }, ""},
		{"key as absolute path", func(g *GitConfig) { g.Key = "/home/me/.ssh/id" }, ""},
		{"relative key", func(g *GitConfig) { g.Key = "id_ed25519" }, "invalid [git] key"},
		{"key in the working directory", func(g *GitConfig) { g.Key = "./id" }, "invalid [git] key"},
		{"empty op reference", func(g *GitConfig) { g.Key = "op://" }, "invalid [git] key"},
		{"bad signing_key", func(g *GitConfig) { g.SigningKey = "sign.key" }, "invalid [git] signing_key"},
		{"good signing_key", func(g *GitConfig) { g.SigningKey = "op://Private/Sign/key" }, ""},
		{"name with newline", func(g *GitConfig) { g.Name = "A\nB" }, "invalid [git] name"},
		{"name with <", func(g *GitConfig) { g.Name = "A <b" }, "invalid [git] name"},
		{"email with >", func(g *GitConfig) { g.Email = "a@b>" }, "invalid [git] email"},
		{"email with a leading space", func(g *GitConfig) { g.Email = " a@b.c" }, "git would write it differently"},
		{"email with a trailing comma", func(g *GitConfig) { g.Email = "a@b.c," }, "git would write it differently"},
		{"email in quotes", func(g *GitConfig) { g.Email = `"a@b.c"` }, "git would write it differently"},
		{"email with a dot at the end is kept by git", func(g *GitConfig) { g.Email = "a@b.c." }, ""},
		{"missing name", func(g *GitConfig) { g.Name = "" }, "no name"},
		{"missing email", func(g *GitConfig) { g.Email = "" }, "no email"},
		{"host with scheme", func(g *GitConfig) { g.Hosts[0].Host = "https://github.com" }, "invalid [[git.hosts]] host"},
		{"host with user", func(g *GitConfig) { g.Hosts[0].Host = "git@github.com" }, "invalid [[git.hosts]] host"},
		{"host with port", func(g *GitConfig) { g.Hosts[0].Host = "github.com:22" }, `Set the port with "port"`},
		{"host with path", func(g *GitConfig) { g.Hosts[0].Host = "github.com/me" }, "invalid [[git.hosts]] host"},
		{"empty host", func(g *GitConfig) { g.Hosts[0].Host = "" }, "no host"},
		{"host too long", func(g *GitConfig) { g.Hosts[0].Host = long }, "invalid [[git.hosts]] host"},
		{"ip host", func(g *GitConfig) { g.Hosts[0].Host = "10.0.0.5" }, ""},
		{"ipv6 host", func(g *GitConfig) { g.Hosts[0].Host = "::1" }, ""},
		{"port too big", func(g *GitConfig) { g.Hosts[0].Port = 70000 }, "port 70000"},
		{"negative port", func(g *GitConfig) { g.Hosts[0].Port = -1 }, "port -1"},
		{"push without owner", func(g *GitConfig) { g.Hosts[0].Push = []string{"app"} }, "no owner"},
		{"push with ..", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/../you"} }, `".."`},
		{"push with .", func(g *GitConfig) { g.Hosts[0].Fetch = []string{"me/."} }, `"."`},
		{"push with wildcard", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/*"} }, "wildcards"},
		{"push with leading slash", func(g *GitConfig) { g.Hosts[0].Push = []string{"/me/app"} }, "starts with /"},
		{"push with .git", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/app.git"} }, ".git"},
		{"fetch with .git", func(g *GitConfig) { g.Hosts[0].Fetch = []string{"me/app.git"} }, ".git"},
		{"push with empty part", func(g *GitConfig) { g.Hosts[0].Push = []string{"me//app"} }, "empty part"},
		{"push with trailing slash", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/app/"} }, "empty part"},
		{"push with space", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/my app"} }, "character"},
		{"empty push entry", func(g *GitConfig) { g.Hosts[0].Push = []string{""} }, "empty"},
		{"gitlab group", func(g *GitConfig) { g.Hosts[0].Push = []string{"group/sub/deep/repo"} }, ""},
		{"dots in a name", func(g *GitConfig) { g.Hosts[0].Push = []string{"me/my.repo-name_1"} }, ""},
		{"good host_key", func(g *GitConfig) { g.Hosts[0].HostKey = testHostKey }, ""},
		{"host_key with comment", func(g *GitConfig) { g.Hosts[0].HostKey = testHostKey + " git.example.com" }, ""},
		{"host_key, no type", func(g *GitConfig) { g.Hosts[0].HostKey = "AAAAC3NzaC1lZDI1NTE5AAAAIExample" }, "host_key"},
		{"host_key, bad base64", func(g *GitConfig) { g.Hosts[0].HostKey = "ssh-ed25519 AAAA=AAA" }, "host_key"},
		{"host_key, one word", func(g *GitConfig) { g.Hosts[0].HostKey = "ssh-ed25519" }, "host_key"},
		{"host_key, SHA256 fingerprint", func(g *GitConfig) { g.Hosts[0].HostKey = "SHA256:abc" }, "host_key"},
		{"host listed twice", func(g *GitConfig) { g.Hosts = append(g.Hosts, GitHost{Host: "GITHUB.com"}) }, "more than once"},
		{"same host, other port", func(g *GitConfig) { g.Hosts = append(g.Hosts, GitHost{Host: "github.com", Port: 443}) }, ""},
		{"port 22 spelled out twice", func(g *GitConfig) { g.Hosts = append(g.Hosts, GitHost{Host: "github.com", Port: 22}) }, "more than once"},
		{"no hosts, sign on", func(g *GitConfig) { g.Hosts = nil }, ""},
		{"no hosts, sign off", func(g *GitConfig) { g.Hosts, g.Sign = nil, bptr(false) }, "do nothing"},
		{"hosts, sign off", func(g *GitConfig) { g.Sign = bptr(false) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := gitOn()
			tc.mutate(g)
			merged := &Config{Git: g}
			err := ValidateMerged(merged)
			switch {
			case tc.want == "" && err != nil:
				t.Errorf("unexpected error: %v", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestValidateGitWithoutKey(t *testing.T) {
	for _, tc := range []struct {
		name string
		g    *GitConfig
		want string
	}{
		{"only gateway_image", &GitConfig{GatewayImage: "mirror.example.com/gw"}, ""},
		{"gateway_image and enabled", &GitConfig{GatewayImage: "m/gw", Enabled: bptr(true)}, ""},
		{"empty section", &GitConfig{}, ""},
		{"name", &GitConfig{Name: "N"}, "sets name but has no key, so nothing would be protected"},
		{"email and sign", &GitConfig{Email: "e@x", Sign: bptr(true)}, "email, sign"},
		{"signing_key", &GitConfig{SigningKey: "~/.ssh/s"}, "signing_key"},
		{"hosts", &GitConfig{Hosts: []GitHost{{Host: "github.com"}}}, "hosts"},
		{"enabled false skips the check", &GitConfig{Enabled: bptr(false), Name: "N", Hosts: []GitHost{{Host: "github.com"}}}, ""},
	} {
		err := ValidateMerged(&Config{Git: tc.g})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: unexpected error: %v", tc.name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: error = %v, want it to contain %q", tc.name, err, tc.want)
		}
	}
	if (&Config{Git: &GitConfig{GatewayImage: "m/gw"}}).GitEnabled() {
		t.Error("a section with only gateway_image must not be on")
	}
}

// A single file is checked for its own mistakes only: name and email may come
// from the global file, and the key may too.
func TestValidateGitOneFileNeedsNothingFromTheOther(t *testing.T) {
	project := &Config{Git: &GitConfig{Hosts: []GitHost{{Host: "github.com", Push: []string{"me/app"}}}}}
	if err := Validate(project); err != nil {
		t.Errorf("project file alone: %v", err)
	}
	global := &Config{Git: &GitConfig{Key: "~/.ssh/id", Name: "N", Email: "e@x"}}
	if err := ValidateMerged(Merge(global, project)); err != nil {
		t.Errorf("merged: %v", err)
	}
	if err := ValidateMerged(Merge(&Config{}, project)); err == nil || !strings.Contains(err.Error(), "no key") {
		t.Errorf("hosts with no key anywhere should stop: %v", err)
	}
	// A bad entry is found in one file, whichever file it is.
	bad := &Config{Git: &GitConfig{Hosts: []GitHost{{Host: "github.com", Push: []string{"me/*"}}}}}
	if err := Validate(bad); err == nil {
		t.Error("a bad push entry should fail on one file")
	}
}

func TestGitSaveAndLoad(t *testing.T) {
	cfg := &Config{Agent: "claude", Git: &GitConfig{
		Enabled: bptr(true), Key: "op://Private/GitHub/private key", SigningKey: "~/.ssh/sign",
		Name: "Dave Example", Email: "dave@example.com", Sign: bptr(false),
		GatewayImage: "artifactory.example.com/docker-remote/skwashd/ccodolo-git-gateway",
		Hosts: []GitHost{
			{Host: "github.com", Push: []string{"me/app"}, Fetch: []string{}, Public: bptr(true)},
			{Host: "git.example.com", Port: 2222, HostKey: testHostKey},
		},
	}}
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, cfg) {
		t.Errorf("round trip differs\n got: %+v\nwant: %+v", got.Git, cfg.Git)
	}
	if got.Git.Hosts[0].Fetch == nil || got.Git.Hosts[1].Push != nil {
		t.Errorf("an empty list and an unset list must stay different: %+v", got.Git.Hosts)
	}
}

// A config without [git] is saved byte for byte as it was before the
// section existed.
func TestSaveWithoutGitIsUnchanged(t *testing.T) {
	tmux := true
	cfg := &Config{
		Agent: "claude", Runtime: "docker", Tmux: &tmux,
		Tools:           map[string]string{"python": "3.12"},
		Volumes:         []Volume{{Host: "/a", Container: "/b"}},
		Environment:     map[string]string{"A": "b"},
		PassthroughVars: []string{"X"}, Ports: []string{"80"}, MCP: []string{},
	}
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	// Captured before the [git] section was added.
	want := "agent = \"claude\"\nruntime = \"docker\"\ntmux = true\npassthrough_vars = [\"X\"]\nports = [\"80\"]\nmcp = []\n\n[tools]\n  python = \"3.12\"\n\n[build]\n\n[[volumes]]\n  host = \"/a\"\n  container = \"/b\"\n\n[environment]\n  A = \"b\"\n"
	if string(got) != want {
		t.Errorf("saved config changed:\n%q\nwant\n%q", got, want)
	}
	// An empty section is not a missing one: it is written.
	cfg.Git = &GitConfig{}
	if err := Save(cfg, path); err != nil {
		t.Fatal(err)
	}
	got, _ = os.ReadFile(path)
	if !strings.Contains(string(got), "[git]") {
		t.Errorf("an empty [git] was dropped:\n%s", got)
	}
}

func TestLoadGitFromFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ccodolo.toml")
	text := `[git]
key = "~/.ssh/id_ed25519"
name = "Dave Example"
email = "dave@example.com"

[[git.hosts]]
host = "github.com"
push = ["me/app"]
public = false

[[git.hosts]]
host = "git.example.com"
port = 2222
`
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.GitEnabled() || len(cfg.Git.Hosts) != 2 || cfg.Git.Hosts[1].Port != 2222 || cfg.Git.Hosts[0].Fetch != nil {
		t.Errorf("git = %+v", cfg.Git)
	}
	if err := ValidateMerged(cfg); err != nil {
		t.Error(err)
	}
	// A misspelt key is an error, as for the rest of the file.
	if err := os.WriteFile(path, []byte("[git]\nkeys = \"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadFile(path); err == nil || !strings.Contains(err.Error(), "git.keys") {
		t.Errorf("unknown key error = %v", err)
	}
}

func TestAccessCaseRuleByHost(t *testing.T) {
	g := &GitConfig{Key: "k", Hosts: []GitHost{
		{Host: "github.com", Push: []string{"Acme/App"}},
		{Host: "git.example.com", Push: []string{"team/app"}},
		{Host: "github.com", Port: 2222, Push: []string{"team/app"}},
	}}
	// A known forge folds ASCII case and drops a leading slash and .git.
	for _, repo := range []string{"acme/app.git", "ACME/APP", "/acme/app"} {
		if r, w, _ := g.Access("github.com", repo); !r || !w {
			t.Errorf("github.com %q should match Acme/App", repo)
		}
	}
	// Any other host compares exactly, so Team/App is another repository.
	if r, w, _ := g.Access("git.example.com", "team/app.git"); !r || !w {
		t.Error("a trailing .git should be dropped on any host")
	}
	for _, repo := range []string{"Team/App", "team/APP", "/team/app"} {
		if r, w, v := g.Access("git.example.com", repo); r || w || v {
			t.Errorf("git.example.com %q must not match team/app", repo)
		}
	}
	// A known forge on another port is not a known forge.
	if r, _, _ := g.Access("github.com:2222", "Team/App"); r {
		t.Error("github.com on port 2222 must compare exactly")
	}
	if r, _, _ := g.Access("github.com:2222", "team/app"); !r {
		t.Error("exact match should still work")
	}
	if !KnownForge("GitHub.com") || !KnownForge("gitlab.com") || !KnownForge("bitbucket.org") || !KnownForge("codeberg.org") {
		t.Error("the four forges should be known")
	}
	if KnownForge("github.com:2222") || KnownForge("git.example.com") {
		t.Error("another port, or another host, is not a known forge")
	}
	if NormalizeRepository(true, "/Acme/App.git") != "acme/app" || NormalizeRepository(false, "/Acme/App.git") != "/Acme/App" {
		t.Error("NormalizeRepository rules differ from the documented ones")
	}
}

func TestAccessRefusesOddRepositories(t *testing.T) {
	g := &GitConfig{Key: "k", Hosts: []GitHost{{Host: "github.com", Public: bptr(true)}, {Host: "git.example.com", Public: bptr(true)}}}
	for _, repo := range []string{"", "/", "acme/public/../private", "acme/..", "acme", "acme//app", "acme/app/", "acme/*", "acme/my app", "acme/app.git.git", "//acme/app"} {
		for _, host := range []string{"github.com", "git.example.com"} {
			if r, w, v := g.Access(host, repo); r || w || v {
				t.Errorf("Access(%s, %q) = %v %v %v, want all false", host, repo, r, w, v)
			}
		}
	}
	if _, _, v := g.Access("github.com", "acme/public"); !v {
		t.Error("a valid unlisted name should still reach the public branch")
	}
}

func TestKeyErrorsNeverShowTheValue(t *testing.T) {
	secret := "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmUAAAAEbm9uZQ\n-----END OPENSSH PRIVATE KEY-----"
	for _, field := range []string{"key", "signing_key"} {
		g := gitOn()
		if field == "key" {
			g.Key = secret
		} else {
			g.SigningKey = secret
		}
		err := ValidateMerged(&Config{Git: g})
		if err == nil {
			t.Fatalf("%s: a pasted key was accepted", field)
		}
		for _, part := range []string{"BEGIN", "b3BlbnNz", "PRIVATE", "END"} {
			if strings.Contains(err.Error(), part) {
				t.Errorf("%s: error shows part of the value: %v", field, err)
			}
		}
		if !strings.Contains(err.Error(), field) {
			t.Errorf("error should name %s: %v", field, err)
		}
	}
	// A single line value, such as a relative path or a key body, is hidden too.
	g := gitOn()
	g.Key = "AAAAC3NzaC1lZDI1NTE5secretbody"
	if err := ValidateMerged(&Config{Git: g}); err == nil || strings.Contains(err.Error(), "secretbody") {
		t.Errorf("error = %v", err)
	}
}

func TestNumericHostNamesRefused(t *testing.T) {
	for _, host := range []string{"127.1", "2130706433", "0x7f.1", "0x7f000001", "017700000001", "host.123", "10.1.2", "1"} {
		g := gitOn()
		g.Hosts = []GitHost{{Host: host}}
		if err := ValidateMerged(&Config{Git: g}); err == nil || !strings.Contains(err.Error(), "can be read as an address") {
			t.Errorf("host %q: error = %v", host, err)
		}
	}
	for _, host := range []string{"10.0.0.5", "::1", "github.com", "a1.example.com", "123.example.com", "x0x.example.com", "example.0x1.com", "api.0x.org", "0xacme.example.com", "host.123x"} {
		g := gitOn()
		g.Hosts = []GitHost{{Host: host}}
		if err := ValidateMerged(&Config{Git: g}); err != nil {
			t.Errorf("host %q: %v", host, err)
		}
	}
}

func TestGatewayImageValidated(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	for _, ok := range []string{
		"skwashd/ccodolo-git-gateway",
		"registry.example.com:5000/ccodolo-proxy",
		"registry.example.com:5000/ccodolo-proxy:1.2.3",
		"registry.example.com/a/b/ccodolo-proxy@" + digest,
		"registry.example.com:5000/a/ccodolo-proxy:v1@" + digest,
		"artifactory.example.com/docker-remote/skwashd/ccodolo-git-gateway",
		"docker.io/skwashd/ccodolo-git-gateway",
	} {
		g := &GitConfig{GatewayImage: ok}
		if err := ValidateMerged(&Config{Git: g}); err != nil {
			t.Errorf("%q should be accepted: %v", ok, err)
		}
	}
	for _, bad := range []string{
		"--privileged", "-v", "a b", "a\tb", "image\nname", "image\x00", "reg/a:", "reg/a@sha256:xyz", "reg.example.com/UPPER", "a//b", "/a/b", "a/b:tag:tag", "reg.example.com:abc/a",
	} {
		g := &GitConfig{GatewayImage: bad}
		if err := ValidateMerged(&Config{Git: g}); err == nil || !strings.Contains(err.Error(), "gateway_image") {
			t.Errorf("%q: error = %v", bad, err)
		}
	}
}

// A host that one file lists twice is caught by Load, which the launch, --build-only
// and --exec use, because Merge would have folded the two entries.
func TestLoadCatchesHostListedTwiceInOneFile(t *testing.T) {
	dup := "[git]\nkey = \"~/.ssh/id\"\nname = \"N\"\nemail = \"e@x\"\n\n[[git.hosts]]\nhost = \"github.com\"\npush = [\"a/b\"]\n\n[[git.hosts]]\nhost = \"GitHub.com\"\npush = [\"c/d\"]\n"
	for _, where := range []string{"global", "project"} {
		t.Run(where, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			project := filepath.Join(home, ".ccodolo", "projects", "demo")
			if err := os.MkdirAll(project, 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(project, "ccodolo.toml")
			if where == "global" {
				path = filepath.Join(home, ".ccodolo", "ccodolo.toml")
				if err := os.WriteFile(filepath.Join(project, "ccodolo.toml"), []byte("agent = \"claude\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(path, []byte(dup), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Load(project)
			if err == nil || !strings.Contains(err.Error(), "more than once") || !strings.Contains(err.Error(), where+" config") {
				t.Errorf("Load error = %v", err)
			}
		})
	}
}

// A project list that replaces a global one is recorded, so the launch can say
// so. A list the global config did not set, and a host only one file has, are
// not replacements.
func TestMergeGitRecordsReplacedLists(t *testing.T) {
	global := &Config{Git: &GitConfig{Hosts: []GitHost{
		{Host: "github.com", Push: []string{"g/push"}, Fetch: []string{}, Public: bptr(true)},
		{Host: "gitlab.com", Push: []string{"g/x"}},
		{Host: "only.example.com", Push: []string{"g/y"}},
	}}}
	project := &Config{Git: &GitConfig{Hosts: []GitHost{
		{Host: "github.com", Push: []string{"p/push"}, Fetch: []string{"p/fetch"}},
		{Host: "gitlab.com", Fetch: []string{"p/lab"}},
		{Host: "mine.example.com", Push: []string{"p/mine"}},
	}}}
	m := Merge(global, project)
	cases := []struct {
		host int
		key  string
		want bool
	}{
		{0, "push", true},    // both set it
		{0, "fetch", true},   // global had an empty list, which counts as set
		{0, "public", false}, // the project left it alone
		{1, "push", false},   // the project did not set it
		{1, "fetch", false},  // the global config had none, so nothing was replaced
		{2, "push", false},   // a global only host
		{3, "push", false},   // a project only host
	}
	for _, tc := range cases {
		if got := m.GitHostReplaced(tc.host, tc.key); got != tc.want {
			t.Errorf("GitHostReplaced(%d, %s) = %v, want %v", tc.host, tc.key, got, tc.want)
		}
	}
	if (&Config{}).GitHostReplaced(0, "push") {
		t.Error("a config with no origins replaced nothing")
	}
}
