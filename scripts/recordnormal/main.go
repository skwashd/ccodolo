// Command recordnormal makes the "normal set" of the leak set: requests that a
// session of ordinary work sends to hosts that no rule names, which the budget
// must let through.
//
//	go run ./scripts/recordnormal -out internal/netpolicy/testdata/leak/normal_standin.json
//
// It is a STAND IN. No agent session was recorded. It makes real requests with
// real tools, curl for public documentation pages and git for a public
// repository, on the machine it runs on, and writes what those tools sent:
// the method, the path and query, the header names, the values of a short list
// of headers that carry nothing private (the client's name, what it accepts),
// and the size of every other value, which becomes that many "x". Nothing is
// kept of the answers. A real recording of an agent session replaces this by a
// file in the same format, with the same expectation, dropped into the same
// directory: see the top of internal/netpolicy/leak_test.go.
//
// curl's --trace-ascii and git's GIT_TRACE_CURL show the request line and the
// headers that were sent. Both are public tools, and what they print for a public
// page holds nothing of the machine or of the person who ran them. The output is
// read for that anyway before it is committed.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type request struct {
	Method   string              `json:"method,omitempty"`
	URL      string              `json:"url"`
	Host     string              `json:"host"`
	SNI      string              `json:"sni"`
	Headers  map[string][]string `json:"headers,omitempty"`
	BodySize int                 `json:"body_size,omitempty"`
}

type step struct {
	Request request `json:"request"`
	Allow   bool    `json:"allow"`
	Code    string  `json:"code"`
}

type testCase struct {
	Name   string `json:"name"`
	Why    string `json:"why"`
	Policy string `json:"policy"`
	Steps  []step `json:"steps"`
}

type file struct {
	Cases []testCase `json:"cases"`
}

// keep are the headers whose values are written as they were. Each is the name or
// the type of a public client, and nothing in it is the user's. Any other value
// is replaced by "x" for each byte.
var keep = map[string]bool{
	"user-agent": true, "accept": true, "accept-encoding": true, "accept-language": true,
	"pragma": true, "cache-control": true, "git-protocol": true, "content-type": true,
	"connection": true, "upgrade-insecure-requests": true,
}

var requestLine = regexp.MustCompile(`^([A-Z]+) (\S+) HTTP/\d(?:\.\d)?$`)

// parse reads the requests out of a trace. curl's --trace-ascii prints a block
// "=> Send header, N bytes" and then the lines of it, each after "0000: ". git's
// GIT_TRACE_CURL prints each line as "=> Send header: <line>".
func parse(trace string) []request {
	var out []request
	var cur *request
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
			cur = nil
		}
	}
	line := func(s string) {
		s = strings.TrimRight(s, "\r")
		if m := requestLine.FindStringSubmatch(s); m != nil {
			flush()
			cur = &request{Method: m[1], URL: m[2], Headers: map[string][]string{}}
			if cur.Method == "GET" {
				cur.Method = ""
			}
			return
		}
		if cur == nil || s == "" {
			return
		}
		name, value, ok := strings.Cut(s, ": ")
		if !ok {
			return
		}
		lower := strings.ToLower(name)
		if lower == "content-length" {
			cur.BodySize, _ = strconv.Atoi(value)
			return
		}
		if lower == "host" {
			cur.Host = value
			cur.SNI = strings.Split(value, ":")[0]
			return
		}
		if !keep[lower] {
			value = strings.Repeat("x", len(value))
		}
		cur.Headers[name] = append(cur.Headers[name], value)
	}
	inBlock := false
	sc := bufio.NewScanner(strings.NewReader(trace))
	sc.Buffer(make([]byte, 0, 1<<20), 1<<20)
	hex := regexp.MustCompile(`^[0-9a-f]{4}: (.*)$`)
	for sc.Scan() {
		s := sc.Text()
		switch {
		case strings.Contains(s, "=> Send header: "):
			_, rest, _ := strings.Cut(s, "=> Send header: ")
			line(rest)
		case strings.Contains(s, "=> Send header, "):
			inBlock = true
		case inBlock && hex.MatchString(s):
			line(hex.FindStringSubmatch(s)[1])
		default:
			inBlock = false
			if !strings.HasPrefix(s, "0") {
				if strings.HasPrefix(s, "=>") || strings.HasPrefix(s, "<=") || strings.HasPrefix(s, "==") {
					flush()
				}
			}
		}
	}
	flush()
	return out
}

func run(env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Env = append(os.Environ(), env...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return out.String() + "\n" + errb.String(), err
}

func main() {
	outPath := flag.String("out", "", "the file to write")
	flag.Parse()
	if *outPath == "" {
		fmt.Fprintln(os.Stderr, "usage: recordnormal -out file")
		os.Exit(2)
	}
	sessions := []struct {
		name  string
		pages []string
	}{
		{"reading the documentation of a language and its library", []string{
			"https://go.dev/doc/", "https://go.dev/doc/effective_go", "https://go.dev/ref/spec",
			"https://pkg.go.dev/net/http", "https://pkg.go.dev/encoding/json",
			"https://docs.python.org/3/tutorial/index.html", "https://docs.python.org/3/library/json.html",
			"https://docs.python.org/3/library/http.client.html",
		}},
		{"reading the standards behind a ticket", []string{
			"https://developer.mozilla.org/en-US/docs/Web/HTTP/Headers", "https://developer.mozilla.org/en-US/docs/Web/HTTP/Methods",
			"https://developer.mozilla.org/en-US/docs/Web/HTTP/Status", "https://en.wikipedia.org/wiki/HTTP",
			"https://www.rfc-editor.org/rfc/rfc9110.html", "https://www.rfc-editor.org/rfc/rfc9111.html",
		}},
	}
	var f file
	for _, s := range sessions {
		tc := testCase{
			Name:   "normal: " + s.name + " (a stand in made with curl)",
			Policy: "open",
			Why:    "STAND IN, not a recorded agent session: requests made with curl to public pages on " + time.Now().UTC().Format("2006-01-02") + ", by scripts/recordnormal. Method, path and query, header names, a few harmless values, no answers. A recorded session of an agent replaces it",
		}
		for _, page := range s.pages {
			trace, err := run(nil, "curl", "-sS", "-L", "--max-time", "40", "--trace-ascii", "-", "-o", "/dev/null", page)
			if err != nil {
				fmt.Fprintf(os.Stderr, "recordnormal: curl %s: %v\n", page, err)
				os.Exit(1)
			}
			for _, r := range parse(trace) {
				tc.Steps = append(tc.Steps, step{Request: r, Allow: true, Code: "unknown_allowed"})
			}
		}
		f.Cases = append(f.Cases, tc)
	}
	// The requests of git to a public repository: the refs, and nothing else.
	tc := testCase{
		Name:   "normal: listing and fetching a public repository (a stand in made with git)",
		Policy: "open",
		Why:    "STAND IN, not a recorded agent session: git ls-remote and a shallow fetch of a public repository, made by scripts/recordnormal. Headers other than the client's name and what it accepts are sizes, written as x",
	}
	dir, err := os.MkdirTemp("", "recordnormal")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	env := []string{"GIT_TRACE_CURL=1", "GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null"}
	repo := "https://github.com/octocat/Hello-World.git"
	for _, args := range [][]string{
		{"ls-remote", repo},
		{"clone", "--depth", "1", "--quiet", repo, dir + "/c"},
	} {
		trace, err := run(env, "git", args...)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recordnormal: git %s: %v\n%s\n", args[0], err, trace)
			os.Exit(1)
		}
		for _, r := range parse(trace) {
			if u, err := url.Parse(r.URL); err == nil && u.Path != "" {
				tc.Steps = append(tc.Steps, step{Request: r, Allow: true, Code: "unknown_allowed"})
			}
		}
	}
	f.Cases = append(f.Cases, tc)
	for _, c := range f.Cases {
		if len(c.Steps) == 0 {
			fmt.Fprintf(os.Stderr, "recordnormal: nothing was recorded for %q\n", c.Name)
			os.Exit(1)
		}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(*outPath, append(b, '\n'), 0o644); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, c := range f.Cases {
		fmt.Printf("%s: %d requests\n", c.Name, len(c.Steps))
	}
}
