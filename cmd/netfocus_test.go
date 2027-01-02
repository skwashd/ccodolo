package cmd

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/proxywire"
)

const netFocusGlobal = `
[network]
unknown = "judge"
focus = "From the file."

[network.judge]
url = "http://host.docker.internal:8000"
`

// A session that was started with --focus keeps its focus when `net allow` reloads it:
// the files do not hold that focus, and the one of the files must not replace it.
func TestReloadKeepsTheFocusOfASession(t *testing.T) {
	f := setupNetCmd(t, netFocusGlobal, "agent = \"claude\"\n")
	f.session("0a0a0a0a", true) // started with the focus of the file
	f.session("1b1b1b1b", true) // started with --focus
	p, err := openNetProject("triage")
	if err != nil {
		t.Fatal(err)
	}
	focused, err := p.policyFor("claude", "Research a new feature.")
	if err != nil {
		t.Fatal(err)
	}
	if !focused.FocusFromFlag || focused.Focus != "Research a new feature." {
		t.Fatalf("the policy of a focus: %q, %v", focused.Focus, focused.FocusFromFlag)
	}
	f.running["1b1b1b1b"].focus = "Research a new feature."
	f.running["1b1b1b1b"].digest = focused.Digest()

	if out, err := change(f, "api.example.com", false); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := map[string]struct {
		focus string
		flag  bool
	}{"0a0a0a0a": {"From the file.", false}, "1b1b1b1b": {"Research a new feature.", true}}
	for id, w := range want {
		if len(f.reloads[id]) != 1 {
			t.Fatalf("%s: %d reloads", id, len(f.reloads[id]))
		}
		var req proxywire.ReloadRequest
		_ = json.Unmarshal(f.reloads[id][0], &req)
		got, err := netpolicy.ParsePolicy(req.Policy)
		if err != nil || got.Focus != w.focus || got.FocusFromFlag != w.flag || !got.AllowsHost("api.example.com") {
			t.Errorf("%s: focus %q, focus %v, %v", id, got.Focus, got.Focus, err)
		}
	}
}

// The launch says which focus the judge is given, and where it came from.
func TestJudgeLaunchLinesNameTheFocus(t *testing.T) {
	for name, tc := range map[string]struct {
		source config.FocusSource
		want   string
	}{
		"focus":   {config.FocusFlag, "The focus, from --focus: Research."},
		"config":  {config.FocusConfig, "The focus, from focus in [network]: Research."},
		"generic": {config.FocusGeneric, "a generic one and will refuse more: Research. Set one with --focus, or focus in [network]."},
	} {
		lines := strings.Join(judgeLaunchLines(judgeLaunchInfo{URL: "http://j.test", Threshold: 0.9, Focus: "Research.", Source: tc.source}, ""), "\n")
		if !strings.Contains(lines, tc.want) {
			t.Errorf("%s: %q is not in:\n%s", name, tc.want, lines)
		}
	}
}

// --focus is the focus in the proxy's load document, in place of the one of the file,
// and the launch says so. It is refused where it would do nothing.
func TestFocusFlagOnALaunch(t *testing.T) {
	t.Cleanup(func() { flagFocus, flagExec, flagBuildOnly = "", false, false })
	t.Setenv("JUDGE_API_KEY", judgeKeyValueForTest)
	f := setupNet(t, "", projectClaude+judgeNet)
	flagFocus = "Research a new feature."
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	var load string
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" {
			load = string(c.Stdin)
		}
	}
	if !strings.Contains(load, `"focus":"Research a new feature."`) || !strings.Contains(load, `"focus_flag":true`) || strings.Contains(load, "Triage and refine") {
		t.Errorf("the policy in the load document: %s", load)
	}
	if !strings.Contains(stderr, "The focus, from --focus: Research a new feature.") {
		t.Errorf("the launch does not name the focus:\n%s", stderr)
	}

	// Without the judge, a focus would do nothing.
	deny := setupNet(t, "", projectClaude+"\n[network]\nunknown = \"deny\"\n")
	if err := deny.launch(); err == nil || !strings.Contains(err.Error(), `does not have unknown = "judge"`) {
		t.Errorf("deny: err = %v", err)
	}
	if len(deny.rec.calls) != 0 {
		t.Errorf("calls = %v: the stop must come before the build", deny.rec.calls)
	}
}
