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
	// The other secret is a replacement token too: every secret that [secrets] fetched is
	// held by the proxy when [network] is on, whether or not it is a credential.
	if len(f.runVars) != 2 || f.runVars[1].Name != "OTHER_SECRET" || f.runVars[1].Value == "an-ordinary-secret-value" ||
		len(f.runVars[1].Value) != len("an-ordinary-secret-value") {
		t.Errorf("vars = %+v", f.runVars)
	}

	// The real value of either secret is in no argument, environment, mount or other
	// standard input, and not in the agent's variables.
	for i, where := range everywhereExceptTheLoad(f) {
		if strings.Contains(where, real) || strings.Contains(where, "an-ordinary-secret-value") {
			t.Errorf("a real value is in place %d: %.80s", i, where)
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
	// The other secret goes to the proxy too, with no hosts of its own, and the agent's
	// replacement token is the placeholder that the proxy was given.
	if len(doc.Secrets) != 2 || doc.Secrets[1].Name != "OTHER_SECRET" || doc.Secrets[1].Credential ||
		string(doc.Secrets[1].Value) != "an-ordinary-secret-value" || string(doc.Secrets[1].Placeholder) != f.runVars[1].Value {
		t.Errorf("secrets = %+v", doc.Secrets)
	}

	// The lines: what is pinned, the way out, and the classic token.
	for _, w := range []string{
		"GH_TOKEN is a placeholder in the container", "api.github.com, github.com",
		"Warning: GH_TOKEN starts with ghp_", "fine grained",
		"OTHER_SECRET from [secrets] is held by the proxy, and the container has a replacement token for it",
		"in a request header, over HTTPS, at the hosts that you listed in allow (api.github.com:443, github.com:443)",
		"and at the agent's own hosts (api.anthropic.com:443, platform.claude.com:443)",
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

// With [network] on and no [network.credentials], a secret that [secrets] fetched is a
// replacement token in the container and the real value is with the proxy only.
// passthrough_vars is as it always was: the real value in the container, by name, and
// the proxy is given none of it and does not look for it.
func TestFetchedSecretsAreHeldAndPassthroughVarsAreAsTheyWere(t *testing.T) {
	t.Setenv("NPM_TOKEN", "an-npm-token-value-123")
	t.Setenv("SHORT", "abc1234")
	t.Setenv("AWS_REGION", "ap-southeast-2")
	f := setupNet(t, "passthrough_vars = [\"NPM_TOKEN\", \"SHORT\", \"AWS_REGION\", \"UNSET_ONE\"]\n"+secretsGlobal, projectClaude+netDeny)
	fetched := []secrets.Var{{Name: "API_KEY", Value: "an-api-key-value-456", Source: "1password:acct/env"}}
	f.rec.resolved = fetched
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	// The agent has a token of the same length and no real value.
	if len(f.runVars) != 1 || f.runVars[0].Name != "API_KEY" || f.runVars[0].Source != fetched[0].Source ||
		f.runVars[0].Value == fetched[0].Value || len(f.runVars[0].Value) != len(fetched[0].Value) {
		t.Errorf("vars = %+v, want a replacement for %+v", f.runVars, fetched)
	}
	// The real value of passthrough_vars is still handed on by name, as it always was.
	if !slices.Equal(f.runCfg.PassthroughVars, []string{"NPM_TOKEN", "SHORT", "AWS_REGION", "UNSET_ONE"}) {
		t.Errorf("passthrough_vars = %v", f.runCfg.PassthroughVars)
	}
	// The proxy is given the fetched secret and none of passthrough_vars.
	doc := f.proxyLoad(t)
	if len(doc.Secrets) != 1 || doc.Secrets[0].Name != "API_KEY" || doc.Secrets[0].Credential || string(doc.Secrets[0].Placeholder) != f.runVars[0].Value {
		t.Errorf("the proxy was given %+v", doc.Secrets)
	}
	for _, c := range f.net.calls {
		for _, v := range []string{"an-npm-token-value-123", "abc1234", "ap-southeast-2"} {
			if bytes.Contains(c.Stdin, []byte(v)) || strings.Contains(strings.Join(c.Args, " "), v) {
				t.Errorf("the proxy side was given the value of a passthrough_vars entry: %s", c.Args)
			}
		}
	}
	for _, w := range []string{
		"API_KEY from [secrets] is held by the proxy", "The agent's own provider (",
		"AWS_REGION, NPM_TOKEN, SHORT from passthrough_vars are in the container as the real values, and the proxy does not look for them",
	} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
	if strings.Contains(stderr, "UNSET_ONE") || strings.Contains(stderr, "is a placeholder in the container") {
		t.Errorf("stderr is wrong:\n%s", stderr)
	}
	for _, v := range []string{"an-npm-token-value-123", "an-api-key-value-456"} {
		if strings.Contains(stderr, v) {
			t.Errorf("a value is in the lines")
		}
	}
}

// A name that passthrough_vars and [secrets] both supply asks for the real value in the container
// and for a replacement token. The launch stops before any container, and the message names the
// variable, both sources and what to do. Without [network] the same name has always stopped
// the launch, with the shorter message that it has always had.
func TestAPassthroughNameThatIsAlsoAFetchedSecretStopsBeforeAnyContainer(t *testing.T) {
	t.Setenv("API_KEY", "an-api-key-value-456")
	f := setupNet(t, "passthrough_vars = [\"API_KEY\"]\n"+secretsGlobal, projectClaude+netDeny)
	f.rec.resolved = []secrets.Var{{Name: "API_KEY", Value: "an-api-key-value-456", Source: "1password:acct/env"}}
	err := f.launch()
	if err == nil {
		t.Fatal("no error")
	}
	for _, w := range []string{`"API_KEY"`, "1password:acct/env", "passthrough_vars (global config)", "real value in the container", "replacement token", "Remove"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("err lacks %q: %v", w, err)
		}
	}
	if strings.Contains(err.Error(), "an-api-key-value-456") {
		t.Error("the error shows the value")
	}
	for _, c := range f.rec.calls {
		if c == "run" || c == "net" || c == "proxy" {
			t.Errorf("%q started", c)
		}
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.net.calls)
	}

	// Without [network] the launch stops too, with the old message.
	f = setupNet(t, "passthrough_vars = [\"API_KEY\"]\n"+secretsGlobal, projectClaude)
	f.rec.resolved = []secrets.Var{{Name: "API_KEY", Value: "an-api-key-value-456", Source: "1password:acct/env"}}
	err = f.launch()
	if err == nil || !strings.Contains(err.Error(), `secret "API_KEY" from 1password:acct/env conflicts with passthrough_vars`) || strings.Contains(err.Error(), "replacement token") {
		t.Errorf("err = %v", err)
	}
}

// A fetched secret under 8 characters cannot get a safe replacement token, and the real value
// must not be passed through quietly, so the launch stops before any container.
func TestAShortFetchedSecretStopsBeforeAnyContainer(t *testing.T) {
	f := setupNet(t, secretsGlobal, projectClaude+netDeny)
	f.rec.resolved = []secrets.Var{{Name: "DB_PORT", Value: "5432", Source: "1password:acct/env"}, {Name: "API_KEY", Value: "an-api-key-value-456"}}
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "DB_PORT") || !strings.Contains(err.Error(), "[environment]") || strings.Contains(err.Error(), "5432") || strings.Contains(err.Error(), "API_KEY") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "run" || c == "net" || c == "proxy" {
			t.Errorf("%q started", c)
		}
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.net.calls)
	}
}

// The AWS key pair from [secrets] is held by the proxy, which signs AWS requests with it. The
// agent gets placeholders in the shape of AWS keys, the real pair is only in the load document,
// and the launch says so, without a value.
func TestTheAWSKeyPairIsHeldAndTheProxySignsWithIt(t *testing.T) {
	realID, realSecret := "AKIA"+"REALVALUE0123456", "RealSecret+abcdefghijklmnop/qrstuv0123456789"
	f := setupNet(t, secretsGlobal, projectClaude+"\n[network]\nunknown = \"deny\"\nallow = [\"docs.example.com\", \"sts.amazonaws.com\", \"s3.us-east-1.amazonaws.com\"]\n")
	f.rec.resolved = []secrets.Var{
		{Name: "AWS_ACCESS_KEY_ID", Value: realID, Source: "1password:acct/env"},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: realSecret, Source: "1password:acct/env"},
		{Name: "AWS_REGION", Value: "ap-southeast-2", Source: "1password:acct/env"},
	}
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	agent := map[string]string{}
	for _, v := range f.runVars {
		agent[v.Name] = v.Value
	}
	if id := agent["AWS_ACCESS_KEY_ID"]; len(id) != 20 || !strings.HasPrefix(id, "AKIA") || id == realID {
		t.Errorf("the agent's key ID has the wrong shape: %d characters", len(id))
	}
	if s := agent["AWS_SECRET_ACCESS_KEY"]; len(s) != 40 || s == realSecret {
		t.Errorf("the agent's secret access key has the wrong shape: %d characters", len(s))
	}
	for i, where := range everywhereExceptTheLoad(f) {
		if strings.Contains(where, realID) || strings.Contains(where, realSecret) {
			t.Errorf("a real value is in place %d: %.80s", i, where)
		}
	}
	doc := f.proxyLoad(t)
	got := map[string]proxywire.SecretValue{}
	for _, s := range doc.Secrets {
		got[s.Name] = s
	}
	for name, real := range map[string]string{"AWS_ACCESS_KEY_ID": realID, "AWS_SECRET_ACCESS_KEY": realSecret} {
		s, ok := got[name]
		if !ok || string(s.Value) != real || s.Credential || string(s.Placeholder) != agent[name] {
			t.Errorf("%s in the load: %+v", name, s)
		}
	}
	for _, c := range f.net.calls {
		if f.net.label(c.Args) == "load-proxy" && (bytes.Contains(c.Stdin, []byte(realID)) || bytes.Contains(c.Stdin, []byte(realSecret))) {
			t.Error("a real value is in plain text in the load document")
		}
	}
	for _, w := range []string{
		"The proxy holds the real value of AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY, from [secrets]",
		"Requests over HTTPS to s3.us-east-1.amazonaws.com:443, sts.amazonaws.com:443, which you named in allow, are signed by the proxy",
		"AWS_REGION from [secrets] is held by the proxy",
	} {
		if !strings.Contains(stderr, w) {
			t.Errorf("stderr lacks %q:\n%s", w, stderr)
		}
	}
	if strings.Contains(stderr, realID) || strings.Contains(stderr, realSecret) || strings.Contains(stderr, "AWS_ACCESS_KEY_ID from [secrets] is held") {
		t.Errorf("stderr shows a value, or names the pair as swapped:\n%s", stderr)
	}
}

// With no AWS host in allow nothing is signed, and the launch says so by name.
func TestTheAWSKeyPairWithNoAWSHostInAllowWarnsThatNothingIsSigned(t *testing.T) {
	f := setupNet(t, secretsGlobal, projectClaude+netDeny)
	f.rec.resolved = []secrets.Var{
		{Name: "AWS_ACCESS_KEY_ID", Value: "AKIA" + "REALVALUE0123456", Source: "1password:acct/env"},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: "RealSecret+abcdefghijklmnop/qrstuv0123456789", Source: "1password:acct/env"},
	}
	var err error
	stderr := captureStderr(t, func() { err = f.launch() })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr, "Warning: the proxy holds the real value of AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY") || !strings.Contains(stderr, "nothing will be signed") {
		t.Errorf("no warning:\n%s", stderr)
	}
}

// One of the pair, or a session token, stops the launch before any container, naming the name
// and never a value.
func TestAnIncompleteAWSKeyPairOrASessionTokenStopsBeforeAnyContainer(t *testing.T) {
	for _, tc := range []struct {
		name string
		vars []secrets.Var
		want []string
	}{
		{"id alone", []secrets.Var{{Name: "AWS_ACCESS_KEY_ID", Value: "AKIA" + "REALVALUE0123456"}}, []string{"AWS_ACCESS_KEY_ID", "no AWS_SECRET_ACCESS_KEY"}},
		{"secret alone", []secrets.Var{{Name: "AWS_SECRET_ACCESS_KEY", Value: "aws-secret-key-value-0123456789"}}, []string{"AWS_SECRET_ACCESS_KEY", "no AWS_ACCESS_KEY_ID"}},
		{"session token", []secrets.Var{
			{Name: "AWS_ACCESS_KEY_ID", Value: "ASIA" + "REALVALUE0123456"}, {Name: "AWS_SECRET_ACCESS_KEY", Value: "aws-secret-key-value-0123456789"},
			{Name: "AWS_SESSION_TOKEN", Value: "aws-session-token-value-0123456789"},
		}, []string{"AWS_SESSION_TOKEN", "session token", "temporary credentials", "passthrough_vars"}},
	} {
		f := setupNet(t, secretsGlobal, projectClaude+netDeny)
		f.rec.resolved = tc.vars
		err := f.launch()
		if err == nil {
			t.Errorf("%s: no error", tc.name)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: err lacks %q: %v", tc.name, w, err)
			}
		}
		for _, v := range tc.vars {
			if strings.Contains(err.Error(), v.Value) {
				t.Errorf("%s: the error shows a value", tc.name)
			}
		}
		if len(f.net.calls) != 0 {
			t.Errorf("%s: the runtime was called: %v", tc.name, f.net.calls)
		}
	}
}

// A name in [network.credentials] that is one of the three still stops the launch, and the
// message points to [secrets] for the key pair.
func TestAnAWSNameInNetworkCredentialsStillStops(t *testing.T) {
	f := setupNet(t, secretsGlobal, projectClaude+"\n[network]\nunknown = \"deny\"\nallow = [\"s3.amazonaws.com\"]\n\n[network.credentials]\nAWS_SECRET_ACCESS_KEY = [\"s3.amazonaws.com\"]\n")
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "AWS_SECRET_ACCESS_KEY") || !strings.Contains(err.Error(), "[secrets]") || !strings.Contains(err.Error(), "AWS_ACCESS_KEY_ID") {
		t.Fatalf("err = %v", err)
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.net.calls)
	}
}

// With [network] off, nothing changes: a secret and passthrough_vars put the real value in the
// container, the same list and the same names, and no sidecar is started.
func TestWithoutNetworkSecretsAndPassthroughVarsAreRealValuesAsBefore(t *testing.T) {
	t.Setenv("NPM_TOKEN", "an-npm-token-value-123")
	f := setupNet(t, "passthrough_vars = [\"NPM_TOKEN\"]\n"+secretsGlobal, projectClaude)
	fetched := []secrets.Var{
		{Name: "API_KEY", Value: "an-api-key-value-456", Source: "1password:acct/env"},
		{Name: "AWS_SECRET_ACCESS_KEY", Value: "aws-secret-key-value-0123456789", Source: "1password:acct/env"},
		{Name: "PORT", Value: "80", Source: "1password:acct/env"},
	}
	f.rec.resolved = fetched
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.rec.runVars, fetched) {
		t.Errorf("vars = %+v, want %+v", f.rec.runVars, fetched)
	}
	if f.rec.runCfg == nil || !slices.Equal(f.rec.runCfg.PassthroughVars, []string{"NPM_TOKEN"}) {
		t.Errorf("passthrough_vars = %+v", f.rec.runCfg)
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called with [network] off: %v", f.net.calls)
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

// [environment] values are in the config file in plain text, and are not secrets: the container
// has them as they are, and the proxy is given none and does not search for them.
func TestEnvironmentValuesAreNotSecrets(t *testing.T) {
	f := setupNet(t, "", projectClaude+"\n[environment]\nAWS_REGION = \"ap-southeast-2\"\nPORT = \"80\"\n"+netDeny)
	if err := f.launch(); err != nil {
		t.Fatal(err)
	}
	if doc := f.proxyLoad(t); len(doc.Secrets) != 0 {
		t.Errorf("the proxy was given %+v", doc.Secrets)
	}
	if f.runCfg.Environment["AWS_REGION"] != "ap-southeast-2" || f.runCfg.Environment["PORT"] != "80" {
		t.Errorf("environment = %v", f.runCfg.Environment)
	}
	for _, c := range f.net.calls {
		if bytes.Contains(c.Stdin, []byte("ap-southeast-2")) {
			t.Errorf("a setting in [environment] went to the proxy side: %s", c.Args)
		}
	}
}

// A long value is shortened and the launch says so by name. The check is the code
// that the proxy runs, on the host. passthrough_vars is not searched for at all, however
// many there are.
func TestLongValuesAreNamedAtLaunchAndPassthroughVarsAreNotCounted(t *testing.T) {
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
	if doc := f.proxyLoad(t); len(doc.Secrets) != 1 {
		t.Errorf("the proxy was given %d secrets, and 70 passthrough_vars are not its business", len(doc.Secrets))
	}
	if strings.Contains(out, long[:40]) || strings.Contains(out, "a-passed-in-value") || strings.Contains(out, "are not searched for") {
		t.Errorf("the lines are wrong:\n%s", out)
	}
}

// More secrets than the proxy can hold stop the launch before any container, and the error
// names the ones that are over.
func TestTooManyFetchedSecretsStopTheLaunchByName(t *testing.T) {
	f := setupNet(t, secretsGlobal, projectClaude+netDeny)
	var vars []secrets.Var
	for i := 0; i < 66; i++ {
		vars = append(vars, secrets.Var{Name: fmt.Sprintf("SECRET_%02d", i), Value: fmt.Sprintf("a-secret-value-number-%02d-xxxx", i), Source: "1password:acct/env"})
	}
	f.rec.resolved = vars
	err := f.launch()
	if err == nil || !strings.Contains(err.Error(), "66 secrets") || !strings.Contains(err.Error(), "at most 64") || !strings.Contains(err.Error(), "SECRET_64, SECRET_65") || strings.Contains(err.Error(), "a-secret-value") {
		t.Fatalf("err = %v", err)
	}
	if len(f.net.calls) != 0 {
		t.Errorf("the runtime was called: %v", f.net.calls)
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
	if err == nil || !strings.Contains(err.Error(), "65 secrets") {
		t.Fatalf("err = %v", err)
	}
	for _, c := range f.rec.calls {
		if c == "net" || c == "proxy" || c == "run" {
			t.Errorf("%q started", c)
		}
	}
}
