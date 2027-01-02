package config

import (
	"bytes"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func judgeConfig(focus string) *Config {
	return &Config{Agent: "claude", Network: &NetworkConfig{Unknown: "judge", Focus: focus, Judge: &NetworkJudge{URL: "http://j.example.com"}}}
}

// The focus of a session is --focus, then focus in the config, then the generic one.
func TestSessionFocusOrder(t *testing.T) {
	cfg := judgeConfig("")
	if got, src := cfg.Network.EffectiveFocus(); got != GenericFocus || src != FocusGeneric {
		t.Errorf("no focus: %q, %v", got, src)
	}
	cfg = judgeConfig("From the file.")
	if got, src := cfg.Network.EffectiveFocus(); got != "From the file." || src != FocusConfig {
		t.Errorf("config: %q, %v", got, src)
	}
	if err := cfg.ApplyFocus("  Research a new feature.  "); err != nil {
		t.Fatal(err)
	}
	if got, src := cfg.Network.EffectiveFocus(); got != "Research a new feature." || src != FocusFlag {
		t.Errorf("focus: %q, %v", got, src)
	}
	// Without the judge nothing reads a focus, so none is made up.
	deny := &NetworkConfig{Unknown: "deny"}
	if got, src := deny.EffectiveFocus(); got != "" || src != FocusConfig {
		t.Errorf("deny: %q, %v", got, src)
	}
}

func TestApplyFocusRefuses(t *testing.T) {
	for name, tc := range map[string]struct {
		cfg   *Config
		value string
		want  string
	}{
		"empty":      {judgeConfig("x"), "   ", "needs a sentence"},
		"not judge":  {&Config{Network: &NetworkConfig{Unknown: "deny"}}, "Research.", `does not have unknown = "judge"`},
		"no network": {&Config{}, "Research.", `does not have unknown = "judge"`},
		"newline":    {judgeConfig("x"), "a\nb", "cannot hold a newline"},
		"too long":   {judgeConfig("x"), strings.Repeat("a", 2001), "longer than 2000"},
	} {
		err := tc.cfg.ApplyFocus(tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

// The policy carries the focus of the session, and says when --focus gave it.
func TestNetworkInputCarriesTheFocus(t *testing.T) {
	cfg := judgeConfig("From the file.")
	in, err := cfg.NetworkInput()
	if err != nil {
		t.Fatal(err)
	}
	if in.Focus != "From the file." || in.FocusFromFlag {
		t.Errorf("config: %q, focus %v", in.Focus, in.FocusFromFlag)
	}
	if err := cfg.ApplyFocus("Fix the bugs on the list."); err != nil {
		t.Fatal(err)
	}
	if in, err = cfg.NetworkInput(); err != nil || in.Focus != "Fix the bugs on the list." || !in.FocusFromFlag {
		t.Errorf("focus: %q, focus %v, %v", in.Focus, in.FocusFromFlag, err)
	}
	generic := judgeConfig("")
	if in, err = generic.NetworkInput(); err != nil || in.Focus != GenericFocus || in.FocusFromFlag {
		t.Errorf("generic: %q, focus %v, %v", in.Focus, in.FocusFromFlag, err)
	}
	if err := ValidateMerged(generic); err != nil {
		t.Errorf("a judge with no focus is valid: %v", err)
	}
}

// The focus is of one run: it is never written to a file.
func TestFocusIsNotSaved(t *testing.T) {
	cfg := judgeConfig("From the file.")
	if err := cfg.ApplyFocus("Research a new feature."); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := toml.NewEncoder(&b).Encode(cfg); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "Research") {
		t.Errorf("the focus was written:\n%s", b.String())
	}
}
