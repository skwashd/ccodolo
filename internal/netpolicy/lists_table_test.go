package netpolicy

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/gitrules"
)

// The table of internal/blocklist/testdata/repositories.json, over HTTPS: a Git fetch and a page of
// the web, for a repository that [git] lists in fetch. The same table gives the same answers
// over SSH (internal/gitgateway) and in the launch warning (cmd).
func TestRepositoryTableOverHTTPS(t *testing.T) {
	b, err := os.ReadFile("../blocklist/testdata/repositories.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab struct {
		URLs     []string `json:"urls"`
		GitHosts []string `json:"git_hosts"`
		Cases    []struct {
			Host, Repo string
			Listed     bool
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &tab); err != nil {
		t.Fatal(err)
	}
	l, err := blocklist.Compile(blocklist.Entries{URLs: tab.URLs})
	if err != nil {
		t.Fatal(err)
	}
	set := blocklist.NewSet(l, tab.GitHosts)
	for _, c := range tab.Cases {
		in := Input{Agent: "claude", Unknown: "deny", Allow: []string{c.Host}}
		in.Git = gitrules.Rules{{Name: c.Host, Fetch: []string{c.Repo}}}
		p, err := Build(in)
		if err != nil {
			t.Fatal(err)
		}
		st := &State{Policy: &p, Lists: set}
		for name, req := range map[string]Request{
			"a git fetch": {Method: "GET", URL: "/" + c.Repo + ".git/info/refs?service=git-upload-pack", Host: c.Host, SNI: c.Host},
			"a page":      {Method: "GET", URL: "/" + c.Repo, Host: c.Host, SNI: c.Host},
		} {
			d := Decide(req, st)
			if listed := d.Code == CodeListedRepository; listed != c.Listed {
				t.Errorf("%s %s, %s: code %s, listed should be %v", c.Host, c.Repo, name, d.Code, c.Listed)
			}
			if !c.Listed && !d.Allow {
				t.Errorf("%s %s, %s: refused with %s", c.Host, c.Repo, name, d.Code)
			}
		}
	}
}
