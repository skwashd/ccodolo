package docker

import (
	"bytes"
	"testing"
)

func TestTitleSequence(t *testing.T) {
	tests := []struct {
		name, title, want string
	}{
		{"plain", "ccodolo - myproj", "\x1b]0;ccodolo - myproj\x07"},
		{"strips BEL and ESC", "a\x07b\x1b]2;evil\x1b\\c", "\x1b]0;ab]2;evil\\c\x07"},
		{"strips C1 controls", "a\u009cb", "\x1b]0;ab\x07"},
		{"keeps unicode", "ccodolo - café", "\x1b]0;ccodolo - café\x07"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := titleSequence(tt.title); got != tt.want {
				t.Errorf("titleSequence(%q) = %q, want %q", tt.title, got, tt.want)
			}
		})
	}
}

func TestWriteTitle(t *testing.T) {
	var buf bytes.Buffer
	writeTitle(&buf, "demo")
	if got, want := buf.String(), "\x1b]0;ccodolo - demo\x07"; got != want {
		t.Errorf("writeTitle wrote %q, want %q", got, want)
	}
}
