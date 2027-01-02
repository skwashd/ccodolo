package gitwire

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const testPEM = "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEAAAAABG5vbmU+/=\nAAAA\n-----END OPENSSH PRIVATE KEY-----\n"

// EncodeLoad makes a document that LoadRequest reads back, key included.
func TestEncodeLoadRoundTrips(t *testing.T) {
	req := LoadRequest{
		Version: Version, Token: "0123456789abcdef0123456789abcdef", Sign: true, Email: "dave@example.com",
		Hosts: []Host{{Host: "github.com", Push: []string{"a/b"}, Fetch: []string{"c/d"}, Public: true}, {Host: "git.example.com", Port: 2222, HostKey: "ssh-ed25519 AAAA"}},
	}
	for name, signing := range map[string]string{"no signing key": "", "a signing key": testPEM + "x"} {
		t.Run(name, func(t *testing.T) {
			doc, err := EncodeLoad(req, []byte(testPEM), []byte(signing))
			if err != nil {
				t.Fatal(err)
			}
			var got LoadRequest
			if err := json.Unmarshal(doc, &got); err != nil {
				t.Fatalf("%v\n%s", err, doc)
			}
			want := req
			want.PrivateKey, want.SigningKey = testPEM, signing
			if !reflect.DeepEqual(got, want) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

// The wire struct and LoadRequest agree on every field name: a field added to
// one and not the other is caught here.
func TestEncodeLoadHasEveryField(t *testing.T) {
	doc, err := EncodeLoad(LoadRequest{Version: 1, Token: "t", Sign: true, Email: "e", Hosts: []Host{}}, []byte("k"), []byte("s"))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(doc, &fields); err != nil {
		t.Fatal(err)
	}
	full, _ := json.Marshal(LoadRequest{Version: 1, Token: "t", PrivateKey: "k", SigningKey: "s", Sign: true, Email: "e", Hosts: []Host{}})
	var want map[string]json.RawMessage
	_ = json.Unmarshal(full, &want)
	for k := range want {
		if _, ok := fields[k]; !ok {
			t.Errorf("EncodeLoad has no %q", k)
		}
	}
	for k := range fields {
		if _, ok := want[k]; !ok {
			t.Errorf("EncodeLoad has %q, which LoadRequest does not", k)
		}
	}
}

// A byte that JSON needs escaped, in a key, does not break the document.
func TestEncodeLoadKeepsTheDocumentValid(t *testing.T) {
	doc, err := EncodeLoad(LoadRequest{Version: 1}, []byte("a\"b\\c\x01d"), nil)
	if err != nil || !json.Valid(doc) {
		t.Fatalf("%v, valid %v: %s", err, json.Valid(doc), doc)
	}
	if bytes.Contains(doc, []byte(`\"`)) || strings.Contains(string(doc), "\x01") {
		t.Errorf("unescaped bytes in the document: %q", doc)
	}
}
