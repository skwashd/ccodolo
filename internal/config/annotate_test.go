package config

import (
	"reflect"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// annotateFixture returns a global and a project config that between them
// set every serialised Config field, with clashes in each merged field.
func annotateFixture(t *testing.T) (global, project *Config) {
	t.Helper()
	tmuxOn, tmuxOff := true, false
	global = &Config{
		Agent:           "claude",
		Runtime:         "docker",
		Memory:          "4g",
		Tmux:            &tmuxOn,
		Tools:           map[string]string{"python": "", "nodejs": "22-slim"},
		Build:           BuildConfig{RootSteps: []string{"RUN echo global-root"}, CustomSteps: []string{"RUN echo global"}},
		Volumes:         []Volume{{Host: "~/.aws", Container: "/home/coder/.aws", ReadOnly: true}, {Host: "~/global-data", Container: "/data"}},
		Environment:     map[string]string{"AWS_PROFILE": "dev", "REGION": "global"},
		PassthroughVars: []string{"GITHUB_TOKEN"},
		Secrets:         map[string]SecretRefs{"1password": {"global-ref", "shared-ref"}},
	}
	project = &Config{
		Agent:           "codex",
		Memory:          "8g",
		Tmux:            &tmuxOff,
		Tools:           map[string]string{"nodejs": "24-slim", "uv": ""},
		Build:           BuildConfig{CustomSteps: []string{"RUN echo \"quoted\" \\\n  && tab\there"}},
		Volumes:         []Volume{{Host: "~/old", Container: "/project"}, {Host: "~/project-data", Container: "/data"}, {Host: "~/new", Container: "/project"}},
		Environment:     map[string]string{"REGION": "project", "has.dot": "x"},
		PassthroughVars: []string{"GITHUB_TOKEN", "NPM_TOKEN"},
		Secrets:         map[string]SecretRefs{"1password": {"shared-ref", "project-ref"}},
	}
	return global, project
}

// TestAnnotateFixtureSetsEveryField fails when Config gains a serialised
// field the fixture leaves unset, so the round trip below covers it too.
func TestAnnotateFixtureSetsEveryField(t *testing.T) {
	global, project := annotateFixture(t)
	merged := Merge(global, project)

	var check func(v reflect.Value, prefix string)
	check = func(v reflect.Value, prefix string) {
		typ := v.Type()
		for i := range typ.NumField() {
			f := typ.Field(i)
			if f.Tag.Get("toml") == "-" {
				continue
			}
			fv := v.Field(i)
			if f.Type.Kind() == reflect.Struct {
				check(fv, prefix+f.Name+".")
				continue
			}
			if fv.IsZero() {
				t.Errorf("annotateFixture leaves %s%s unset; set it so WriteAnnotated is tested on it", prefix, f.Name)
			}
		}
	}
	check(reflect.ValueOf(*merged), "")
}

func TestWriteAnnotatedRoundTrip(t *testing.T) {
	global, project := annotateFixture(t)
	merged := Merge(global, project)

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}

	var got Config
	md, err := toml.Decode(b.String(), &got)
	if err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, b.String())
	}
	if undecoded := md.Undecoded(); len(undecoded) > 0 {
		t.Errorf("output has keys Config does not know: %v", undecoded)
	}

	want := *merged
	want.Build.CustomStepOrigins, want.Build.RootStepOrigins = nil, nil
	want.EnvironmentOrigins, want.SecretOrigins = nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("round trip differs\n got: %+v\nwant: %+v\noutput:\n%s", got, want, b.String())
	}
}

func TestWriteAnnotatedNotes(t *testing.T) {
	global, project := annotateFixture(t)
	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, Merge(global, project)); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	for _, want := range []string{
		`agent = "codex"  # project (overrides global: "claude")`,
		`runtime = "docker"  # global`,
		`tmux = false  # project (overrides global: true)`,
		`  "GITHUB_TOKEN",  # global`,
		`  "NPM_TOKEN",  # project`,
		`nodejs = "24-slim"  # project (overrides global: "22-slim")`,
		`python = ""  # global`,
		`uv = ""  # project`,
		`  "RUN echo global-root",  # global`,
		`  "RUN echo \"quoted\" \\\n  && tab\there",  # project`,
		"[[volumes]]  # global\nhost = \"~/.aws\"",
		`[[volumes]]  # project (overrides global: host = "~/global-data")`,
		`[[volumes]]  # project (overrides earlier project: host = "~/old")`,
		`AWS_PROFILE = "dev"  # global`,
		`REGION = "project"  # project (overrides global: "global")`,
		`"has.dot" = "x"  # project`,
		`  "global-ref",  # global`,
		`  "shared-ref",  # project`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
}

// A container path the global file lists twice is in merged twice (see
// Merge), and a launch mounts it twice. The dump must show both, not one.
func TestWriteAnnotatedDuplicateGlobalVolume(t *testing.T) {
	global := &Config{Volumes: []Volume{
		{Host: "~/a", Container: "/data"},
		{Host: "~/b", Container: "/data"},
	}}
	project := &Config{}
	merged := Merge(global, project)

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	var got Config
	if _, err := toml.Decode(out, &got); err != nil {
		t.Fatalf("output is not valid TOML: %v\n%s", err, out)
	}
	if !reflect.DeepEqual(got.Volumes, merged.Volumes) {
		t.Errorf("volumes differ\n got: %+v\nwant: %+v\noutput:\n%s", got.Volumes, merged.Volumes, out)
	}

	for _, want := range []string{
		`[[volumes]]  # global (overrides earlier global: host = "~/a")`,
		`[[volumes]]  # global (duplicate container path: a launch mounts "/data" twice and the container fails to start)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q\n%s", want, out)
		}
	}
}

func TestWriteAnnotatedDefaultsAndUnset(t *testing.T) {
	global, project := &Config{}, &Config{}
	merged := Merge(global, project)
	merged.Agent = "claude" // what dump and a launch fill in

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, merged); err != nil {
		t.Fatal(err)
	}
	if got, want := b.String(), "agent = \"claude\"  # default\n"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestWriteAnnotatedSecretsTurnedOff(t *testing.T) {
	global := &Config{Secrets: map[string]SecretRefs{"1password": {"a", "b"}}}
	project := &Config{Secrets: map[string]SecretRefs{"1password": {}}}

	var b strings.Builder
	if err := WriteAnnotated(&b, global, project, Merge(global, project)); err != nil {
		t.Fatal(err)
	}
	want := `1password = []  # project (turns off global refs: "a", "b")`
	if !strings.Contains(b.String(), want) {
		t.Errorf("output lacks %q\n%s", want, b.String())
	}
}

func TestQuote(t *testing.T) {
	in := "a\"b\\c\x01\x7fé\r\f\b"
	var got struct{ S string }
	if _, err := toml.Decode("S = "+quote(in), &got); err != nil {
		t.Fatalf("quote(%q) = %s is not valid TOML: %v", in, quote(in), err)
	}
	if got.S != in {
		t.Errorf("round trip = %q, want %q", got.S, in)
	}
}
