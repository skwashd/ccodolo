package extensions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
)

// decodeJSON parses one JSON value. Numbers stay json.Number, so a number
// that is written back keeps its exact text (no float rounding of a large
// integer).
func decodeJSON(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return v, nil
}

// encodeJSON formats a value the way a hand-edited config looks: indented by
// two spaces, with no HTML escaping, ending in a newline.
func encodeJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// normalize converts v to the types decodeJSON produces, so a value built in
// Go compares equal to the same value read from a file.
func normalize(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeJSON(data)
}

// readJSONObject reads path as one JSON object. A missing or blank file is an
// empty object; exists says whether the file is there. A parse error names
// the file, and quotes nothing from it.
func readJSONObject(path string) (obj map[string]any, exists bool, err error) {
	return readObject(path, false)
}

// readJSONCObject is readJSONObject for a file that may hold comments and
// trailing commas.
func readJSONCObject(path string) (obj map[string]any, exists bool, err error) {
	return readObject(path, true)
}

func readObject(path string, jsonc bool) (obj map[string]any, exists bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, true, nil
	}
	if jsonc {
		data = stripJSONC(data)
	}
	v, err := decodeJSON(data)
	if err != nil {
		var syn *json.SyntaxError
		if errors.As(err, &syn) {
			return nil, true, fmt.Errorf("%s is not valid JSON (near byte %d)", path, syn.Offset)
		}
		return nil, true, fmt.Errorf("%s is not valid JSON", path)
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, true, fmt.Errorf("%s must hold a JSON object", path)
	}
	return obj, true, nil
}

// editJSON reads the JSON object at path, lets edit change it, and returns a
// FileChange when the result differs from what was read. It compares parsed
// values, so a file the agent reformatted, or whose keys it reordered, is not
// a change. Every key edit leaves alone is written back as it was. edit
// returns the servers it removed, if any. A nil change means leave the file.
func editJSON(path string, edit func(doc map[string]any) (removed []string, err error)) (*FileChange, error) {
	return editObject(path, false, edit)
}

// editJSONC is editJSON for a file that may hold comments and trailing
// commas. They are lost when the file is rewritten; the backup keeps them.
func editJSONC(path string, edit func(doc map[string]any) (removed []string, err error)) (*FileChange, error) {
	return editObject(path, true, edit)
}

func editObject(path string, jsonc bool, edit func(doc map[string]any) (removed []string, err error)) (*FileChange, error) {
	doc, exists, err := readObject(path, jsonc)
	if err != nil {
		return nil, err
	}
	before, err := normalize(doc)
	if err != nil {
		return nil, err
	}
	removed, err := edit(doc)
	if err != nil {
		return nil, err
	}
	if reflect.DeepEqual(before, doc) {
		return nil, nil
	}
	data, err := encodeJSON(doc)
	if err != nil {
		return nil, err
	}
	return &FileChange{Path: path, Data: data, Exists: exists, Removed: removed}, nil
}

// setKey puts the normalized v at doc[key].
func setKey(doc map[string]any, key string, v any) error {
	n, err := normalize(v)
	if err != nil {
		return err
	}
	doc[key] = n
	return nil
}

// objectKeys returns the sorted keys of v when it is a JSON object.
func objectKeys(v any) []string {
	m, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	return slices.Sorted(maps.Keys(m))
}

// removedKeys returns the keys of old that a replacement object lacks.
func removedKeys(old any, replacement map[string]any) []string {
	var out []string
	for _, k := range objectKeys(old) {
		if _, ok := replacement[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// readOptionalObject is readJSONObject for a file that is only read: a
// missing file is an empty object.
func readOptionalObject(path string) (map[string]any, error) {
	obj, _, err := readJSONObject(path)
	return obj, err
}

// readOptionalJSONC is readOptionalObject for a file that may hold comments.
func readOptionalJSONC(path string) (map[string]any, error) {
	obj, _, err := readJSONCObject(path)
	return obj, err
}
