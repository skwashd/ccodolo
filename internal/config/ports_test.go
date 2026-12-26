package config

import (
	"strings"
	"testing"
)

func TestParsePort(t *testing.T) {
	for entry, want := range map[string]Port{
		"1234":      {Host: 1234, Container: 1234},
		"1235:1234": {Host: 1235, Container: 1234},
		"65535:1":   {Host: 65535, Container: 1},
	} {
		if got, err := ParsePort(entry); err != nil || got != want {
			t.Errorf("ParsePort(%q) = %+v, %v; want %+v", entry, got, err, want)
		}
	}
	for _, entry := range []string{
		"", "0", "65536", "80:0", "99999", "http", " 80", "80 ", "-1", ":80", "80:", "80-90",
		// Nothing may widen the binding beyond localhost, or change protocol.
		"0.0.0.0:80:80", "127.0.0.1:80:80", "[::]:80:80", "80:80:80", "80/udp", "80:80/udp", "80\n",
	} {
		if got, err := ParsePort(entry); err == nil {
			t.Errorf("ParsePort(%q) = %+v, want an error", entry, got)
		}
	}
}

func TestValidatePorts(t *testing.T) {
	if err := Validate(&Config{Ports: []string{"3000", "3001:3000"}}); err != nil {
		t.Errorf("one container port on two host ports: %v", err)
	}
	if err := Validate(&Config{Ports: []string{"3000", "3000:80"}}); err == nil || !strings.Contains(err.Error(), "same host port") {
		t.Errorf("duplicate host port: got %v", err)
	}
}
