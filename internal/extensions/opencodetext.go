package extensions

import (
	"fmt"
	"os"
	"regexp"
	"strings"
)

// OpenCode 1.19.6 substitutes in the raw text of a config file before it
// parses it: every {env:NAME} (the name is anything but "}", quotes and
// newlines included) becomes the variable's value or "", then every
// {file:PATH} becomes the file's content, JSON-escaped. ccodolo parses the
// text as written, so a file could show ccodolo one structure and OpenCode
// another: a key "m{env:NOPE}cp" is "mcp" to OpenCode. The rules below
// refuse any file where the two readings can differ.
var (
	opencodeEnvRef  = regexp.MustCompile(`\{env:([^}]+)\}`)
	opencodeFileRef = regexp.MustCompile(`\{file:([^}]+)\}`)
	opencodeVarName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// checkOpenCodeText applies the text rules to a file's raw bytes:
//  1. no comment holds a reference: the text a reference becomes can end the
//     comment (a file that holds "*/"), and OpenCode skips {file:...} only on
//     a line that starts with //, but not {env:...};
//  2. every {env:...} holds a plain variable name;
//  3. after those are removed, no {file:...} holds a double quote, a
//     backslash or a line break, so it cannot reach outside its string.
//
// The messages name the file and the rule, and quote nothing from it.
func checkOpenCodeText(path string, data []byte) error {
	if _, comments, err := stripJSONC(data); err == nil {
		for _, c := range comments {
			if hasOpenCodeRef(string(c)) {
				return fmt.Errorf("%s has an {env:...} or {file:...} reference inside a comment. OpenCode substitutes in the raw text of the file before it parses it, and what a reference becomes can end the comment, so ccodolo cannot tell what the file defines. Remove the reference from the comment", path)
			}
		}
	}
	text := string(data)
	for _, m := range opencodeEnvRef.FindAllStringSubmatch(text, -1) {
		if !opencodeVarName.MatchString(m[1]) {
			return fmt.Errorf("%s has an {env:...} reference that is not a plain variable name. OpenCode substitutes in the raw text of the file before it parses it, so ccodolo cannot tell what the file defines. Remove the reference or use a plain name", path)
		}
	}
	text = opencodeEnvRef.ReplaceAllString(text, "")
	for _, m := range opencodeFileRef.FindAllStringSubmatch(text, -1) {
		if strings.ContainsAny(m[1], "\"\\\n\r") {
			return fmt.Errorf("%s has a {file:...} reference with a quote, a backslash or a line break in its path. OpenCode substitutes in the raw text of the file before it parses it, so ccodolo cannot tell what the file defines", path)
		}
	}
	return nil
}

// hasOpenCodeRef reports whether s holds the start of a substitution.
func hasOpenCodeRef(s string) bool {
	return strings.Contains(s, "{env:") || strings.Contains(s, "{file:")
}

// checkOpenCodeKeys applies the third rule to a parsed file: no object key at
// any depth holds a reference. A key is a name ccodolo may have to disable
// or compare, and a reference in it changes that name.
func checkOpenCodeKeys(path string, v any) error {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			if hasOpenCodeRef(k) {
				return fmt.Errorf("%s has an object key with an {env:...} or {file:...} reference, so ccodolo cannot tell its name. OpenCode substitutes in the raw text of the file. Remove the reference from the key", path)
			}
			if err := checkOpenCodeKeys(path, e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range t {
			if err := checkOpenCodeKeys(path, e); err != nil {
				return err
			}
		}
	}
	return nil
}

// readOpenCodeFile reads one OpenCode config file (JSONC) and applies the
// three rules. A missing file is an empty document.
func readOpenCodeFile(path string) (doc map[string]any, exists bool, err error) {
	data, err := os.ReadFile(path)
	if err == nil {
		if err := checkOpenCodeText(path, data); err != nil {
			return nil, true, err
		}
	}
	doc, exists, err = readJSONCObject(path)
	if err != nil {
		return nil, exists, err
	}
	return doc, exists, checkOpenCodeKeys(path, doc)
}

// checkOpenCodePlugins errors when a plugin entry holds a reference: its
// name cannot be known, so the plugins rule cannot be applied.
func checkOpenCodePlugins(path string, doc map[string]any) error {
	list, _ := doc["plugin"].([]any)
	for _, e := range list {
		if t, ok := e.([]any); ok && len(t) > 0 {
			e = t[0]
		}
		if s, ok := e.(string); ok {
			if hasOpenCodeRef(s) {
				return fmt.Errorf("%s has a plugin entry with an {env:...} or {file:...} reference, so ccodolo cannot tell which plugin it is. Write the plugin's name out", path)
			}
			if err := checkNameChars(path, s); err != nil {
				return err
			}
		}
	}
	return nil
}
