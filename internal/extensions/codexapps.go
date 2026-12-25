package extensions

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/skwashd/ccodolo/internal/agent"
)

// codexDefaultApp is the key of the setting that applies to every app with
// no entry of its own.
const codexDefaultApp = "_default"

// codexAppList is what a list of connector names comes to for Codex.
type codexAppList struct {
	// args is the -c override, empty when no listed name resolved: the apps
	// are then off with --disable apps.
	args    []string
	notices []string
}

// planCodexApps looks the listed names up in the project's saved table for
// codex, where each entry has the ID of an app.
//
// What it passes is one -c override with an inline table: _default off, each
// resolved app on, and each app the repository's .codex/config.toml or the
// project's own names and that is not resolved off. It is an argument and not a line in
// config.toml, because a trusted repository's config layers over the
// project's and could turn _default or an app back on. With -c, the
// repository can only turn on an app that the override does not name, which
// is why it names every app the repository does. An app ID comes from a file
// ccodolo wrote from the account and from a file in the repository, so each
// key is quoted as TOML. A dotted key path (-c apps."a.b".enabled=true)
// cannot carry such a name: Codex reads it as another path.
func planCodexApps(in *input, repo map[string]any) (codexAppList, error) {
	var out codexAppList
	table, err := ReadConnectors(in.projectPath, agent.Codex)
	if err != nil {
		return out, err
	}
	// A row with no ID, or with the key of the default setting as its ID,
	// cannot be addressed: it is as good as absent. The first of two rows
	// with one name wins.
	usable := make([]Connector, 0, len(table))
	for _, c := range table {
		if c.ID != "" && c.ID != codexDefaultApp {
			usable = append(usable, c)
		}
	}
	names := in.cfg.AccountConnectors.Names
	var resolved []Connector
	var ids []string
	for _, n := range names {
		i := slices.IndexFunc(usable, func(c Connector) bool { return c.Name == n })
		if i < 0 {
			out.notices = append(out.notices, fmt.Sprintf("account connector %q is not in the saved list for codex and stays off. Log in to the agent, then run `ccodolo --project %s --reconfigure`, which reads the list again", n, filepath.Base(in.projectPath)))
			continue
		}
		if !slices.ContainsFunc(resolved, func(c Connector) bool { return c.Name == n }) {
			resolved = append(resolved, usable[i])
			if !slices.Contains(ids, usable[i].ID) {
				ids = append(ids, usable[i].ID)
			}
		}
	}
	if len(ids) == 0 {
		return out, nil
	}

	// Codex has one setting for an app, not for each account that is linked
	// to it. Two rows with one ID are one app, so enabling the listed one
	// enables the other.
	listed := func(c Connector) bool { return slices.Contains(names, c.Name) }
	noted := make(map[string]bool)
	for _, c := range usable {
		if noted[c.ID] || !slices.Contains(ids, c.ID) {
			continue
		}
		var others []string
		for _, o := range usable {
			if o.ID == c.ID && o.Name != c.Name && !slices.Contains(others, o.Name) {
				others = append(others, o.Name)
			}
		}
		if len(others) == 0 {
			continue
		}
		noted[c.ID] = true
		all := append([]string{c.Name}, others...)
		if slices.ContainsFunc(usable, func(o Connector) bool { return o.ID == c.ID && !listed(o) }) {
			out.notices = append(out.notices, fmt.Sprintf("account connectors %s are one app for codex, which cannot tell the accounts of one app apart. Listing one of them loads all of them", quoteJoin(all)))
		} else {
			out.notices = append(out.notices, fmt.Sprintf("account connectors %s are one app for codex, which cannot tell the accounts of one app apart. Listing them loads the app once", quoteJoin(all)))
		}
	}

	parts := []string{codexDefaultApp + "={enabled=false}"}
	for _, id := range ids {
		parts = append(parts, tomlString(id)+"={enabled=true}")
	}
	// The project's own config.toml may also name an app, from a session
	// before the list was set. It is turned off the same way.
	own, _, err := readTOMLObject(filepath.Join(in.projectPath, ".codex", "config.toml"))
	if err != nil {
		return out, err
	}
	off := slices.Clone(ids)
	for _, id := range append(objectKeys(repo["apps"]), objectKeys(own["apps"])...) {
		if id != codexDefaultApp && !slices.Contains(off, id) {
			off = append(off, id)
			parts = append(parts, tomlString(id)+"={enabled=false}")
		}
	}
	out.args = []string{"-c", "apps={" + strings.Join(parts, ",") + "}"}
	return out, nil
}

func quoteJoin(names []string) string {
	q := make([]string, len(names))
	for i, n := range names {
		q[i] = fmt.Sprintf("%q", n)
	}
	return strings.Join(q, ", ")
}
