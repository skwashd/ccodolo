package gitenv

import (
	"strings"
	"testing"
)

const pub = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIEXAMPLE"

func settings(sign bool) *Settings {
	return &Settings{Name: "Dave Example", Email: "dave@example.com", Sign: sign, PublicKey: pub}
}

func TestEnv(t *testing.T) {
	covered := []Entry{{"core.attributesFile", "/a"}, {"filter.x.clean", "c"}}
	t.Run("nothing to add", func(t *testing.T) {
		env, err := Env(map[string]string{"GIT_CONFIG_COUNT": "3"}, nil, nil)
		if err != nil || env != nil {
			t.Errorf("env = %v, %v", env, err)
		}
	})
	t.Run("the cover alone", func(t *testing.T) {
		env, err := Env(nil, covered, nil)
		if err != nil || env["GIT_CONFIG_COUNT"] != "2" || env["GIT_CONFIG_KEY_1"] != "filter.x.clean" || env["GIT_CONFIG_VALUE_0"] != "/a" || len(env) != 5 {
			t.Errorf("env = %v, %v", env, err)
		}
	})
	t.Run("the cover first, then signing, one count", func(t *testing.T) {
		env, err := Env(nil, covered, settings(true))
		if err != nil {
			t.Fatal(err)
		}
		if env["GIT_CONFIG_COUNT"] != "9" || env["GIT_CONFIG_KEY_0"] != "core.attributesFile" || env["GIT_CONFIG_KEY_2"] != "user.name" || env["GIT_CONFIG_KEY_8"] != "tag.gpgsign" {
			t.Errorf("env = %v", env)
		}
		if n := strings.Count(strings.Join(keys(env), " "), "GIT_CONFIG_COUNT"); n != 1 {
			t.Errorf("%d counts", n)
		}
	})
	t.Run("the environment count is continued", func(t *testing.T) {
		env, err := Env(map[string]string{"GIT_CONFIG_COUNT": " 4 "}, covered, settings(false))
		if err != nil || env["GIT_CONFIG_COUNT"] != "8" || env["GIT_CONFIG_KEY_4"] != "core.attributesFile" || env["GIT_CONFIG_KEY_7"] != "user.email" {
			t.Errorf("env = %v, %v", env, err)
		}
		if _, set := env["GIT_CONFIG_KEY_3"]; set {
			t.Error("an entry of the user's was written")
		}
	})
	t.Run("sign off sets only the name and the address", func(t *testing.T) {
		env, err := Env(nil, nil, settings(false))
		if err != nil || env["GIT_CONFIG_COUNT"] != "2" || env["GIT_CONFIG_KEY_0"] != "user.name" || env["GIT_CONFIG_VALUE_1"] != "dave@example.com" || len(env) != 5 {
			t.Errorf("env = %v, %v", env, err)
		}
	})
	t.Run("a bad count", func(t *testing.T) {
		for _, bad := range []string{"x", "-1", "", "1.5"} {
			if _, err := Env(map[string]string{"GIT_CONFIG_COUNT": bad}, covered, nil); err == nil || !strings.Contains(err.Error(), "GIT_CONFIG_COUNT") {
				t.Errorf("count %q: %v", bad, err)
			}
		}
	})
	t.Run("the input is not changed", func(t *testing.T) {
		in := map[string]string{"GIT_CONFIG_COUNT": "1", "GIT_CONFIG_KEY_0": "a.b", "GIT_CONFIG_VALUE_0": "v"}
		if _, err := Env(in, covered, settings(true)); err != nil {
			t.Fatal(err)
		}
		if len(in) != 3 || in["GIT_CONFIG_COUNT"] != "1" || len(covered) != 2 {
			t.Errorf("in = %v", in)
		}
	})
}

func keys(m map[string]string) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSettingsEntries(t *testing.T) {
	es, err := settings(true).Entries()
	if err != nil {
		t.Fatal(err)
	}
	want := []Entry{
		{"user.name", "Dave Example"}, {"user.email", "dave@example.com"},
		{"gpg.format", "ssh"}, {"gpg.ssh.program", SignProgram},
		{"user.signingkey", "key::" + pub}, {"commit.gpgsign", "true"}, {"tag.gpgsign", "true"},
	}
	if len(es) != len(want) {
		t.Fatalf("entries = %v", es)
	}
	for i := range want {
		if es[i] != want[i] {
			t.Errorf("entry %d = %v, want %v", i, es[i], want[i])
		}
	}
	for name, s := range map[string]Settings{
		"no key":          {Name: "n", Email: "e", Sign: true},
		"not a key":       {Name: "n", Email: "e", Sign: true, PublicKey: "hello"},
		"newline in name": {Name: "n\nx", Email: "e"},
		"NUL in email":    {Name: "n", Email: "e\x00"},
	} {
		if _, err := s.Entries(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A different program is for tests.
	s := *settings(true)
	s.Program = "/tmp/x"
	if es, _ := s.Entries(); es[3][1] != "/tmp/x" {
		t.Errorf("program = %v", es[3])
	}
}

func TestCheckEnvironment(t *testing.T) {
	const email = "dave@example.com"
	for _, name := range IdentityVars {
		if err := CheckEnvironment(map[string]string{name: "someone@else.example"}, email); err == nil {
			t.Errorf("%s set to another address was accepted", name)
		} else if strings.Contains(err.Error(), "someone@else.example") || !strings.Contains(err.Error(), name) {
			t.Errorf("error = %v", err)
		}
		if err := CheckEnvironment(map[string]string{name: email}, email); err != nil {
			t.Errorf("%s set to the same address: %v", name, err)
		}
		// Same text, different case, is another address: the match is exact.
		if err := CheckEnvironment(map[string]string{name: "Dave@example.com"}, email); err == nil {
			t.Errorf("%s with another case was accepted", name)
		}
	}
	if err := CheckEnvironment(map[string]string{"GIT_AUTHOR_EMAIL": "a@b.c", "OTHER": "x"}, email); err != nil {
		t.Errorf("the author may differ: %v", err)
	}
	if err := CheckEnvironment(nil, email); err != nil {
		t.Error(err)
	}
}

func TestCheckNames(t *testing.T) {
	t.Run("a name whose value differs", func(t *testing.T) {
		err := CheckNames("passthrough_vars", []string{"A", "GIT_COMMITTER_EMAIL"}, func(n string) bool { return n == "GIT_COMMITTER_EMAIL" })
		if err == nil || !strings.Contains(err.Error(), "passthrough_vars sets GIT_COMMITTER_EMAIL") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("the callback is called only for the names that matter", func(t *testing.T) {
		var asked []string
		_ = CheckNames("a secret", []string{"A", "B", "GIT_COMMITTER_EMAIL"}, func(n string) bool { asked = append(asked, n); return false })
		if len(asked) != 1 || asked[0] != "GIT_COMMITTER_EMAIL" {
			t.Errorf("asked = %v", asked)
		}
	})
	t.Run("a name that is not listed", func(t *testing.T) {
		if err := CheckNames("a secret", []string{"A"}, func(string) bool { t.Error("asked"); return true }); err != nil {
			t.Error(err)
		}
	})
}
