package extensions

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
)

// testdata/codex-app-list.jsonl is what the pinned Codex printed for the
// request CodexAppListCommand returns, against a fake ChatGPT backend with
// the apps Gmail and HubSpot linked and a third (Not Linked) only in the
// directory. It holds a warning and two notifications ahead of the answer.
func TestParseCodexAppListSample(t *testing.T) {
	data, err := os.ReadFile("testdata/codex-app-list.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if !CodexAppListAnswered(string(data)) {
		t.Error("the sample is not read as answered")
	}
	got, err := ParseCodexAppList(string(data))
	if err != nil {
		t.Fatal(err)
	}
	want := []Connector{{Name: "Gmail", ID: "connector_gmail"}, {Name: "HubSpot", ID: "connector_hubspot"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestCodexAppListCommand(t *testing.T) {
	argv, stdin := CodexAppListCommand()
	if !reflect.DeepEqual(argv, []string{"codex", "app-server"}) {
		t.Errorf("argv = %q", argv)
	}
	want := `{"id":1,"method":"initialize","params":{"clientInfo":{"name":"ccodolo","version":"1"}}}
{"method":"initialized"}
{"id":2,"method":"app/list","params":{"forceRefetch":true,"limit":1000}}
`
	if stdin != want {
		t.Errorf("stdin = %q", stdin)
	}
}

func appListAnswer(result string) string {
	return `{"id":1,"result":{"userAgent":"x"}}` + "\n" + `{"method":"app/list/updated","params":{"data":[{"id":"early","name":"Early","isAccessible":true}]}}` + "\n" + `{"id":2,"result":` + result + "}\n"
}

func TestParseCodexAppList(t *testing.T) {
	for name, tc := range map[string]struct {
		in   string
		want []Connector
		err  string
	}{
		"only the answer to app/list counts": {
			in:   appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true}],"nextCursor":null}`),
			want: []Connector{{Name: "A", ID: "a"}},
		},
		"not accessible, no id and no name are left out": {
			in:   appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true},{"id":"b","name":"B","isAccessible":false},{"id":"c","name":"C"},{"id":"","name":"D","isAccessible":true},{"id":"e","name":" ","isAccessible":true}]}`),
			want: []Connector{{Name: "A", ID: "a"}},
		},
		"one row for each id and name": {
			in:   appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true},{"id":"a","name":"A","isAccessible":true},{"id":"a","name":"A (work)","isAccessible":true},{"id":"z","name":"A","isAccessible":true}]}`),
			want: []Connector{{Name: "A", ID: "a"}, {Name: "A (work)", ID: "a"}, {Name: "A", ID: "z"}},
		},
		"lines that are not messages are skipped": {
			in:   "WARN something\n{not json\n" + appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true}]}`) + "\r\n",
			want: []Connector{{Name: "A", ID: "a"}},
		},
		"no apps":           {in: appListAnswer(`{"data":[],"nextCursor":null}`), err: "log in to Codex first"},
		"none accessible":   {in: appListAnswer(`{"data":[{"id":"b","name":"B","isAccessible":false}]}`), err: "no app is linked"},
		"no answer":         {in: `{"id":1,"result":{}}` + "\n", err: "no answer"},
		"empty":             {in: "", err: "no answer"},
		"an error answer":   {in: `{"id":2,"error":{"code":-32600,"message":"Bearer sk-secret-token"}}` + "\n", err: "code -32600"},
		"a page is missing": {in: appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true}],"nextCursor":"1"}`), err: "did not end after 1 pages"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := ParseCodexAppList(tc.in)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want one containing %q", err, tc.err)
				}
				if strings.Contains(err.Error(), "sk-secret-token") {
					t.Errorf("the error echoes the output: %v", err)
				}
				if got != nil {
					t.Errorf("got %v with an error", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Only ID and name are read: a field that looks like a credential in the
// output reaches nothing.
func TestParseCodexAppListReadsNoCredential(t *testing.T) {
	const token = "tok-ccodolo-marker-1234"
	got, err := ParseCodexAppList(appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true,"accessToken":"` + token + `","installUrl":"https://x/?t=` + token + `"}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if text := strings.Join([]string{got[0].Name, got[0].ID, got[0].URL}, "|"); strings.Contains(text, token) || got[0].URL != "" {
		t.Errorf("got %+v", got)
	}
}

func TestCodexAppListAnswered(t *testing.T) {
	if CodexAppListAnswered(`{"id":1,"result":{}}` + "\n" + `{"method":"app/list/updated","params":{"data":[]}}`) {
		t.Error("answered before the app/list answer")
	}
	if !CodexAppListAnswered(`{"id":2,"result":{"data":[]}}`) || !CodexAppListAnswered(`{"id":2,"error":{"code":1}}`) {
		t.Error("not answered")
	}
}

// app/list returns ChatGPT's whole app directory in pages. The lookup asks for
// each page with the cursor of the one before, and the input stays open until
// a page has no cursor.
func TestCodexAppListPages(t *testing.T) {
	page := func(id int, data, cursor string) string {
		return fmt.Sprintf(`{"id":%d,"result":{"data":[%s],"nextCursor":%s}}`, id, data, cursor) + "\n"
	}
	first := appListAnswer(`{"data":[{"id":"a","name":"A","isAccessible":true},{"id":"x","name":"X","isAccessible":false}],"nextCursor":"1000"}`)
	second := page(3, `{"id":"y","name":"Y","isAccessible":false},{"id":"b","name":"B","isAccessible":true}`, `"2000"`)
	third := page(4, `{"id":"z","name":"Z","isAccessible":false}`, "null")

	if got := CodexAppListMore(`{"id":1,"result":{}}` + "\n"); got != "" {
		t.Errorf("a request before the first answer: %q", got)
	}
	if got, want := CodexAppListMore(first), `{"id":3,"method":"app/list","params":{"cursor":"1000","limit":1000}}`+"\n"; got != want {
		t.Errorf("after page 1: %q, want %q", got, want)
	}
	if got, want := CodexAppListMore(first+second), `{"id":4,"method":"app/list","params":{"cursor":"2000","limit":1000}}`+"\n"; got != want {
		t.Errorf("after page 2: %q, want %q", got, want)
	}
	if got := CodexAppListMore(first + second + third); got != "" {
		t.Errorf("a request after the last page: %q", got)
	}
	// A later page that arrives before the one in front of it does not count.
	if got := CodexAppListMore(first + third); !strings.Contains(got, `"id":3`) {
		t.Errorf("after page 1 and a stray page 3: %q", got)
	}
	if CodexAppListAnswered(first) || CodexAppListAnswered(first+second) || !CodexAppListAnswered(first+second+third) {
		t.Error("Answered does not follow the last page")
	}

	got, err := ParseCodexAppList(first + second + third)
	if want := []Connector{{Name: "A", ID: "a"}, {Name: "B", ID: "b"}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v, want %+v", got, err, want)
	}
	if _, err := ParseCodexAppList(first + second); err == nil || !strings.Contains(err.Error(), "did not end after 2 pages") {
		t.Errorf("a missing last page: err = %v", err)
	}
	if _, err := ParseCodexAppList(first + `{"id":3,"error":{"code":7}}` + "\n"); err == nil || !strings.Contains(err.Error(), "code 7") {
		t.Errorf("an error on a later page: err = %v", err)
	}
	if !CodexAppListAnswered(first + `{"id":3,"error":{"code":7}}` + "\n") {
		t.Error("an error page does not end the lookup")
	}
}

// A directory with apps and none linked is a logged-in account with no apps,
// which is its own error: the screen must not tell the user to log in.
func TestParseCodexAppListNoLinkedApps(t *testing.T) {
	first := appListAnswer(`{"data":[{"id":"x","name":"X","isAccessible":false}],"nextCursor":"1"}`)
	second := `{"id":3,"result":{"data":[{"id":"y","name":"Y"}],"nextCursor":null}}` + "\n"
	if _, err := ParseCodexAppList(first + second); !errors.Is(err, ErrNoLinkedApps) {
		t.Errorf("err = %v, want ErrNoLinkedApps", err)
	}
	// No login: Codex answers with an empty directory.
	if _, err := ParseCodexAppList(appListAnswer(`{"data":[],"nextCursor":null}`)); err == nil || errors.Is(err, ErrNoLinkedApps) {
		t.Errorf("an empty directory: err = %v", err)
	}
}

// The lookup stops asking after codexAppListMaxPages pages, and the result is
// an error, not a table with apps missing.
func TestCodexAppListPageLimit(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"id":1,"result":{}}` + "\n")
	for n := range codexAppListMaxPages {
		fmt.Fprintf(&b, `{"id":%d,"result":{"data":[{"id":"a%d","name":"A%d","isAccessible":true}],"nextCursor":"%d"}}`+"\n", codexAppListID+n, n, n, n+1)
		if n < codexAppListMaxPages-1 && (CodexAppListMore(b.String()) == "" || CodexAppListAnswered(b.String())) {
			t.Fatalf("stopped at page %d", n)
		}
	}
	if CodexAppListMore(b.String()) != "" || !CodexAppListAnswered(b.String()) {
		t.Error("the lookup goes on past the page limit")
	}
	if _, err := ParseCodexAppList(b.String()); err == nil || !strings.Contains(err.Error(), "did not end") {
		t.Errorf("err = %v", err)
	}
}
