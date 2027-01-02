package netcred

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/secrets"
)

// seq is a fixed source of "random" bytes, so a test gets the same placeholder
// each run.
func seq(seed int64) Source { return rand.New(rand.NewSource(seed)) }

// The values are built here from parts, so that no file of the repository has a
// string that looks like a token of a provider.
func val(prefix string, n int) []byte {
	var sb strings.Builder
	sb.WriteString(prefix)
	for sb.Len() < n {
		sb.WriteString("aB3x")
	}
	return []byte(sb.String()[:n])
}

func TestNewKeepsLengthAndPrefix(t *testing.T) {
	for _, p := range Prefixes {
		for _, n := range []int{len(p.Text) + minRandom, len(p.Text) + 20, 93} {
			v := val(p.Text, n)
			ph, err := New(v, seq(1))
			if err != nil {
				t.Fatal(err)
			}
			if len(ph) != len(v) || !bytes.HasPrefix(ph, []byte(p.Text)) || bytes.Equal(ph, v) {
				t.Errorf("%s n=%d: placeholder length %d prefix %v", p.Text, n, len(ph), bytes.HasPrefix(ph, []byte(p.Text)))
			}
			for _, c := range ph[len(p.Text):] {
				if !strings.ContainsRune(alnum, rune(c)) {
					t.Errorf("%s: %q is outside the alphabet", p.Text, c)
				}
			}
		}
	}
}

func TestNewForAValueTooShortForItsPrefixHasNoPrefix(t *testing.T) {
	v := val("github_pat_", len("github_pat_")+minRandom-1)
	ph, err := New(v, seq(2))
	if err != nil {
		t.Fatal(err)
	}
	if len(ph) != len(v) || bytes.HasPrefix(ph, []byte("github_pat_")) {
		t.Errorf("placeholder %d long, prefix kept: %v", len(ph), bytes.HasPrefix(ph, []byte("github_pat_")))
	}
	// At the limit the prefix is kept.
	v = val("npm_", len("npm_")+minRandom)
	if ph, _ := New(v, seq(2)); !bytes.HasPrefix(ph, []byte("npm_")) {
		t.Error("npm_ with 8 random characters lost its prefix")
	}
}

func TestNewRefusesShortValuesAndNamesNoValue(t *testing.T) {
	for _, n := range []int{0, 1, 7} {
		v := bytes.Repeat([]byte("q"), n)
		_, err := New(v, seq(1))
		if !errors.Is(err, ErrShort) {
			t.Errorf("n=%d: err = %v", n, err)
		}
	}
	if _, err := New(bytes.Repeat([]byte("q"), 8), seq(1)); err != nil {
		t.Errorf("8 characters: %v", err)
	}
	_, err := Distinct(map[string][]byte{"SHORT_VAR": []byte("abc1234")}, seq(1))
	if err == nil || !strings.Contains(err.Error(), "SHORT_VAR") || strings.Contains(err.Error(), "abc1234") {
		t.Errorf("err = %v", err)
	}
}

func TestNewHexValuesGetHexPlaceholders(t *testing.T) {
	v := []byte("0123456789abcdef0123456789abcdef01234567") // a 40 character hex token
	ph, err := New(v, seq(3))
	if err != nil {
		t.Fatal(err)
	}
	if len(ph) != 40 || strings.Trim(string(ph), "0123456789abcdef") != "" {
		t.Errorf("placeholder %q is not 40 lower case hex digits", ph)
	}
	up := []byte("0123456789ABCDEF0123456789ABCDEF")
	ph, _ = New(up, seq(3))
	if strings.Trim(string(ph), "0123456789ABCDEF") != "" {
		t.Errorf("placeholder %q is not upper case hex", ph)
	}
}

func TestNewIsDeterministicForASourceAndDiffersBetweenSessions(t *testing.T) {
	v := val("ghp_", 40)
	a, _ := New(v, seq(5))
	b, _ := New(v, seq(5))
	c, _ := New(v, seq(6))
	if !bytes.Equal(a, b) || bytes.Equal(a, c) {
		t.Errorf("a=%q b=%q c=%q", a, b, c)
	}
	x, _ := New(v, DefaultSource)
	y, _ := New(v, DefaultSource)
	if bytes.Equal(x, y) {
		t.Error("two placeholders from crypto/rand are the same")
	}
}

func TestNewHasNoModuloBias(t *testing.T) {
	// A source that gives only bytes above the limit for 62 characters (248 and
	// over) must not be read as characters: the bytes are thrown away, and the
	// function asks for more.
	src := io.MultiReader(bytes.NewReader(bytes.Repeat([]byte{250, 255}, 64)), seq(1))
	ph, err := New(val("npm_", 40), src)
	if err != nil || len(ph) != 40 {
		t.Fatalf("%q %v", ph, err)
	}
}

func TestNewFailsWhenTheSourceFails(t *testing.T) {
	_, err := New(val("npm_", 40), bytes.NewReader(nil))
	if err == nil || strings.Contains(err.Error(), "aB3x") {
		t.Errorf("err = %v", err)
	}
}

func TestDistinctPlaceholdersDoNotOverlap(t *testing.T) {
	vals := map[string][]byte{}
	for i := 0; i < 30; i++ {
		vals[fmt.Sprintf("V%d", i)] = val("ghp_", 12)
	}
	// 12 characters of which 4 are the prefix: only 8 random, so overlaps would be rare. Force
	// the check with equal values.
	vals["SAME_A"], vals["SAME_B"] = val("npm_", 30), val("npm_", 30)
	out, err := Distinct(vals, seq(9))
	if err != nil {
		t.Fatal(err)
	}
	for a, pa := range out {
		for b, pb := range out {
			if a != b && (bytes.Contains(pa, pb) || bytes.Equal(pa, pb)) {
				t.Errorf("%s and %s overlap", a, b)
			}
		}
		for b, vb := range vals {
			if bytes.Contains(pa, vb) || bytes.Contains(vb, pa) {
				t.Errorf("placeholder of %s overlaps the value of %s", a, b)
			}
		}
	}
}

func TestIsClassicGitHubTokenReadsThePrefixOnly(t *testing.T) {
	if !IsClassicGitHubToken(val("ghp_", 40)) || IsClassicGitHubToken(val("github_pat_", 40)) || IsClassicGitHubToken([]byte("ghp")) {
		t.Error("wrong")
	}
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestCollectAndAgentVars(t *testing.T) {
	ghp := val("ghp_", 40)
	key := val("sk-ant-", 50)
	b, err := Collect(
		map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}, "ANTHROPIC_API_KEY": {"api.anthropic.com"}},
		[]string{"NPM_TOKEN", "UNSET", "SHORT", "GH_TOKEN"},
		[]secrets.Var{
			{Name: "GH_TOKEN", Value: string(ghp), Source: "1password:x"},
			{Name: "FROM_SECRETS", Value: "a-long-enough-value"}, {Name: "TINY", Value: "abc"},
		},
		env(map[string]string{"ANTHROPIC_API_KEY": string(key), "NPM_TOKEN": "npm-long-enough-value", "SHORT": "1234567", "GH_TOKEN": "ignored-host-value-xxxxxxxxxx"}),
		seq(1))
	if err != nil {
		t.Fatal(err)
	}
	defer b.Wipe()

	var names []string
	for _, s := range b.Secrets {
		names = append(names, fmt.Sprintf("%s:%v", s.Name, s.Credential))
	}
	want := "ANTHROPIC_API_KEY:true GH_TOKEN:true FROM_SECRETS:false NPM_TOKEN:false"
	if strings.Join(names, " ") != want {
		t.Errorf("secrets = %v, want %s", names, want)
	}
	if strings.Join(b.Ignored, ",") != "SHORT,TINY" {
		t.Errorf("ignored = %v", b.Ignored)
	}
	if strings.Join(b.Classic, ",") != "GH_TOKEN" {
		t.Errorf("classic = %v", b.Classic)
	}
	// The credential's value came from [secrets], which wins over the host.
	for _, s := range b.Secrets {
		if s.Name == "GH_TOKEN" && !bytes.Equal(s.Value, ghp) {
			t.Error("GH_TOKEN did not take the secret's value")
		}
	}

	vars := []secrets.Var{{Name: "GH_TOKEN", Value: string(ghp), Source: "1password:x"}, {Name: "FROM_SECRETS", Value: "a-long-enough-value"}}
	got := b.AgentVars(vars)
	byName := map[string]string{}
	for _, v := range got {
		byName[v.Name] = v.Value
	}
	if len(got) != 3 {
		t.Fatalf("got %d variables: %v", len(got), got)
	}
	for _, v := range got {
		if v.Value == string(ghp) || v.Value == string(key) {
			t.Errorf("%s still has its real value", v.Name)
		}
	}
	if byName["FROM_SECRETS"] != "a-long-enough-value" {
		t.Error("a secret that is not a credential changed")
	}
	if len(byName["GH_TOKEN"]) != len(ghp) || !strings.HasPrefix(byName["GH_TOKEN"], "ghp_") {
		t.Errorf("GH_TOKEN placeholder = %q", byName["GH_TOKEN"])
	}
	if len(byName["ANTHROPIC_API_KEY"]) != len(key) || !strings.HasPrefix(byName["ANTHROPIC_API_KEY"], "sk-ant-") {
		t.Errorf("ANTHROPIC_API_KEY placeholder = %q", byName["ANTHROPIC_API_KEY"])
	}
	// The input list was not changed.
	if vars[0].Value != string(ghp) {
		t.Error("AgentVars changed the list it was given")
	}
}

func TestAgentVarsWithNoCredentialsIsTheSameList(t *testing.T) {
	b, err := Collect(nil, []string{"NPM_TOKEN"}, []secrets.Var{{Name: "S", Value: "long-enough-value"}}, env(map[string]string{"NPM_TOKEN": "npm-long-enough-value"}), seq(1))
	if err != nil {
		t.Fatal(err)
	}
	vars := []secrets.Var{{Name: "S", Value: "long-enough-value"}}
	got := b.AgentVars(vars)
	if len(got) != 1 || got[0] != vars[0] {
		t.Errorf("got %v", got)
	}
	if len(b.Secrets) != 2 {
		t.Errorf("the values that were passed in are not searched for: %v", len(b.Secrets))
	}
}

func TestCollectErrorsNameTheVariableOnly(t *testing.T) {
	_, err := Collect(map[string][]string{"MISSING": {"a.test"}}, nil, nil, env(nil), seq(1))
	if err == nil || !strings.Contains(err.Error(), "MISSING") {
		t.Errorf("err = %v", err)
	}
	_, err = Collect(map[string][]string{"TINY": {"a.test"}}, nil, []secrets.Var{{Name: "TINY", Value: "abc1234"}}, env(nil), seq(1))
	if err == nil || !strings.Contains(err.Error(), "TINY") || strings.Contains(err.Error(), "abc1234") {
		t.Errorf("err = %v", err)
	}
}

func TestWipeClearsTheValues(t *testing.T) {
	b, _ := Collect(map[string][]string{"A": {"a.test"}}, nil, []secrets.Var{{Name: "A", Value: "long-enough-value"}}, env(nil), seq(1))
	v := b.Secrets[0].Value
	b.Wipe()
	if strings.Trim(string(v), "\x00") != "" {
		t.Error("the value was not cleared")
	}
	var nilB *Bundle
	nilB.Wipe()
}

func TestLaunchLines(t *testing.T) {
	lines := LaunchLines(LaunchInfo{
		Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}},
		AgentHosts:  []string{"api.anthropic.com", "statsig.anthropic.com"},
		Classic:     []string{"GH_TOKEN"},
		Ignored:     []string{"TINY"},
		PassedNames: []string{"NPM_TOKEN", "AWS_REGION"},
	})
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"GH_TOKEN is a placeholder in the container", "api.github.com, github.com", "take no other key",
		"The agent's own provider (api.anthropic.com, statsig.anthropic.com) is not pinned",
		"Warning: GH_TOKEN starts with ghp_", "fine grained", "The proxy looks for the values of NPM_TOKEN, AWS_REGION, from passthrough_vars or [secrets]", "move the setting to [environment]",
		"Warning: TINY is shorter than 8 characters",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	pinned := LaunchLines(LaunchInfo{Credentials: map[string][]string{"K": {"api.anthropic.com"}}, AgentHosts: []string{"api.anthropic.com"}})
	if !strings.Contains(strings.Join(pinned, "\n"), "The agent's own provider is pinned") {
		t.Errorf("lines = %v", pinned)
	}
	// With nothing to say about credentials, only the way out.
	none := LaunchLines(LaunchInfo{AgentHosts: []string{"api.anthropic.com"}})
	if len(none) != 1 || !strings.Contains(none[0], "is not pinned") {
		t.Errorf("lines = %v", none)
	}
	if len(LaunchLines(LaunchInfo{})) != 0 {
		t.Error("lines with nothing to say")
	}
}

// A secret with an empty value does not hide the host's variable: the same
// rule as config.CheckCredentialValues, which the launch calls first.
func TestCollectFallsBackToTheEnvironmentWhenTheSecretIsEmpty(t *testing.T) {
	b, err := Collect(map[string][]string{"K": {"a.test"}}, nil, []secrets.Var{{Name: "K", Value: ""}}, env(map[string]string{"K": "environment-value-123"}), seq(1))
	if err != nil {
		t.Fatal(err)
	}
	if string(b.Secrets[0].Value) != "environment-value-123" {
		t.Error("the environment was not used")
	}
}

func TestCollectStopsWhenACredentialAndAPassedValueAreTheSame(t *testing.T) {
	same := "the-same-value-in-both-0123"
	_, err := Collect(map[string][]string{"GH_TOKEN": {"a.test"}}, []string{"OTHER"}, []secrets.Var{{Name: "GH_TOKEN", Value: same}},
		env(map[string]string{"OTHER": same}), seq(1))
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") || !strings.Contains(err.Error(), "OTHER") || strings.Contains(err.Error(), same) {
		t.Fatalf("err = %v", err)
	}
	// The same through [secrets].
	_, err = Collect(map[string][]string{"GH_TOKEN": {"a.test"}}, nil, []secrets.Var{{Name: "GH_TOKEN", Value: same}, {Name: "FROM_SECRETS", Value: same}}, env(nil), seq(1))
	if err == nil || !strings.Contains(err.Error(), "FROM_SECRETS") {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectAllowsTwoPassedValuesThatAreTheSame(t *testing.T) {
	same := "the-same-value-in-both-0123"
	b, err := Collect(nil, []string{"A", "B"}, nil, env(map[string]string{"A": same, "B": same}), seq(1))
	if err != nil || len(b.Secrets) != 2 {
		t.Fatalf("%v %v", b, err)
	}
	// Two credentials with one token are fine too: each has a placeholder of its own.
	b, err = Collect(map[string][]string{"X": {"a.test"}, "Y": {"a.test"}}, nil, nil, env(map[string]string{"X": same, "Y": same}), seq(1))
	if err != nil || string(b.Secrets[0].Placeholder) == string(b.Secrets[1].Placeholder) {
		t.Fatalf("%v", err)
	}
}
