package extensions

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// decodeTOML parses a TOML document into a generic map.
func decodeTOML(data []byte) (map[string]any, error) {
	var doc map[string]any
	if _, err := toml.NewDecoder(bytes.NewReader(data)).Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil {
		doc = map[string]any{}
	}
	return doc, nil
}

// encodeTOML formats a document. Keys come out sorted and comments are lost.
func encodeTOML(doc map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	enc.Indent = ""
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// normalizeTOML round-trips v through TOML so a value built in Go compares
// equal to the same value read from a file.
func normalizeTOML(doc map[string]any) (map[string]any, error) {
	data, err := encodeTOML(doc)
	if err != nil {
		return nil, err
	}
	return decodeTOML(data)
}

// readTOMLObject reads path as a TOML document. A missing or blank file is an
// empty document; exists says whether the file is there. A parse error names
// the file and the line, and quotes nothing from it: a config file can hold
// a token someone pasted.
func readTOMLObject(path string) (doc map[string]any, exists bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]any{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	doc, err = decodeTOML(data)
	if err != nil {
		var pe toml.ParseError
		if errors.As(err, &pe) {
			return nil, true, fmt.Errorf("%s is not valid TOML (line %d)", path, pe.Position.Line)
		}
		return nil, true, fmt.Errorf("%s is not valid TOML", path)
	}
	return doc, true, nil
}

// editTOML is editJSON for a TOML file: it returns a FileChange when edit
// changes the parsed document, and nil when the file already holds what the
// config asks for. Keys edit leaves alone are written back as they were;
// comments and key order are not kept (the backup keeps them).
func editTOML(path string, edit func(doc map[string]any) (removed []string, err error)) (*FileChange, error) {
	doc, exists, err := readTOMLObject(path)
	if err != nil {
		return nil, err
	}
	before, err := normalizeTOML(doc)
	if err != nil {
		return nil, err
	}
	removed, err := edit(doc)
	if err != nil {
		return nil, err
	}
	after, err := normalizeTOML(doc)
	if err != nil {
		return nil, err
	}
	if reflect.DeepEqual(before, after) {
		return nil, nil
	}
	data, err := encodeTOML(doc)
	if err != nil {
		return nil, err
	}
	return &FileChange{Path: path, Data: data, Exists: exists, Removed: removed}, nil
}

// tomlString returns s as a TOML basic string. Quotes, backslashes and every
// control character are escaped, so a name read from a file in the
// repository cannot end the string and add keys of its own.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\t':
			b.WriteString(`\t`)
		case r == '\r':
			b.WriteString(`\r`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		case r == utf8.RuneError:
			b.WriteString(`\uFFFD`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
