package main

import (
	"bytes"
	"os"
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

// The attribute is what `setcap cap_net_bind_service=p` writes: revision 2 with
// no effective flag, bit 10 permitted, nothing inheritable. With the effective
// flag, Docker refuses to start the program when every capability is dropped.
func TestBindCapabilityBytes(t *testing.T) {
	want := []byte{
		0x00, 0x00, 0x00, 0x02,
		0x00, 0x04, 0x00, 0x00,
		0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
	}
	if got := bindCapability(); !bytes.Equal(got, want) {
		t.Errorf("got %x, want %x", got, want)
	}
}

// A file without the capability fails the check, and so does a file that is not there.
func TestBindCapabilityCheckFails(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"-check", file}, {"-check", file + ".none"}, {"-check"}, {}, {"-check", file, file}} {
		var out bytes.Buffer
		if err := bindCapabilityCmd(args, &out); err == nil {
			t.Errorf("%v: no error, printed %q", args, out.String())
		}
		if strings.Contains(out.String(), "has cap_net_bind_service") {
			t.Errorf("%v: printed %q", args, out.String())
		}
	}
}

// Without the capability in its permitted set, which is how the tests and every launch
// on Docker run, the raise changes nothing and is not an error.
func TestRaiseBindCapabilityWithoutIt(t *testing.T) {
	if strings.Contains(processLimits(), "CapPrm:\t0000000000000000") || processLimits() == "" {
		if raised, err := raiseBindCapability(); raised || err != nil {
			t.Errorf("raised=%t, err=%v", raised, err)
		}
		return
	}
	t.Skip("this process holds capabilities")
}

func TestLimitLines(t *testing.T) {
	status := "Name:\tx\nNoNewPrivs:\t0\nCapInh:\t0\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000400\nCapAmb:\t0\n"
	want := "NoNewPrivs:\t0\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000400\nCapAmb:\t0\n"
	if got := limitLines(status); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
