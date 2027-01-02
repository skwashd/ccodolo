package gitkey

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"os"
	"strings"
	"testing"
)

func loadedKey(t *testing.T) (*Key, []string) {
	t.Helper()
	key := testKeys(t)[0]
	k, _, err := loadFile(t, encodings[0].encode(t, key.priv, nil), nil)
	if err != nil {
		t.Fatal(err)
	}
	// The material to look for is in the PEM that the Key holds, which is
	// what any leak would show, and also in the raw encoded forms.
	return k, append(secretMaterial(k.PrivatePEM()), strings.TrimSpace(strings.SplitN(string(k.PrivatePEM()), "\n", 3)[1]))
}

func assertNoSecret(t *testing.T, what, out string, k *Key, secret []string) {
	t.Helper()
	if len(secret) < 2 {
		t.Fatal("no material to look for")
	}
	for _, s := range secret {
		if strings.Contains(out, s) {
			t.Errorf("%s shows key material: %s", what, out)
		}
	}
	if strings.Contains(out, "BEGIN OPENSSH") {
		t.Errorf("%s shows the PEM header: %s", what, out)
	}
	// Not the bytes as a list of numbers either.
	if strings.Contains(out, string(k.PrivatePEM()[:8])) {
		t.Errorf("%s shows the key as bytes: %s", what, out)
	}
}

func TestKeyNeverPrints(t *testing.T) {
	k, secret := loadedKey(t)

	type exported struct{ K Key }
	type unexported struct{ k Key }
	type pointerHolder struct{ K *Key }
	type unexportedPointer struct{ k *Key }

	values := map[string]any{
		"pointer":                 k,
		"value":                   *k,
		"exported field":          exported{*k},
		"unexported field":        unexported{*k},
		"pointer field":           pointerHolder{k},
		"unexported pointer":      unexportedPointer{k},
		"slice":                   []*Key{k},
		"map":                     map[string]*Key{"k": k},
		"interface in a slice":    []any{k, *k},
		"pointer to the pointer":  &k,
		"nested unexported value": &unexported{*k},
	}
	verbs := []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T %v", "%10.3v", "%p"}
	for name, v := range values {
		for _, verb := range verbs {
			assertNoSecret(t, name+" with "+verb, fmt.Sprintf(verb, v), k, secret)
		}
		assertNoSecret(t, name+" with Sprint", fmt.Sprint(v), k, secret)
		assertNoSecret(t, name+" with Sprintln", fmt.Sprintln(v), k, secret)
	}

	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		out := fmt.Sprintf(verb, k)
		if !strings.Contains(out, k.Fingerprint()) {
			t.Errorf("%s of a Key = %q, want the fingerprint in it", verb, out)
		}
	}
	if got := fmt.Sprintf("%v", Key{}); !strings.Contains(got, "empty") {
		t.Errorf("an empty Key prints %q", got)
	}
}

func TestKeyNeverMarshals(t *testing.T) {
	k, secret := loadedKey(t)
	type holder struct {
		Key  *Key
		Copy Key
		Also map[string]*Key
	}
	for name, v := range map[string]any{
		"pointer": k, "value": *k, "struct": holder{k, *k, map[string]*Key{"x": k}}, "slice": []*Key{k},
	} {
		out, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertNoSecret(t, "json of "+name, string(out), k, secret)
		out, err = json.MarshalIndent(v, "", " ")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		assertNoSecret(t, "indented json of "+name, string(out), k, secret)
	}
	out, _ := json.Marshal(k)
	if !strings.Contains(string(out), k.Fingerprint()) {
		t.Errorf("json of a Key = %s, want the fingerprint", out)
	}
	text, err := k.MarshalText()
	if err != nil || bytes.Contains(text, []byte(secret[0])) {
		t.Errorf("MarshalText = %q, %v", text, err)
	}
}

func TestKeyNeverLogs(t *testing.T) {
	k, secret := loadedKey(t)
	type holder struct{ Key *Key }

	var buf bytes.Buffer
	logger := log.New(&buf, "", 0)
	logger.Printf("key %v", k)
	logger.Printf("key %+v", *k)
	logger.Print(k, holder{k})
	logger.Println(k)
	assertNoSecret(t, "log", buf.String(), k, secret)

	for name, newHandler := range map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	} {
		t.Run(name, func(t *testing.T) {
			var b bytes.Buffer
			l := slog.New(newHandler(&b))
			l.Info("loaded", "key", k)
			l.Info("loaded", "key", *k)
			l.Info("loaded", "holder", holder{k})
			l.Info("loaded", slog.Any("key", k), slog.Group("g", slog.Any("k", k)))
			l.With("key", k).Info("with")
			assertNoSecret(t, "slog "+name, b.String(), k, secret)
			if !strings.Contains(b.String(), k.Fingerprint()) {
				t.Errorf("slog %s did not log the fingerprint: %s", name, b.String())
			}
		})
	}
}

func TestTerminalPromptWithNoTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	var out bytes.Buffer

	if _, err := TerminalPrompt(context.Background(), r, &out, "~/.ssh/id")(); err != ErrNoTerminal {
		t.Errorf("a pipe gave %v, want ErrNoTerminal", err)
	}
	if _, err := TerminalPrompt(context.Background(), nil, &out, "x")(); err != ErrNoTerminal {
		t.Errorf("a nil file gave %v, want ErrNoTerminal", err)
	}
	if out.Len() != 0 {
		t.Errorf("asked on %q when there was no terminal", out.String())
	}

	// And through Load: a key that needs a passphrase stops with the message.
	key := testKeys(t)[0]
	file := encodings[0].encode(t, key.priv, []byte("p"))
	_, _, lerr := loadFile(t, file, TerminalPrompt(context.Background(), r, &out, "key"))
	if lerr == nil || !strings.Contains(lerr.Error(), "no terminal") {
		t.Errorf("Load = %v, want the no terminal message", lerr)
	}
}
