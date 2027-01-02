package scripts

import (
	"regexp"
	"sort"
	"strings"
	"testing"
)

// .github/workflows/validate.yml runs "scripts/verify.sh container" with
// --allow-not-run=<names>, which makes every other NOT RUN a FAIL. A not_run in
// the container mode that can never run on the CI runner has to be in that
// list, or CI fails. This test finds each such name in the script, reachable
// from mode_container, and checks it is in the list, or is one that is
// expected to run on the runner and says why.

// ciExpected are the names (with $variables as the script writes them) that
// the CI runner is expected to run, because the condition around each is an
// environment that a GitHub runner has. If one of these starts to NOT RUN in
// CI, the workflow fails, which is the point.
var ciExpected = map[string]string{
	"container":                        "Docker is installed and its daemon runs on the runner, which the mode needs to start at all",
	"container/network session":        "the runner's Docker server is newer than the one that [network] stops on",
	"container/network session: $name": "the targets answer from the runner, which has the internet",
	"container/network session: tcp entries, ports and the holder":                               "the runner has an address that hostname -I prints",
	"container/network session: a published port does not work from another address of the host": "a port published on loopback answers on the runner",
	"container/network session: everything with [git] on as well":                                "the runner has ssh-keygen and builds gitsession",
	"container/network session: a socket mount is refused":                                       "the runner's Docker context has a unix socket",
	"container/proxy: the agent cannot reach port $p":                                            "each port listens in the proxy",
}

// dynamicValues are the values of the variables that a name can hold, for a
// name that is not in ciExpected and so has to be listed in full. A variable
// that is not here stops the test, so a new one is thought about.
func dynamicValues(probes []string) map[string][]string {
	return map[string][]string{
		"what": probes,
		"r":    {"OrbStack", "Docker Desktop", "Colima", "Windows with Docker Desktop"},
	}
}

// functionBodies returns the code of each top level function, by name.
func functionBodies(code string) map[string]string {
	defs := regexp.MustCompile(`(?m)^([A-Za-z_][A-Za-z_0-9]*)\(\) \{$`).FindAllStringSubmatchIndex(code, -1)
	bodies := map[string]string{}
	for _, d := range defs {
		end := strings.Index(code[d[1]:], "\n}\n")
		if end < 0 {
			end = len(code) - d[1]
		}
		bodies[code[d[2]:d[3]]] = code[d[1] : d[1]+end]
	}
	return bodies
}

// reachable returns the functions that start can call, itself included.
func reachable(bodies map[string]string, start string) map[string]bool {
	seen := map[string]bool{start: true}
	queue := []string{start}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for other := range bodies {
			if !seen[other] && regexp.MustCompile(`\b`+regexp.QuoteMeta(other)+`\b`).MatchString(bodies[name]) {
				seen[other] = true
				queue = append(queue, other)
			}
		}
	}
	return seen
}

// literalArgs returns the original text of the double quoted first argument of
// each call of word in body, which is a slice of the scanned code, for a call
// that has one.
func literalArgs(sc scanned, body, word string) []string {
	var out []string
	// body is a slice of sc.code, so find it to get source offsets.
	base := strings.Index(sc.code, body)
	for _, m := range regexp.MustCompile(`\b`+word+`[ \t]+"`).FindAllStringIndex(body, -1) {
		open := base + m[1] - 1
		closeAt := strings.IndexByte(sc.code[open+1:], '"')
		if closeAt < 0 {
			continue
		}
		out = append(out, sc.src[open+1:open+1+closeAt])
	}
	return out
}

func TestNotRunNamesThatCannotRunInCIAreListed(t *testing.T) {
	sc := scanShell(readFile(t, "verify.sh"))
	bodies := functionBodies(sc.code)
	if bodies["mode_container"] == "" {
		t.Fatal("found no mode_container")
	}
	var names, probes []string
	for fn := range reachable(bodies, "mode_container") {
		for _, n := range literalArgs(sc, bodies[fn], "not_run") {
			if n == "container" || strings.HasPrefix(n, "container/") {
				names = append(names, n)
			}
		}
		probes = append(probes, literalArgs(sc, bodies[fn], "net_probes")...)
	}
	if len(names) == 0 {
		t.Fatal("found no not_run in the container mode")
	}
	sort.Strings(names)

	wf := regexp.MustCompile(`(?s)verify\.sh container\s+"--allow-not-run=([^"]*)"`).FindStringSubmatch(readFile(t, "../.github/workflows/validate.yml"))
	if wf == nil {
		t.Fatal("found no --allow-not-run list for the container mode in validate.yml")
	}
	listed := map[string]bool{}
	for _, n := range strings.Split(wf[1], ",") {
		listed[n] = true
	}

	vars := dynamicValues(probes)
	seen := map[string]bool{}
	for _, tmpl := range names {
		if seen[tmpl] {
			continue
		}
		seen[tmpl] = true
		if _, ok := ciExpected[tmpl]; ok {
			continue
		}
		expanded := []string{tmpl}
		for _, m := range regexp.MustCompile(`\$\{?([a-z]+)\}?`).FindAllStringSubmatch(tmpl, -1) {
			values, ok := vars[m[1]]
			if !ok {
				t.Errorf("%q has a variable $%s that this test does not know: add its values to dynamicValues, or the name to ciExpected", tmpl, m[1])
				expanded = nil
				break
			}
			var next []string
			for _, e := range expanded {
				for _, v := range values {
					next = append(next, strings.NewReplacer("${"+m[1]+"}", v, "$"+m[1], v).Replace(e))
				}
			}
			expanded = next
		}
		for _, n := range expanded {
			switch {
			case strings.Contains(n, ","):
				t.Errorf("%q has a comma, so it cannot be in the comma separated list in validate.yml: rename it, or make the check run on the runner", n)
			case !listed[n]:
				t.Errorf("%q can never run on the CI runner and is not in --allow-not-run in validate.yml: add it, or add its template to ciExpected with the reason", n)
			}
		}
	}
	// A name in ciExpected that the script no longer has is stale.
	for tmpl := range ciExpected {
		if !seen[tmpl] {
			t.Errorf("ciExpected has %q, which the container mode no longer has", tmpl)
		}
	}
}
