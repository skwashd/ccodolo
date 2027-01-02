package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/skwashd/ccodolo/internal/proxywire"
)

// A load can never be taken for a reload, and the other way round. The command
// checks the kind before it connects to anything.
func TestSendChecksTheKind(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "none.sock")
	for _, tc := range []struct{ command, doc string }{
		{proxywire.KindLoad, `{"kind":"reload"}`},
		{proxywire.KindReload, `{"kind":"load","ca_key":"-----BEGIN PRIVATE KEY-----SECRET"}`},
		{proxywire.KindLoad, `not json`},
		{proxywire.KindLoad, ``},
	} {
		var out bytes.Buffer
		err := send([]string{"-socket", sock}, tc.command, strings.NewReader(tc.doc), &out)
		if err == nil || !strings.Contains(err.Error(), "not a "+tc.command+" document") {
			t.Errorf("%s with %q: %v", tc.command, tc.doc, err)
		}
		if err != nil && strings.Contains(err.Error(), "SECRET") {
			t.Error("the error repeats the document")
		}
	}
	// With the right kind it goes on to connect, and fails only because nothing listens.
	err := send([]string{"-socket", sock}, proxywire.KindLoad, strings.NewReader(`{"kind":"load"}`), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "control socket") {
		t.Errorf("got %v", err)
	}
}
