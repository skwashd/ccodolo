package extensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Where the table of a Codex project comes from. Codex's own cache of the
// account's apps (.codex/cache/codex_apps_tools/*.json) is written only when
// apps are on, and ccodolo starts Codex with apps off, so it may never exist.
// The app server answers an app/list request without a model call, with the
// apps off or on in the project's config alone, so the lookup asks it.
//
// app/list returns ChatGPT's whole app directory, not the account's apps: an
// app the account has linked has isAccessible set. The directory is longer
// than one page (a real account's first page of 1000 came with a cursor), so
// the lookup asks for page after page until one has no cursor. Only the first
// request sets forceRefetch: the others read the list that request fetched.
// Checked against the pinned Codex with a fake backend of 2500 apps.
//
// The lookup runs `codex app-server` in the container (the caller does that),
// writes the input CodexAppListCommand returns, writes each request
// CodexAppListMore returns, and keeps the input open until
// CodexAppListAnswered reports the last page: the server ends when it reads
// end of file, before it has answered. ParseCodexAppList then reads the
// output.

const (
	codexAppListInitID = 1
	// codexAppListID is the ID of the request for the first page. Page n,
	// counted from 0, has ID codexAppListID+n.
	codexAppListID = 2
	// codexAppListLimit is the page size asked for.
	codexAppListLimit = 1000
	// codexAppListMaxPages stops a lookup whose answers never end. A
	// directory longer than this many pages is an error, not a table with
	// apps missing.
	codexAppListMaxPages = 50
)

// ErrNoLinkedApps is the error of a lookup that read the app directory and
// found no app the account has linked. Codex is logged in then: without a
// login the directory is empty.
var ErrNoLinkedApps = errors.New("no app is linked to this ChatGPT account. Link one in ChatGPT, then read the list again")

func codexAppListLine(m map[string]any) string {
	line, err := json.Marshal(m)
	if err != nil {
		panic(err) // a literal of strings and numbers, or a cursor string
	}
	return string(line) + "\n"
}

// CodexAppListCommand returns the command of the lookup, to run in the
// container where Codex is installed and logged in, and the text for its
// standard input: the request for the first page. See the notes above on
// the pages after it and on keeping the input open.
func CodexAppListCommand() (argv []string, stdin string) {
	stdin = codexAppListLine(map[string]any{"id": codexAppListInitID, "method": "initialize", "params": map[string]any{"clientInfo": map[string]any{"name": "ccodolo", "version": "1"}}}) +
		codexAppListLine(map[string]any{"method": "initialized"}) +
		codexAppListLine(map[string]any{"id": codexAppListID, "method": "app/list", "params": map[string]any{"limit": codexAppListLimit, "forceRefetch": true}})
	return []string{"codex", "app-server"}, stdin
}

type codexAppListMessage struct {
	ID     json.RawMessage `json:"id"`
	Result *struct {
		Data []struct {
			ID           string `json:"id"`
			Name         string `json:"name"`
			IsAccessible bool   `json:"isAccessible"`
		} `json:"data"`
		NextCursor *string `json:"nextCursor"`
	} `json:"result"`
	Error *struct {
		Code int `json:"code"`
	} `json:"error"`
}

// codexAppListPages returns the answers to the app/list requests, in page
// order, up to the first page that has no answer yet. Lines that are not such
// an answer (warnings, notifications, anything that is not JSON) are skipped.
func codexAppListPages(output string) []*codexAppListMessage {
	byPage := make(map[int]*codexAppListMessage)
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var m codexAppListMessage
		if err := json.Unmarshal([]byte(line), &m); err != nil || (m.Result == nil && m.Error == nil) {
			continue
		}
		id, err := strconv.Atoi(string(bytes.TrimSpace(m.ID)))
		if err != nil || id < codexAppListID {
			continue
		}
		if _, seen := byPage[id-codexAppListID]; !seen {
			byPage[id-codexAppListID] = &m
		}
	}
	var pages []*codexAppListMessage
	for n := 0; byPage[n] != nil; n++ {
		pages = append(pages, byPage[n])
	}
	return pages
}

// codexAppListCursor returns the cursor of the page after the last one in
// pages, or "" when that page is the end, an error, or not there.
func codexAppListCursor(pages []*codexAppListMessage) string {
	if len(pages) == 0 {
		return ""
	}
	last := pages[len(pages)-1]
	if last.Result == nil || last.Result.NextCursor == nil {
		return ""
	}
	return *last.Result.NextCursor
}

// CodexAppListMore returns the request for the next page, given the output so
// far, or "" when there is none to ask for: no page has been answered yet,
// the last one is the end or an error, or the page limit is reached.
func CodexAppListMore(output string) string {
	pages := codexAppListPages(output)
	cursor := codexAppListCursor(pages)
	if cursor == "" || len(pages) >= codexAppListMaxPages {
		return ""
	}
	return codexAppListLine(map[string]any{"id": codexAppListID + len(pages), "method": "app/list", "params": map[string]any{"limit": codexAppListLimit, "cursor": cursor}})
}

// CodexAppListAnswered reports whether the output so far holds every page the
// lookup reads: the point where it can close the input.
func CodexAppListAnswered(output string) bool {
	pages := codexAppListPages(output)
	return len(pages) > 0 && (codexAppListCursor(pages) == "" || len(pages) >= codexAppListMaxPages)
}

// ParseCodexAppList reads the output of the lookup and returns the apps the
// account can use: ID and name, in the order given, an app once for each ID
// and name. An app the directory lists but the account has not linked
// (isAccessible is false) is left out. Finding none is an error, as is an
// error answer or a directory that did not end within the page limit:
// unreadable output or no login must never read as an empty account, and the
// saved table is left as it was. A directory with apps and none of them
// linked is ErrNoLinkedApps. Nothing but IDs and names is read from the
// output, so no token can reach the table or an error.
func ParseCodexAppList(output string) ([]Connector, error) {
	pages := codexAppListPages(output)
	if len(pages) == 0 {
		return nil, errors.New("`codex app-server` gave no answer to app/list: check that Codex is installed and logged in (the saved list is left as it was)")
	}
	var out []Connector
	seen := make(map[Connector]bool)
	listed := 0
	for _, m := range pages {
		if m.Error != nil {
			return nil, fmt.Errorf("`codex app-server` answered app/list with an error (code %d): log in to Codex first (the saved list is left as it was)", m.Error.Code)
		}
		listed += len(m.Result.Data)
		for _, a := range m.Result.Data {
			c := Connector{Name: strings.TrimSpace(a.Name), ID: a.ID}
			if !a.IsAccessible || c.ID == "" || c.Name == "" || seen[c] {
				continue
			}
			seen[c] = true
			out = append(out, c)
		}
	}
	switch {
	case codexAppListCursor(pages) != "":
		return nil, fmt.Errorf("the app directory did not end after %d pages of %d apps, which is more than the lookup reads (the saved list is left as it was)", len(pages), codexAppListLimit)
	case len(out) == 0 && listed > 0:
		return nil, ErrNoLinkedApps
	case len(out) == 0:
		return nil, errors.New("`codex app-server` listed no apps: log in to Codex first (the saved list is left as it was)")
	}
	return out, nil
}
