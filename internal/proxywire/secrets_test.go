package proxywire

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/netpolicy"
)

func credPolicy(t *testing.T) *netpolicy.Policy {
	t.Helper()
	return policy(t, netpolicy.Input{
		Unknown: "deny", Allow: []string{"github.com", "api.github.com"},
		Credentials: map[string][]string{"GH_TOKEN": {"github.com", "api.github.com"}},
	})
}

func TestEncodeLoadSecretsRoundTripsAndIsEncodeLoadWithNone(t *testing.T) {
	req := LoadRequest{Project: "p", Policy: json.RawMessage(`{}`), InsideIP: "10.0.0.2", CACert: "CERT"}
	key := []byte("KEY")
	plain, err := EncodeLoad(req, key)
	if err != nil {
		t.Fatal(err)
	}
	same, err := EncodeLoadSecrets(req, key, nil)
	if err != nil || !bytes.Equal(plain, same) {
		t.Errorf("with no secrets the document changed: %v", err)
	}
	if bytes.Contains(plain, []byte("secrets")) {
		t.Error("a document with no secrets has a secrets key")
	}

	vals := []SecretValue{
		{Name: "GH_TOKEN", Credential: true, Value: []byte("real \"value\"\n\x00\xff"), Placeholder: []byte("PLACEHOLDER-xyz")},
		{Name: "NPM_TOKEN", Value: []byte("another-real-value")},
	}
	doc, err := EncodeLoadSecrets(req, key, vals)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(doc, []byte("another-real-value")) || bytes.Contains(doc, []byte("PLACEHOLDER-xyz")) {
		t.Error("the document has a value in plain text, so it is not base64 on the wire")
	}
	var got LoadRequest
	dec := json.NewDecoder(bytes.NewReader(doc))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if len(got.Secrets) != 2 || !got.Secrets[0].Credential || got.Secrets[1].Credential ||
		!bytes.Equal(got.Secrets[0].Value, vals[0].Value) || !bytes.Equal(got.Secrets[0].Placeholder, vals[0].Placeholder) ||
		!bytes.Equal(got.Secrets[1].Value, vals[1].Value) || len(got.Secrets[1].Placeholder) != 0 {
		t.Errorf("secrets = %+v", got.Secrets)
	}
	Clear(vals)
	if vals[0].Value[0] != 0 || vals[1].Value[0] != 0 {
		t.Error("Clear did not clear")
	}
}

func TestCheckSecrets(t *testing.T) {
	pol := credPolicy(t)
	ok := []SecretValue{{Name: "GH_TOKEN", Credential: true, Value: []byte("realvalue1"), Placeholder: []byte("placeholder1")}, {Name: "X", Value: []byte("passedvalue")}}
	if err := CheckSecrets(pol, ok); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string][]SecretValue{
		"missing":        {{Name: "X", Value: []byte("passedvalue")}},
		"extra":          append(append([]SecretValue{}, ok...), SecretValue{Name: "Y", Credential: true, Value: []byte("realvalue2"), Placeholder: []byte("placeholder2")}),
		"twice":          append(append([]SecretValue{}, ok...), ok[1]),
		"no placeholder": {{Name: "GH_TOKEN", Credential: true, Value: []byte("realvalue1")}},
		"not credential": {{Name: "GH_TOKEN", Value: []byte("realvalue1")}},
		"no name":        append(append([]SecretValue{}, ok...), SecretValue{Value: []byte("passedvalue")}),
	} {
		err := CheckSecrets(pol, c)
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "realvalue") || strings.Contains(err.Error(), "passedvalue") {
			t.Errorf("%s: the error shows a value: %v", name, err)
		}
	}
	// A credential whose host is not in allow cannot work: the request would be refused.
	p2 := policy(t, netpolicy.Input{Unknown: "deny", Allow: []string{"other.example.com"}, Credentials: map[string][]string{"GH_TOKEN": {"github.com"}}})
	if err := CheckSecrets(p2, ok[:1]); err == nil || !strings.Contains(err.Error(), "github.com") {
		t.Errorf("err = %v", err)
	}
	// No credentials, no secrets: nothing to check.
	if err := CheckSecrets(policy(t, netpolicy.Input{Unknown: "deny"}), nil); err != nil {
		t.Error(err)
	}
}
