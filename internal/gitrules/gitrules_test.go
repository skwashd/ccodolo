package gitrules

import "testing"

func TestAccess(t *testing.T) {
	rules := Rules{
		{Name: "github.com", Push: []string{"Acme/App"}, Fetch: []string{"acme/lib"}},
		{Name: "git.example.com", Port: 2222, Push: []string{"Team/App"}, Public: true},
	}
	for _, tt := range []struct {
		host, repo string
		r, w, pub  bool
	}{
		{"github.com", "acme/app", true, true, false},
		{"GitHub.com", "/ACME/APP.git", true, true, false},
		{"github.com", "acme/lib.git", true, false, false},
		{"github.com", "acme/other", false, false, false},
		{"github.com", "acme/app.git.git", false, false, false},
		{"github.com", "../x/y", false, false, false},
		{"github.com", "acme", false, false, false},
		{"git.example.com:2222", "Team/App", true, true, false},
		{"git.example.com:2222", "team/app", false, false, true},
		{"git.example.com:2222", "/Team/App", false, false, false},
		{"git.example.com", "Team/App", false, false, false},
		{"other.example.com", "a/b", false, false, false},
	} {
		r, w, pub := rules.Access(tt.host, tt.repo)
		if r != tt.r || w != tt.w || pub != tt.pub {
			t.Errorf("Access(%q, %q) = %v %v %v, want %v %v %v", tt.host, tt.repo, r, w, pub, tt.r, tt.w, tt.pub)
		}
	}
	if r, w, pub := Rules(nil).Access("github.com", "a/b"); r || w || pub {
		t.Error("no rules allowed something")
	}
}

func TestKnownForgesOnlyOnPort22(t *testing.T) {
	for host, want := range map[string]bool{
		"github.com": true, "GitHub.com": true, "gitlab.com": true, "bitbucket.org": true, "codeberg.org": true,
		"github.com:2222": false, "git.example.com": false,
	} {
		if got := KnownForge(host); got != want {
			t.Errorf("KnownForge(%q) = %v", host, got)
		}
	}
	if got := (Host{Name: "github.com", Port: 22}).Address(); got != "github.com" {
		t.Errorf("Address = %q", got)
	}
	if got := (Host{Name: "::1", Port: 2222}).Address(); got != "[::1]:2222" {
		t.Errorf("Address = %q", got)
	}
}
