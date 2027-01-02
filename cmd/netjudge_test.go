package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
	"github.com/skwashd/ccodolo/internal/secrets"
)

const judgeNet = "\n[network]\nunknown = \"judge\"\npurpose = \"Triage and refine tickets.\"\nallow = [\"docs.example.com\"]\n[network.judge]\nurl = \"http://host.docker.internal:8000\"\nkey = \"JUDGE_API_KEY\"\n"

const judgeKeyValueForTest = "jk-9f8e7d6c5b4a3210"

// A judge on the host works: the proxy has --add-host for it, and for nothing else,
// the key goes to the proxy's load document only, and the launch says what the judge sees.
func TestJudgeOnTheHostLaunch(t *testing.T) {
	t.Setenv("JUDGE_API_KEY", judgeKeyValueForTest)
	f := setupNet(t, "", projectClaude+judgeNet)
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	var load string
	var withHost []string
	for _, c := range f.net.calls {
		if slices.Contains(c.Args, "--add-host") {
			withHost = append(withHost, f.net.label(c.Args))
		}
		if f.net.label(c.Args) == "load-proxy" {
			load = string(c.Stdin)
		}
	}
	if !slices.Equal(withHost, []string{"proxy"}) {
		t.Errorf("--add-host is on %v, want the proxy only", withHost)
	}
	argv := strings.Join(proxyRunArgs(f), " ")
	if !strings.Contains(argv, "--add-host host.docker.internal=host-gateway") {
		t.Errorf("the proxy's argv: %s", argv)
	}
	b64 := base64.StdEncoding.EncodeToString([]byte(judgeKeyValueForTest))
	if !strings.Contains(load, `"judge_key":"`+b64+`"`) {
		t.Errorf("the key is not in the load document")
	}
	if !strings.Contains(load, `"judge":{"url":"http://host.docker.internal:8000","threshold":0.9}`) || !strings.Contains(load, `"purpose":"Triage and refine tickets."`) {
		t.Errorf("the policy in the load document: %s", load)
	}
	// The key is in no argv, no environment of the agent, no output.
	for _, c := range f.net.calls {
		if strings.Contains(strings.Join(c.Args, " "), judgeKeyValueForTest) || strings.Contains(strings.Join(c.Args, " "), b64) {
			t.Errorf("the key is in an argv: %v", c.Args)
		}
	}
	for _, v := range f.runVars {
		if v.Name == "JUDGE_API_KEY" || strings.Contains(v.Value, judgeKeyValueForTest) {
			t.Errorf("the agent was given the judge's key as the variable %s", v.Name)
		}
	}
	if x := f.runExtras; x != nil {
		for _, e := range x.Env {
			if strings.Contains(e, judgeKeyValueForTest) || strings.HasPrefix(e, "JUDGE_API_KEY=") {
				t.Errorf("the agent has the judge's key: %q", e)
			}
		}
		for _, s := range x.Secrets {
			if s.Name == "JUDGE_API_KEY" || strings.Contains(s.Value, judgeKeyValueForTest) {
				t.Errorf("the agent has the judge's key as a secret")
			}
		}
	}
	if strings.Contains(stderr, judgeKeyValueForTest) {
		t.Error("the key is in what the launch prints")
	}
	for _, want := range []string{`unknown = "judge"`, "http://host.docker.internal:8000", "0.90", "A wrong judge will let some leaks through", "first 4 KB of the body", "a guess until it has been"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stderr, "whoever runs it sees these URLs") {
		t.Error("a judge on the host is called remote")
	}
}

// With unknown = "deny", a [network.judge] table changes nothing: no add-host, no key, no
// judge in the load document that the proxy acts on, and no line about it.
func TestJudgeTableIsInertWithoutUnknownJudge(t *testing.T) {
	t.Setenv("JUDGE_API_KEY", judgeKeyValueForTest)
	for _, unknown := range []string{"deny", "allow"} {
		t.Run(unknown, func(t *testing.T) {
			project := strings.Replace(judgeNet, `unknown = "judge"`, `unknown = "`+unknown+`"`, 1)
			f := setupNet(t, "", projectClaude+project)
			var err error
			stderr := captureStderr(t, func() { err = f.launch() })
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range f.net.calls {
				if slices.Contains(c.Args, "--add-host") {
					t.Errorf("--add-host on %v", c.Args)
				}
				if f.net.label(c.Args) == "load-proxy" && strings.Contains(string(c.Stdin), "judge_key") {
					t.Error("a key was loaded")
				}
			}
			if strings.Contains(stderr, "judge") && !strings.Contains(stderr, "Unknown hosts are refused") && unknown == "deny" {
				t.Errorf("stderr: %s", stderr)
			}
			if strings.Contains(stderr, "A wrong judge") {
				t.Errorf("the judge lines are printed with unknown = %s", unknown)
			}
		})
	}
}

// A key named but not set stops the launch before any sidecar, and the message names the
// variable and not a value.
func TestJudgeKeyWithNoValueStopsTheLaunch(t *testing.T) {
	t.Setenv("JUDGE_API_KEY", "")
	f := setupNet(t, "", projectClaude+judgeNet)
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "[network.judge] key names JUDGE_API_KEY, which has no value") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "proxy" {
			t.Error("the proxy was started")
		}
	}
	// A key that only [secrets] has is found there.
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge", Judge: &config.NetworkJudge{URL: "https://j.example.com", Key: "JUDGE_API_KEY"}}}
	if err := checkNetworkJudgeKey(cfg, []secrets.Var{{Name: "JUDGE_API_KEY", Value: "x"}}, func(string) string { return "" }); err != nil {
		t.Errorf("a key in [secrets]: %v", err)
	}
	if err := checkNetworkJudgeKey(cfg, nil, func(n string) string {
		if n == "JUDGE_API_KEY" {
			return "x"
		}
		return ""
	}); err != nil {
		t.Errorf("a key in the environment: %v", err)
	}
	cfg.Network.Unknown = "deny"
	if err := checkNetworkJudgeKey(cfg, nil, func(string) string { return "" }); err != nil {
		t.Errorf("a key that is not used was checked: %v", err)
	}
}

// The key comes out of the secrets that the agent is given, wherever it was found.
func TestTakeJudgeKeyKeepsItFromTheAgent(t *testing.T) {
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge", Judge: &config.NetworkJudge{URL: "https://j.example.com", Key: "JUDGE_API_KEY"}}}
	vars := []secrets.Var{{Name: "A", Value: "1"}, {Name: "JUDGE_API_KEY", Value: "kkk"}, {Name: "B", Value: "2"}}
	key, rest := takeJudgeKey(cfg, vars, func(string) string { return "" })
	if string(key) != "kkk" || len(rest) != 2 || rest[0].Name != "A" || rest[1].Name != "B" {
		t.Errorf("key %q, rest %+v", key, rest)
	}
	if len(vars) != 3 {
		t.Error("the caller's list was changed")
	}
	key, rest = takeJudgeKey(cfg, nil, func(string) string { return "fromenv" })
	if string(key) != "fromenv" || len(rest) != 0 {
		t.Errorf("key %q, rest %+v", key, rest)
	}
	cfg.Network.Judge.Key = ""
	if key, rest := takeJudgeKey(cfg, vars, func(string) string { return "" }); key != nil || len(rest) != 3 {
		t.Errorf("no key: %q %+v", key, rest)
	}
}

// Plain http is for a private or loopback address. A public one stops the launch
// before the build, and https is allowed anywhere with a line that says who sees it.
func TestJudgeAddressRule(t *testing.T) {
	old := judgeResolver
	judgeResolver = func(_ context.Context, host string) ([]netip.Addr, error) {
		switch host {
		case "judge.lan":
			return []netip.Addr{netip.MustParseAddr("10.1.1.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	t.Cleanup(func() { judgeResolver = old })
	mk := func(url string) *config.Config {
		return &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge", Purpose: "x", Judge: &config.NetworkJudge{URL: url}}}
	}
	for url, want := range map[string]string{
		"http://judge.example.com:8000":    "use https",
		"http://93.184.216.34":             "use https",
		"https://judge.example.com":        "",
		"http://judge.lan:8000":            "",
		"http://127.0.0.1:8000":            "",
		"http://host.docker.internal:8000": "",
		"http://localhost:8000":            "",
	} {
		_, err := checkJudgeAddress(context.Background(), mk(url))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: err = %v, want %q", url, err, want)
		}
		if err2 := checkNetworkLoad(mk(url)); (err == nil) != (err2 == nil) {
			t.Errorf("%s: the early check and checkJudgeAddress disagree: %v and %v", url, err, err2)
		}
	}
	r, _ := checkJudgeAddress(context.Background(), mk("https://judge.example.com"))
	if !r.Remote || r.HostGateway {
		t.Errorf("reach = %+v", r)
	}
	r, _ = checkJudgeAddress(context.Background(), mk("http://host.docker.internal:8000"))
	if r.Remote || !r.HostGateway {
		t.Errorf("reach = %+v", r)
	}
	// With unknown = "deny" the table is not looked at.
	c := mk("http://judge.example.com:8000")
	c.Network.Unknown = "deny"
	if _, err := checkJudgeAddress(context.Background(), c); err != nil {
		t.Errorf("deny: %v", err)
	}
}

func TestRemoteJudgeIsSaidAtLaunch(t *testing.T) {
	lines := strings.Join(networkLaunchLines(networkLaunchInfo{Unknown: "judge", Allowed: 3, Judge: &judgeLaunchInfo{URL: "https://judge.example.com", Threshold: 0.8, Remote: true}}), "\n")
	for _, want := range []string{"https://judge.example.com", "0.80", "whoever runs it sees these URLs and bodies", "has still counted against the budget"} {
		if !strings.Contains(lines, want) {
			t.Errorf("lines lack %q:\n%s", want, lines)
		}
	}
}

// The Apple stop for the judge is its own, and stays when the stop for [network] is taken away.
func TestJudgeStopsOnAppleWhateverElse(t *testing.T) {
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge"}}
	err := checkNetworkReady(cfg, docker.RuntimeApple)
	if err == nil {
		t.Fatal("no stop")
	}
	was := appleNetworkVerified
	appleNetworkVerified = true
	t.Cleanup(func() { appleNetworkVerified = was })
	if err := checkNetworkReady(cfg, docker.RuntimeApple); err == nil || !strings.Contains(err.Error(), "Judge Candidates") && !strings.Contains(err.Error(), "settled or tested") {
		t.Errorf("err = %v", err)
	}
}

// judge without a url, or without a purpose, still stops the launch.
func TestJudgeWithoutURLOrPurposeStopsTheLaunch(t *testing.T) {
	for name, tc := range map[string]struct{ net, want string }{
		"no url":     {"\n[network]\nunknown = \"judge\"\npurpose = \"x\"\n", "no [network.judge] url"},
		"no purpose": {"\n[network]\nunknown = \"judge\"\n[network.judge]\nurl = \"http://host.docker.internal:8000\"\n", "no purpose"},
	} {
		t.Run(name, func(t *testing.T) {
			f := setupNet(t, "", projectClaude+tc.net)
			err := f.launch()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v", err)
			}
			if len(f.rec.calls) != 0 {
				t.Errorf("calls = %v: the stop must come before the build", f.rec.calls)
			}
		})
	}
}

const judgeNetProject = "# a comment\nagent = \"claude\"\n\n[network]\nunknown = \"judge\"\npurpose = \"Triage.\"\nallow = [\"docs.example.com\"]\n\n[network.judge]\nurl = \"http://judge.example.com:8000\"\nkey = \"JUDGE_API_KEY\"\n"

// Building a policy never touches the network. net allow, net deny, net log and net status build
// one, and a judge at a name that needs a lookup must not make them look it up, or fail when the
// name does not resolve. Only a launch checks the address.
func TestNetCommandsMakeNoLookupOfTheJudge(t *testing.T) {
	var lookups []string
	old := judgeResolver
	judgeResolver = func(_ context.Context, host string) ([]netip.Addr, error) {
		lookups = append(lookups, host)
		return nil, errors.New("no such host")
	}
	t.Cleanup(func() { judgeResolver = old })
	f := setupNetCmd(t, netCmdGlobal, judgeNetProject)
	f.session("0a0a0a0a", true, `{"time":"2026-12-27T00:00:00Z","kind":"decision","host":"other.test","decision":"refused","code":"judge_refused"}`)
	if out, err := change(f, "api.example.com", false); err != nil {
		t.Fatalf("net allow: %v\n%s", err, out)
	}
	if out, err := change(f, "bad.example.com", true); err != nil {
		t.Fatalf("net deny: %v\n%s", err, out)
	}
	if err := runNetStatus(context.Background(), &bytes.Buffer{}, "triage"); err != nil {
		t.Fatalf("net status: %v", err)
	}
	if err := runNetLog(context.Background(), &bytes.Buffer{}, "triage", false, false); err != nil {
		t.Fatalf("net log: %v", err)
	}
	if len(lookups) != 0 {
		t.Errorf("the judge's host was looked up: %v", lookups)
	}
	// The same config stops a launch, which is where the lookup belongs.
	cfg := &config.Config{Agent: "claude", Network: &config.NetworkConfig{Unknown: "judge", Purpose: "x", Judge: &config.NetworkJudge{URL: "http://judge.example.com:8000"}}}
	if err := checkNetworkLoad(cfg); err == nil || !strings.Contains(err.Error(), "could not be looked up") {
		t.Errorf("the launch check: %v", err)
	}
	if len(lookups) == 0 {
		t.Error("the launch did not look the name up")
	}
}

// An entry that makes rules that a launch would refuse is reported, not passed over as if
// nothing covered it.
func TestNetAllowReportsAPolicyThatCannotBeBuilt(t *testing.T) {
	f := setupNetCmd(t, netCmdGlobal, netProjectToml)
	before := f.projectFile()
	out, err := change(f, "api.example.com:9090", false)
	if err == nil || !strings.Contains(err.Error(), "the rules could not be used") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if f.projectFile() != before {
		t.Error("the file changed")
	}
}
