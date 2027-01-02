package blocklist

import (
	"encoding/json"
	"os"
	"testing"
)

// repositoryTable is the table in testdata/repositories.json. The tests of the web check, the
// gateway and the launch warning read the same file with a type of their own.
type repositoryTable struct {
	URLs     []string `json:"urls"`
	GitHosts []string `json:"git_hosts"`
	Cases    []struct {
		Host   string `json:"host"`
		Repo   string `json:"repo"`
		Listed bool   `json:"listed"`
		SSH    *bool  `json:"ssh"`
	} `json:"cases"`
}

func loadTable(t *testing.T) (repositoryTable, *Set) {
	t.Helper()
	b, err := os.ReadFile("testdata/repositories.json")
	if err != nil {
		t.Fatal(err)
	}
	var tab repositoryTable
	if err := json.Unmarshal(b, &tab); err != nil {
		t.Fatal(err)
	}
	l, err := Compile(Entries{URLs: tab.URLs})
	if err != nil {
		t.Fatal(err)
	}
	return tab, NewSet(l, tab.GitHosts)
}

// The name check that the gateway and the launch warning call and the path check of the web give the
// same answer for each case.
func TestRepositoryTableNameAndPathAgree(t *testing.T) {
	tab, set := loadTable(t)
	for _, c := range tab.Cases {
		if got := set.RepositoryListed(c.Host, c.Repo); got != c.Listed {
			t.Errorf("%s %s: RepositoryListed = %v, want %v", c.Host, c.Repo, got, c.Listed)
		}
		if got := set.RepositoryInPath(c.Host, SplitPath("/"+c.Repo)); got != c.Listed {
			t.Errorf("%s %s: RepositoryInPath = %v, want %v", c.Host, c.Repo, got, c.Listed)
		}
		if got := set.RepositoryInPath(c.Host, SplitPath("/"+c.Repo+".git")); got != c.Listed {
			t.Errorf("%s %s.git: RepositoryInPath = %v, want %v", c.Host, c.Repo, got, c.Listed)
		}
		if got := set.RepositoryListed(c.Host, c.Repo+".git"); got != c.Listed {
			t.Errorf("%s %s.git: RepositoryListed = %v, want %v", c.Host, c.Repo, got, c.Listed)
		}
	}
}
