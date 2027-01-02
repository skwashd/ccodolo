package netcred

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"regexp"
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
			{Name: "FROM_SECRETS", Value: "a-long-enough-value"}, {Name: "EMPTY", Value: ""},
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
	// The values of passthrough_vars are not here: the proxy does not hold them.
	want := "ANTHROPIC_API_KEY:true GH_TOKEN:true FROM_SECRETS:false"
	if strings.Join(names, " ") != want {
		t.Errorf("secrets = %v, want %s", names, want)
	}
	if strings.Join(b.HeldNames(), ",") != "FROM_SECRETS" {
		t.Errorf("held = %v", b.HeldNames())
	}
	if strings.Join(b.Classic, ",") != "GH_TOKEN" {
		t.Errorf("classic = %v", b.Classic)
	}
	// The credential's value came from [secrets], which wins over the host.
	for _, s := range b.Secrets {
		if s.Name == "GH_TOKEN" && !bytes.Equal(s.Value, ghp) {
			t.Error("GH_TOKEN did not take the secret's value")
		}
		if len(s.Placeholder) != len(s.Value) || bytes.Equal(s.Placeholder, s.Value) {
			t.Errorf("%s: placeholder length %d, value %d", s.Name, len(s.Placeholder), len(s.Value))
		}
	}

	vars := []secrets.Var{{Name: "GH_TOKEN", Value: string(ghp), Source: "1password:x"}, {Name: "FROM_SECRETS", Value: "a-long-enough-value"}, {Name: "EMPTY"}}
	got := b.AgentVars(vars)
	byName := map[string]string{}
	for _, v := range got {
		byName[v.Name] = v.Value
	}
	if len(got) != 4 {
		t.Fatalf("got %d variables: %v", len(got), got)
	}
	for _, v := range got {
		if v.Value == string(ghp) || v.Value == string(key) || v.Value == "a-long-enough-value" {
			t.Errorf("%s still has its real value", v.Name)
		}
	}
	// A secret that [secrets] fetched gets a placeholder as a credential does, and an
	// empty one has nothing to hide and is left as it is.
	if len(byName["FROM_SECRETS"]) != len("a-long-enough-value") || byName["FROM_SECRETS"] == "a-long-enough-value" {
		t.Errorf("FROM_SECRETS = %q", byName["FROM_SECRETS"])
	}
	if v, ok := byName["EMPTY"]; !ok || v != "" {
		t.Errorf("EMPTY = %q, %v", v, ok)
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

// passthrough_vars is the real value in the container, and the proxy holds none of it.
func TestPassthroughValuesAreNotHeldAndNothingChangesForThem(t *testing.T) {
	b, err := Collect(nil, []string{"NPM_TOKEN", "AWS_REGION"}, nil, env(map[string]string{"NPM_TOKEN": "npm-long-enough-value", "AWS_REGION": "ap-southeast-2"}), seq(1))
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Secrets) != 0 {
		t.Errorf("the proxy would hold %d values from passthrough_vars", len(b.Secrets))
	}
	vars := []secrets.Var{}
	if got := b.AgentVars(vars); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestAgentVarsWithNothingHeldIsTheSameList(t *testing.T) {
	b, err := Collect(nil, nil, nil, env(nil), seq(1))
	if err != nil {
		t.Fatal(err)
	}
	vars := []secrets.Var{{Name: "EMPTY"}}
	got := b.AgentVars(vars)
	if len(got) != 1 || got[0] != vars[0] {
		t.Errorf("got %v", got)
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

// A fetched secret under 8 characters cannot get a placeholder that no other text could
// be mistaken for, and the real value must not go into the container, so the launch stops
// and names each such secret, with a way out, and no value.
func TestCollectStopsForAShortFetchedSecret(t *testing.T) {
	_, err := Collect(nil, nil, []secrets.Var{{Name: "PORT", Value: "8080"}, {Name: "OK", Value: "long-enough-value"}, {Name: "ZONE", Value: "a1b2c3d"}}, env(nil), seq(1))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"PORT, ZONE", "[secrets]", "[environment]", "shorter than 8"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	for _, no := range []string{"8080", "a1b2c3d", "long-enough-value"} {
		if strings.Contains(err.Error(), no) {
			t.Errorf("the error shows a value: %v", err)
		}
	}
}

const (
	fakeKeyID  = "AKIA" + "FAKEFAKEFAKE0123"
	fakeSecret = "fake+secret/access-key" + "-for-tests-0123456789"
)

// The key pair is held together, and the proxy signs with it: the agent gets placeholders in the
// shape of AWS keys, and the pair is not in the names that a token is swapped for.
func TestCollectHoldsTheAWSKeyPairAsSigningKeys(t *testing.T) {
	vars := []secrets.Var{{Name: "AWS_SECRET_ACCESS_KEY", Value: fakeSecret}, {Name: "AWS_ACCESS_KEY_ID", Value: fakeKeyID}, {Name: "AWS_REGION", Value: "ap-southeast-2"}, {Name: "NPM_TOKEN", Value: "npm-long-enough-value"}}
	b, err := Collect(nil, nil, vars, env(nil), seq(7))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(b.SigningNames(), ","); got != "AWS_ACCESS_KEY_ID,AWS_SECRET_ACCESS_KEY" {
		t.Errorf("signing names = %q", got)
	}
	if got := strings.Join(b.HeldNames(), ","); got != "AWS_REGION,NPM_TOKEN" {
		t.Errorf("held names = %q", got)
	}
	agent := map[string]string{}
	for _, v := range b.AgentVars(vars) {
		agent[v.Name] = v.Value
	}
	id, secret := agent["AWS_ACCESS_KEY_ID"], agent["AWS_SECRET_ACCESS_KEY"]
	if !regexp.MustCompile(`^AKIA[A-Z0-9]{16}$`).MatchString(id) {
		t.Errorf("key ID placeholder %q has the wrong shape", id)
	}
	if !regexp.MustCompile(`^[A-Za-z0-9+/]{40}$`).MatchString(secret) {
		t.Errorf("secret placeholder %q has the wrong shape", secret)
	}
	if id == fakeKeyID || secret == fakeSecret || strings.Contains(id+secret, "FAKE") {
		t.Error("a placeholder is or has the real value")
	}
	// Random each launch.
	b2, err := Collect(nil, nil, vars, env(nil), seq(8))
	if err != nil {
		t.Fatal(err)
	}
	if string(b2.Secrets[0].Placeholder) == id {
		t.Error("two launches gave the same placeholder")
	}
	for _, s := range b.Secrets {
		if s.Signing != (s.Name == "AWS_ACCESS_KEY_ID" || s.Name == "AWS_SECRET_ACCESS_KEY") {
			t.Errorf("%s: Signing = %v", s.Name, s.Signing)
		}
	}
}

// One of the pair is not enough: the launch stops and names the missing one, and no value.
func TestCollectStopsForOneOfTheAWSKeyPair(t *testing.T) {
	for have, missing := range map[string]string{"AWS_ACCESS_KEY_ID": "AWS_SECRET_ACCESS_KEY", "AWS_SECRET_ACCESS_KEY": "AWS_ACCESS_KEY_ID"} {
		_, err := Collect(nil, nil, []secrets.Var{{Name: have, Value: fakeSecret}}, env(nil), seq(1))
		if err == nil || !strings.Contains(err.Error(), missing) || !strings.Contains(err.Error(), have) {
			t.Fatalf("%s alone: %v", have, err)
		}
		if strings.Contains(err.Error(), fakeSecret) {
			t.Error("the error shows a value")
		}
	}
	// One that is empty is not fetched, so the other is alone.
	if _, err := Collect(nil, nil, []secrets.Var{{Name: "AWS_ACCESS_KEY_ID", Value: fakeKeyID}, {Name: "AWS_SECRET_ACCESS_KEY"}}, env(nil), seq(1)); err == nil {
		t.Error("an empty secret access key was taken as there")
	}
}

// A session token cannot be held, because the proxy's static signing has no session token. The
// launch stops, says so, and names the way out that exists: passthrough_vars.
func TestCollectStopsForAnAWSSessionToken(t *testing.T) {
	vars := []secrets.Var{{Name: "AWS_SECRET_ACCESS_KEY", Value: fakeSecret}, {Name: "AWS_ACCESS_KEY_ID", Value: fakeKeyID}, {Name: "AWS_SESSION_TOKEN", Value: "session-token-long-enough"}, {Name: "AWS_REGION", Value: "ap-southeast-2"}}
	_, err := Collect(nil, nil, vars, env(nil), seq(1))
	if err == nil || !errors.Is(err, ErrSessionToken) {
		t.Fatalf("err = %v", err)
	}
	for _, want := range []string{"AWS_SESSION_TOKEN", "session token", "temporary credentials", "passthrough_vars", "AWS_BEARER_TOKEN_BEDROCK"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	for _, no := range []string{"session-token-long", fakeSecret, fakeKeyID, "ap-southeast-2", "AWS_REGION"} {
		if strings.Contains(err.Error(), no) {
			t.Errorf("the error shows %q: %v", no, err)
		}
	}
	// A bearer token and a setting are held like any other secret.
	b, err := Collect(nil, nil, []secrets.Var{{Name: "AWS_BEARER_TOKEN_BEDROCK", Value: "bedrock-long-enough-value"}, {Name: "AWS_REGION", Value: "ap-southeast-2"}}, env(nil), seq(1))
	if err != nil || len(b.Secrets) != 2 || strings.Join(b.HeldNames(), ",") != "AWS_BEARER_TOKEN_BEDROCK,AWS_REGION" {
		t.Errorf("held: %v %v", b, err)
	}
	// In passthrough_vars the same names are fine, all three.
	if _, err := Collect(nil, []string{"AWS_SECRET_ACCESS_KEY", "AWS_ACCESS_KEY_ID", "AWS_SESSION_TOKEN"}, nil, env(map[string]string{"AWS_SECRET_ACCESS_KEY": fakeSecret, "AWS_ACCESS_KEY_ID": fakeKeyID, "AWS_SESSION_TOKEN": "session-token-long-enough"}), seq(1)); err != nil {
		t.Error(err)
	}
	// A session token in passthrough_vars next to a held key pair would go with a placeholder key.
	_, err = Collect(nil, []string{"AWS_SESSION_TOKEN"}, vars[:2], env(map[string]string{"AWS_SESSION_TOKEN": "session-token-long-enough"}), seq(1))
	if err == nil || !strings.Contains(err.Error(), "AWS_SESSION_TOKEN") || strings.Contains(err.Error(), "session-token-long") {
		t.Errorf("a token in passthrough_vars with the pair held: %v", err)
	}
}

func TestLaunchLinesNameTheSigningPair(t *testing.T) {
	lines := strings.Join(LaunchLines(LaunchInfo{Signing: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}, SigningHosts: []string{"sts.amazonaws.com:443", "s3.us-east-1.amazonaws.com:443"}}), "\n")
	for _, want := range []string{"AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY", "s3.us-east-1.amazonaws.com:443, sts.amazonaws.com:443, which you named in allow, are signed by the proxy", "reaches whoever runs those hosts", "no presigned URLs"} {
		if !strings.Contains(lines, want) {
			t.Errorf("missing %q in %q", want, lines)
		}
	}
	if strings.Contains(lines, "replacement token") {
		t.Errorf("the pair is described as swapped: %q", lines)
	}
	// With no host to sign for, the launch warns by name that nothing will be signed.
	lines = strings.Join(LaunchLines(LaunchInfo{Signing: []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}}), "\n")
	for _, want := range []string{"Warning: the proxy holds the real value of AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY", "nothing will be signed"} {
		if !strings.Contains(lines, want) {
			t.Errorf("missing %q in %q", want, lines)
		}
	}
	// A long list is cut as the swap line cuts it.
	var many []string
	for i := 0; i < maxHostsShown+3; i++ {
		many = append(many, fmt.Sprintf("h%02d.amazonaws.com:443", i))
	}
	if l := strings.Join(LaunchLines(LaunchInfo{Signing: []string{"AWS_ACCESS_KEY_ID"}, SigningHosts: many}), "\n"); !strings.Contains(l, "and 3 more") {
		t.Errorf("a long list is not cut: %q", l)
	}
	if got := LaunchLines(LaunchInfo{}); len(got) != 0 {
		t.Errorf("lines with nothing held: %v", got)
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
		Credentials:    map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}},
		Held:           []string{"NPM_TOKEN", "DB_KEY"},
		SwapHosts:      []string{"registry.npmjs.org:443", "*.example.com:443"},
		AgentSwapHosts: []string{"api.anthropic.com:443", "statsig.anthropic.com:443"},
		Unswappable:    []string{"plain.test:80"},
		Passthrough:    []string{"AWS_REGION"},
		AgentHosts:     []string{"api.anthropic.com", "statsig.anthropic.com"},
		Classic:        []string{"GH_TOKEN"},
	})
	all := strings.Join(lines, "\n")
	for _, want := range []string{
		"GH_TOKEN is a placeholder in the container", "api.github.com, github.com", "take no other key",
		"DB_KEY, NPM_TOKEN from [secrets] are held by the proxy", "replacement token for each", "*.example.com:443, registry.npmjs.org:443", "not pinned",
		"and at the agent's own hosts (api.anthropic.com:443, statsig.anthropic.com:443)", "The hosts of mcp servers are not among them",
		"Warning: the allow entry plain.test:80 is plain HTTP",
		"AWS_REGION from passthrough_vars is in the container as the real value, and the proxy does not look for it",
		"The agent's own provider (api.anthropic.com, statsig.anthropic.com) is not pinned",
		"Warning: GH_TOKEN starts with ghp_", "fine grained",
	} {
		if !strings.Contains(all, want) {
			t.Errorf("missing %q in\n%s", want, all)
		}
	}
	pinned := LaunchLines(LaunchInfo{Credentials: map[string][]string{"K": {"api.anthropic.com"}}, AgentHosts: []string{"api.anthropic.com"}})
	if !strings.Contains(strings.Join(pinned, "\n"), "The agent's own provider is pinned") {
		t.Errorf("lines = %v", pinned)
	}
	// Held secrets and nowhere to swap them is a warning.
	nowhere := LaunchLines(LaunchInfo{Held: []string{"NPM_TOKEN"}})
	if len(nowhere) != 2 || !strings.HasPrefix(nowhere[1], "Warning: NPM_TOKEN from [secrets] is held") || !strings.Contains(nowhere[1], "no host where a token can be swapped") {
		t.Errorf("lines = %v", nowhere)
	}
	// The agent's hosts alone are enough to swap at, and are named alone.
	agentOnly := LaunchLines(LaunchInfo{Held: []string{"A"}, AgentSwapHosts: []string{"api.anthropic.com:443"}})
	if len(agentOnly) != 2 || strings.Contains(agentOnly[1], "Warning") || !strings.Contains(agentOnly[1], "over HTTPS, at the agent's own hosts (api.anthropic.com:443).") || strings.Contains(agentOnly[1], "that you listed in allow") {
		t.Errorf("lines = %v", agentOnly)
	}
	// A long list of the agent's hosts is cut too, and does not hide the user's.
	var longAgent []string
	for i := 0; i < 12; i++ {
		longAgent = append(longAgent, fmt.Sprintf("a%02d.test:443", i))
	}
	if l := LaunchLines(LaunchInfo{Held: []string{"A"}, SwapHosts: []string{"mine.test:443"}, AgentSwapHosts: longAgent}); !strings.Contains(l[1], "(mine.test:443)") || !strings.Contains(l[1], "and 4 more") || strings.Contains(l[1], "a11.test") {
		t.Errorf("lines = %v", l)
	}
	// A long list of hosts is cut, and says how many are left.
	var many []string
	for i := 0; i < 12; i++ {
		many = append(many, fmt.Sprintf("h%02d.test:443", i))
	}
	if l := LaunchLines(LaunchInfo{Held: []string{"A"}, SwapHosts: many}); !strings.Contains(l[1], "and 4 more") || strings.Contains(l[1], "h11.test") {
		t.Errorf("lines = %v", l)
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

// A credential is swapped at its own hosts only. Another variable with the same value
// would be swapped at every allowed host (a secret) or be the real value in the container
// (passthrough_vars), either of which would make the limit mean nothing.
func TestCollectStopsWhenACredentialAndAnotherVariableAreTheSame(t *testing.T) {
	same := "the-same-value-in-both-0123"
	_, err := Collect(map[string][]string{"GH_TOKEN": {"a.test"}}, []string{"OTHER"}, []secrets.Var{{Name: "GH_TOKEN", Value: same}},
		env(map[string]string{"OTHER": same}), seq(1))
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") || !strings.Contains(err.Error(), "OTHER") || strings.Contains(err.Error(), same) {
		t.Fatalf("err = %v", err)
	}
	// The same through [secrets].
	_, err = Collect(map[string][]string{"GH_TOKEN": {"a.test"}}, nil, []secrets.Var{{Name: "GH_TOKEN", Value: same}, {Name: "FROM_SECRETS", Value: same}}, env(nil), seq(1))
	if err == nil || !strings.Contains(err.Error(), "FROM_SECRETS") || strings.Contains(err.Error(), same) {
		t.Fatalf("err = %v", err)
	}
}

// A passthrough value that is a secret that the proxy holds, under another name, would hand
// the agent the real value.
func TestCollectStopsWhenAPassthroughValueIsAHeldSecret(t *testing.T) {
	same := "the-same-value-in-both-0123"
	_, err := Collect(nil, []string{"OTHER"}, []secrets.Var{{Name: "FROM_SECRETS", Value: same}}, env(map[string]string{"OTHER": same}), seq(1))
	if err == nil || !strings.Contains(err.Error(), "FROM_SECRETS") || !strings.Contains(err.Error(), "OTHER") || strings.Contains(err.Error(), same) {
		t.Fatalf("err = %v", err)
	}
}

func TestCollectAllowsTwoHeldSecretsThatAreTheSame(t *testing.T) {
	same := "the-same-value-in-both-0123"
	b, err := Collect(nil, nil, []secrets.Var{{Name: "A", Value: same}, {Name: "B", Value: same}}, env(nil), seq(1))
	if err != nil || len(b.Secrets) != 2 || string(b.Secrets[0].Placeholder) == string(b.Secrets[1].Placeholder) {
		t.Fatalf("%v %v", b, err)
	}
	// Two credentials with one token are fine too: each has a placeholder of its own.
	b, err = Collect(map[string][]string{"X": {"a.test"}, "Y": {"a.test"}}, nil, nil, env(map[string]string{"X": same, "Y": same}), seq(1))
	if err != nil || string(b.Secrets[0].Placeholder) == string(b.Secrets[1].Placeholder) {
		t.Fatalf("%v", err)
	}
}

// One line names every held variable, says that it is searched for and that the container has a
// token, and where a setting belongs. Names only.
func TestLaunchLineSaysWhatIsHeldAndWhereASettingBelongs(t *testing.T) {
	l := LaunchLines(LaunchInfo{Held: []string{"NODE_ENV", "API_KEY"}, SwapHosts: []string{"api.example.com:443"}})
	if len(l) == 0 {
		t.Fatal("no lines")
	}
	for _, want := range []string{"API_KEY, NODE_ENV", "from [secrets]", "searches every request for it, at every host", "replacement token for each", "NODE_ENV=production belongs in [environment]", "secret_leak"} {
		if !strings.Contains(l[0], want) {
			t.Errorf("the line lacks %q: %s", want, l[0])
		}
	}
	if got := LaunchLines(LaunchInfo{Passthrough: []string{"X"}}); len(got) != 1 || strings.Contains(got[0], "searches every request") {
		t.Errorf("a launch with no held secret says it: %v", got)
	}
}
