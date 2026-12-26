package docker

import (
	"runtime"
	"strings"
	"testing"
)

func TestParseRuntime(t *testing.T) {
	tests := []struct {
		name    string
		want    Runtime
		wantErr bool
	}{
		{"", RuntimeDocker, false},
		{"docker", RuntimeDocker, false},
		{"apple", RuntimeApple, false},
		{"podman", "", true},
	}
	for _, tt := range tests {
		got, err := ParseRuntime(tt.name)
		if tt.wantErr {
			if err == nil {
				t.Errorf("ParseRuntime(%q) expected error", tt.name)
			} else if !strings.Contains(err.Error(), "docker") || !strings.Contains(err.Error(), "apple") {
				t.Errorf("ParseRuntime(%q) error should name valid runtimes, got %q", tt.name, err.Error())
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseRuntime(%q) unexpected error: %v", tt.name, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseRuntime(%q) = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestRuntimeBinary(t *testing.T) {
	if got := RuntimeDocker.Binary(); got != "docker" {
		t.Errorf("RuntimeDocker.Binary() = %q, want 'docker'", got)
	}
	if got := RuntimeApple.Binary(); got != "container" {
		t.Errorf("RuntimeApple.Binary() = %q, want 'container'", got)
	}
}

func TestCheckHostDockerAlwaysNil(t *testing.T) {
	if err := RuntimeDocker.CheckHost(); err != nil {
		t.Errorf("RuntimeDocker.CheckHost() = %v, want nil", err)
	}
}

func TestCheckHostAppleUnsupportedHost(t *testing.T) {
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		t.Skip("host is darwin/arm64; the unsupported-host branch is unreachable")
	}
	err := RuntimeApple.CheckHost()
	if err == nil {
		t.Fatal("RuntimeApple.CheckHost() expected error on non-darwin/arm64 host")
	}
	for _, want := range []string{"macOS 26", "Apple Silicon", runtime.GOOS, `runtime = "apple"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("CheckHost error should mention %q, got %q", want, err.Error())
		}
	}
}

func TestCheckAppleVersion(t *testing.T) {
	for output, wantErr := range map[string]bool{
		"container CLI version 1.8.0 (build: release, commit: 0123abc)\n": false,
		"container CLI version 1.2.0 (build: release, commit: 0123abc)\n": false,
		"container CLI version 1.1.0 (build: release, commit: 0123abc)\n": true,
		"container CLI version 1.0.0 (build: release, commit: 0123abc)\n": true,
		"container CLI version 10.0.0 (build: release, commit: 0123abc)":  false,
		"container CLI version 0.12.3 (build: release, commit: 0123abc)":  true,
		"container CLI version 0.9.0 (build: release, commit: 0123abc)":   true,
		// A build from source without a release number, and text that a
		// later release might print: neither is known to be too old.
		"container CLI version 0.0.0 (build: debug, commit: unspecified)": false,
		"container 2": false,
		"":            false,
	} {
		err := checkAppleVersion(output)
		if (err != nil) != wantErr {
			t.Errorf("checkAppleVersion(%q) = %v, want an error: %v", output, err, wantErr)
		}
	}
	err := checkAppleVersion("container CLI version 0.12.3 (build: release, commit: 0123abc)")
	for _, want := range []string{MinAppleVersion, "0.12.3", `runtime = "apple"`, "Docker"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("the error should mention %q, got %v", want, err)
		}
	}
}
