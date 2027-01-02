package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/proxywire"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// The launch with [network.credentials]: what the agent holds, what goes to the
// proxy, and where. The values are made up here from parts, and look like no
// provider's token. "ghp_" is a classic GitHub prefix, which is what the warning
// is for, and the rest has hyphens so that no scanner reads it as a token.

func fakeClassic() string { return "ghp_" + "FAKE-TEST-VALUE-" + "0123456789" }
func fakeAPIKey() string  { return "sk-ant-" + "FAKE-TEST-VALUE-" + "9876543210" }

const credProject = "\n[network]\nunknown = \"deny\"\nallow = [\"github.com\", \"api.github.com\"]\n\n[network.credentials]\nGH_TOKEN = [\"github.com\", \"api.github.com\"]\n"

const secretsGlobal = "[secrets]\n1password = \"acct/env\"\n"

// everywhereExceptTheLoad returns every place that the real value could be, apart
// from the standard input of the proxy's load: argv and environment of each
// runtime call, the standard input of every other call, and what the agent was
// given.
func everywhereExceptTheLoad(f *netFixture) []string {
	var out []string
	for _, c := range f.net.calls {
		out = append(out, strings.Join(c.Args, " "), strings.Join(c.Env, "\n"))
		if f.net.label(c.Args) != "load-proxy" {
			out = append(out, string(c.Stdin))
		}
	}
	out = append(out, strings.Join(f.runArgv, " "))
	if f.runExtras != nil {
		out = append(out, strings.Join(f.runExtras.Env, "\n"))
		for _, v := range f.runExtras.Secrets {
			out = append(out, v.Name+"="+v.Value)
		}
	}
	for _, v := range f.runVars {
		out = append(out, v.Name+"="+v.Value)
	}
	for k, v := range f.runCfg.Environment {
		out = append(out, k+"="+v)
	}
	out = append(out, strings.Join(f.runCfg.PassthroughVars, " "))
	return out
}

func (f *netFixture) proxyLoad(t *testing.T) proxywire.LoadRequest {
	t.Helper()
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" {
			var doc proxywire.LoadRequest
			if err := json.Unmarshal(c.Stdin, &doc); err != nil {
				t.Fatal(err)
			}
			return doc
		}
	}
	t.Fatal("the proxy was never loaded")
	return proxywire.LoadRequest{}
}

func TestCredentialFromSecretsIsAPlaceholderInTheAgentAndRealOnlyInTheLoad(t *testing.T) {
	real := fakeClassic()
	f := setupNet(t, secretsGlobal, projectClaude+credProject)
	f.rec.resolved = []secrets.Var{
		{Name: "GH_TOKEN", Value: real, Source: "1password:acct/env"},
		{Name: "OTHER_SECRET", Value: "an-ordinary-secret-value", Source: "1password:acct/env"},
	}
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}

	// The agent gets a placeholder of the same length, with the prefix, and one
	// variable of that name. The other secret is as it was.
	var got []secrets.Var
	for _, v := range f.runVars {
		if v.Name == "GH_TOKEN" {
			got = append(got, v)
		}
	}
	if len(got) != 1 || got[0].Value == real || len(got[0].Value) != len(real) || !strings.HasPrefix(got[0].Value, "ghp_") || got[0].Source != "1password:acct/env" {
		t.Fatalf("GH_TOKEN for the agent = %+v", got)
	}
	if len(f.runVars) != 2 || f.runVars[1].Value != "an-ordinary-secret-value" {
		t.Errorf("vars = %+v", f.runVars)
	}

	// The real value is in no argument, environment, mount or other standard input,
	// and not in the agent's variables.
	for i, where := range everywhereExceptTheLoad(f) {
		if strings.Contains(where, real) {
			t.Errorf("the real value is in place %d: %.80s", i, where)
		}
	}
	// It is in the standard input of the proxy's load, in base64, with the placeholder
	// next to it, and nowhere in plain text.
	doc := f.proxyLoad(t)
	var found *proxywire.SecretValue
	for i := range doc.Secrets {
		if doc.Secrets[i].Name == "GH_TOKEN" {
			found = &doc.Secrets[i]
		}
	}
	if found == nil || string(found.Value) != real || !found.Credential || string(found.Placeholder) != got[0].Value {
		t.Fatalf("load secrets = %+v", doc.Secrets)
	}
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" && bytes.Contains(c.Stdin, []byte(real)) {
			t.Error("the real value is in plain text in the load document")
		}
	}
	if !strings.Contains(string(doc.Policy), `"credentials"`) || strings.Contains(string(doc.Policy), real) {
		t.Errorf("policy = %s", doc.Policy)
	}
	// The other secret goes to the proxy too, as a value that was passed in.
	if len(doc.Secrets) != 2 || doc.Secrets[1].Name != "OTHER_SECRET" || doc.Secrets[1].Credential {
		t.Errorf("secrets = %+v", doc.Secrets)
	}

	// The lines: what is pinned, the way out, and the classic token.
	for _, w := range []string{
		"GH_TOKEN is a placeholder in the container", "api.github.com, github.com",
		"Warning: GH_TOKEN starts with ghp_", "fine grained",
		"The proxy looks for the values of OTHER_SECRET, from passthrough_vars or [secrets]",
	} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
	if strings.Contains(stderr, real) || strings.Contains(stderr, "FAKE-TEST-VALUE") {
		t.Errorf("stderr shows the value:\n%s", stderr)
	}
	if !strings.Contains(stderr, "The agent's own provider (") || !strings.Contains(stderr, ") is not pinned") {
		t.Errorf("stderr does not say that the agent's provider is a way out:\n%s", stderr)
	}
}

func TestCredentialFromTheEnvironmentIsAddedForTheAgentAsAPlaceholder(t *testing.T) {
	real := fakeAPIKey()
	t.Setenv("GH_TOKEN", real)
	f := setupNet(t, "", projectClaude+credProject)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if len(f.runVars) != 1 || f.runVars[0].Name != "GH_TOKEN" || f.runVars[0].Value == real || len(f.runVars[0].Value) != len(real) || !strings.HasPrefix(f.runVars[0].Value, "sk-ant-") {
		t.Fatalf("vars = %+v", f.runVars)
	}
	for i, where := range everywhereExceptTheLoad(f) {
		if strings.Contains(where, real) {
			t.Errorf("the real value is in place %d", i)
		}
	}
	doc := f.proxyLoad(t)
	if len(doc.Secrets) != 1 || string(doc.Secrets[0].Value) != real {
		t.Errorf("secrets = %+v", doc.Secrets)
	}
}

func TestPlaceholdersAreNewForEachSession(t *testing.T) {
	var seen []string
	for i := 0; i < 2; i++ {
		t.Setenv("GH_TOKEN", fakeClassic())
		f := setupNet(t, "", projectClaude+credProject)
		if err := f.launch(); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, f.runVars[0].Value)
	}
	if seen[0] == seen[1] {
		t.Error("two sessions had the same placeholder")
	}
}

func TestCredentialWithNoValueStopsBeforeTheSidecars(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	f := setupNet(t, secretsGlobal, projectClaude+credProject)
	f.rec.resolved = []secrets.Var{{Name: "OTHER", Value: "an-ordinary-secret-value"}}
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") || !strings.Contains(err.Error(), "no value") {
		t.Fatalf("err = %v", err)
	}
	// The image is built and the secrets are fetched, and nothing else started.
	if !slices.Equal(f.rec.calls, []string{"lookup:1password", "build", "resolve"}) && !slices.Equal(f.rec.calls, []string{"build"}) {
		t.Errorf("calls = %v", f.rec.calls)
	}
	for _, c := range f.rec.calls {
		if c == "run" || c == "net" || c == "proxy" {
			t.Errorf("%q started with a credential that has no value", c)
		}
	}
}

func TestCredentialThatIsTooShortStopsAndNamesNoValue(t *testing.T) {
	short := "abc1234"
	t.Setenv("GH_TOKEN", short)
	f := setupNet(t, "", projectClaude+credProject)
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "GH_TOKEN") || strings.Contains(err.Error(), short) {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "run" || c == "net" || c == "proxy" {
			t.Errorf("%q started with a value that is too short", c)
		}
	}
}

// With no [network.credentials], what a launch with passthrough_vars and
// [secrets] hands the agent is what it was: the same variables with the same
// values, and the load document is the one it was, with no credential.
func TestPassthroughVarsAndSecretsAreAsTheyWereWithoutCredentials(t *testing.T) {
	t.Setenv("NPM_TOKEN", "an-npm-token-value-123")
	t.Setenv("SHORT", "abc1234")
	f := setupNet(t, "passthrough_vars = [\"NPM_TOKEN\", \"SHORT\"]\n"+secretsGlobal, projectClaude+netDeny)
	fetched := []secrets.Var{{Name: "API_KEY", Value: "an-api-key-value-456", Source: "1password:acct/env"}}
	f.rec.resolved = fetched
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	// The same list, the same values.
	if len(f.runVars) != 1 || f.runVars[0] != fetched[0] {
		t.Errorf("vars = %+v, want %+v", f.runVars, fetched)
	}
	// The real value of NPM_TOKEN is still handed on by name, as passthrough_vars always did.
	if !slices.Equal(f.runCfg.PassthroughVars, []string{"NPM_TOKEN", "SHORT"}) {
		t.Errorf("passthrough_vars = %v", f.runCfg.PassthroughVars)
	}
	// The proxy looks for the values that were passed in, and there are no credentials.
	doc := f.proxyLoad(t)
	var names []string
	for _, s := range doc.Secrets {
		if s.Credential || len(s.Placeholder) != 0 {
			t.Errorf("a credential in the load: %+v", s)
		}
		names = append(names, s.Name)
	}
	if !slices.Equal(names, []string{"API_KEY", "NPM_TOKEN"}) {
		t.Errorf("the proxy was given %v", names)
	}
	if strings.Contains(string(f.net.calls[len(f.net.calls)-1].Stdin), "placeholder") {
		t.Error("a placeholder in a launch with no credentials")
	}
	for _, w := range []string{"Warning: SHORT is shorter than 8 characters", "The proxy looks for the values of API_KEY, NPM_TOKEN, from passthrough_vars or [secrets]", "The agent's own provider ("} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
	if strings.Contains(stderr, "is a placeholder in the container") {
		t.Error("the lines talk about credentials, and there are none")
	}
}

// A launch with [network] and nothing passed in has the load document that it
// had before credentials: no secrets key.
func TestLoadHasNoSecretsWhenThereAreNone(t *testing.T) {
	f := setupNet(t, "", projectClaude+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" {
			if bytes.Contains(c.Stdin, []byte(`"secrets"`)) {
				t.Errorf("the load has a secrets key: %.200s", c.Stdin)
			}
			var got map[string]json.RawMessage
			if err := json.Unmarshal(c.Stdin, &got); err != nil {
				t.Fatal(err)
			}
			if _, ok := got["secrets"]; ok {
				t.Error("secrets key")
			}
		}
	}
}

// The agent's variable is the placeholder whether the real value came from
// [secrets] or from the environment, and both are dropped from the list that
// goes to the runtime CLI's environment.
func TestSecretsThatAreCredentialsAreNotInTheCLIEnvironment(t *testing.T) {
	real := fakeClassic()
	f := setupNet(t, secretsGlobal, projectClaude+credProject)
	f.rec.resolved = []secrets.Var{{Name: "GH_TOKEN", Value: real}}
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	for _, v := range f.runVars {
		if v.Value == real {
			t.Error("the real value is in the list that becomes the CLI's environment")
		}
	}
}

// A server's variable that is a name in [network.credentials] does reach the
// container, as a placeholder, so the launch does not warn that it will not. A
// variable that truly does not reach it still warns.
func TestServerVariableThatIsACredentialDoesNotWarn(t *testing.T) {
	net := "\n[network]\nunknown = \"deny\"\nallow = [\"mcp.example.com\"]\n\n[network.credentials]\n%s = [\"mcp.example.com\"]\n"
	t.Setenv("REMOTE_TOKEN", fakeAPIKey())
	t.Setenv("OTHER_TOKEN", fakeAPIKey())

	f := setupNet(t, "", mcpProject+fmt.Sprintf(net, "REMOTE_TOKEN"))
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "will not reach") || strings.Contains(out, "REMOTE_TOKEN, which") {
		t.Errorf("a false warning:\n%s", out)
	}

	f = setupNet(t, "", mcpProject+fmt.Sprintf(net, "OTHER_TOKEN"))
	out = captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "an MCP server reads REMOTE_TOKEN, which will not reach the container") {
		t.Errorf("no warning for a variable that is missing:\n%s", out)
	}
}

// [environment] values are in the config file in plain text, and are not searched
// for: only passthrough_vars and [secrets] values are.
func TestEnvironmentValuesAreNotSearchedFor(t *testing.T) {
	f := setupNet(t, "", projectClaude+"\n[environment]\nAWS_REGION = \"ap-southeast-2\"\n"+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if doc := f.proxyLoad(t); len(doc.Secrets) != 0 {
		t.Errorf("the proxy was given %+v", doc.Secrets)
	}
}

// A long value is shortened, and values over the limit are dropped, and the launch
// says so by name. The check is the code that the proxy runs, on the host.
func TestLongAndTooManyValuesAreNamedAtLaunch(t *testing.T) {
	long := strings.Repeat("Ab3-", 1500)
	t.Setenv("GH_TOKEN", long)
	var names []string
	for i := 0; i < 70; i++ {
		n := fmt.Sprintf("PASS_%02d", i)
		names = append(names, fmt.Sprintf("%q", n))
		t.Setenv(n, fmt.Sprintf("a-passed-in-value-number-%02d-xxxx", i))
	}
	f := setupNet(t, "passthrough_vars = ["+strings.Join(names, ", ")+"]\n", projectClaude+credProject)
	var err error
	out := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "GH_TOKEN is long, so the proxy looks for a window of 64 bytes") {
		t.Errorf("no line for the long value:\n%s", out)
	}
	// 1 credential, so 63 passed in values are searched for and 7 are not.
	if !strings.Contains(out, "Warning: PASS_63, PASS_64, PASS_65, PASS_66, PASS_67, PASS_68, PASS_69 are not searched for") {
		t.Errorf("no line for the dropped values:\n%s", out)
	}
	if strings.Contains(out, long[:40]) || strings.Contains(out, "a-passed-in-value") {
		t.Errorf("a value is in the lines")
	}
}

// A set that cannot be built stops the launch on the host, before any container.
func TestTooManyCredentialsStopTheLaunchBeforeTheSidecars(t *testing.T) {
	var creds strings.Builder
	for i := 0; i <= 64; i++ {
		n := fmt.Sprintf("CRED_%02d", i)
		t.Setenv(n, fmt.Sprintf("a-credential-value-number-%02d-xx", i))
		fmt.Fprintf(&creds, "%s = [\"github.com\"]\n", n)
	}
	f := setupNet(t, "", projectClaude+"\n[network]\nunknown = \"deny\"\nallow = [\"github.com\"]\n\n[network.credentials]\n"+creds.String())
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "65 credentials") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "net" || c == "proxy" || c == "run" {
			t.Errorf("%q started", c)
		}
	}
}
