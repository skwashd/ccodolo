package sidecar

import (
	"strings"
	"testing"
)

const dig = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

var (
	released = Release{Version: "1.4.0", Digests: map[string]string{GitGateway: dig}}
	goInst   = Release{Version: "1.4.0"}
	devBuild = Release{}
)

func TestResolve(t *testing.T) {
	cases := []struct {
		name       string
		rel        Release
		configured string
		image      string
		local      bool
		checked    bool
		notice     string // a part of the notice, or "none"
	}{
		{"release, nothing set", released, "", "docker.io/skwashd/ccodolo-git-gateway:1.4.0@" + dig, false, true, "none"},
		{"release, repository only", released, "artifactory.example.com/mirror/skwashd/ccodolo-git-gateway",
			"artifactory.example.com/mirror/skwashd/ccodolo-git-gateway:1.4.0@" + dig, false, true, "none"},
		{"release, registry with a port", released, "registry.example.com:5000/ccodolo-git-gateway",
			"registry.example.com:5000/ccodolo-git-gateway:1.4.0@" + dig, false, true, "none"},
		{"release, a tag", released, "registry.example.com/gw:2.0", "registry.example.com/gw:2.0", false, false, "cannot check"},
		{"release, a tag on a registry with a port", released, "registry.example.com:5000/gw:2.0", "registry.example.com:5000/gw:2.0", false, false, "cannot check"},
		{"release, a digest", released, "registry.example.com/gw@" + dig, "registry.example.com/gw@" + dig, false, false, "cannot check"},
		{"release, a digest with a tag", released, "registry.example.com/gw:2.0@" + dig, "registry.example.com/gw:2.0@" + dig, false, false, "cannot check"},
		{"release, no digest for this image", released, "", "", false, false, ""},
		{"go install, nothing set", goInst, "", "docker.io/skwashd/ccodolo-git-gateway:1.4.0", false, false, "no digest"},
		{"go install, repository only", goInst, "example.com/gw", "example.com/gw:1.4.0", false, false, "no digest"},
		{"go install, a tag", goInst, "example.com/gw:x", "example.com/gw:x", false, false, "cannot check"},
		{"development, nothing set", devBuild, "", "ccodolo-git-gateway:dev", true, false, "none"},
		{"development, repository only", devBuild, "example.com/gw", "ccodolo-git-gateway:dev", true, false, "none"},
		{"development, a tag", devBuild, "example.com/gw:x", "example.com/gw:x", false, false, "cannot check"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			name := GitGateway
			if tc.image == "" { // the proxy has no digest in this release
				name = Proxy
				tc.image, tc.notice = "docker.io/skwashd/ccodolo-proxy:1.4.0", "no digest"
			}
			got, err := ResolveFor(tc.rel, tc.configured, name)
			if err != nil {
				t.Fatal(err)
			}
			if got.Image != tc.image || got.Local != tc.local || got.Checked != tc.checked {
				t.Errorf("got %+v, want image %q local %v checked %v", got, tc.image, tc.local, tc.checked)
			}
			if tc.notice == "none" {
				if got.Notice != "" {
					t.Errorf("unexpected notice %q", got.Notice)
				}
			} else if !strings.Contains(got.Notice, tc.notice) {
				t.Errorf("notice %q should contain %q", got.Notice, tc.notice)
			}
		})
	}
}

func TestResolveProxyName(t *testing.T) {
	rel := Release{Version: "2.0.0", Digests: map[string]string{Proxy: dig}}
	got, err := ResolveFor(rel, "", Proxy)
	if err != nil || got.Image != "docker.io/skwashd/ccodolo-proxy:2.0.0@"+dig {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestResolveRejectsSpaces(t *testing.T) {
	if _, err := ResolveFor(released, "a b", GitGateway); err == nil {
		t.Error("a reference with a space should be refused")
	}
}

func TestSplit(t *testing.T) {
	for in, want := range map[string][3]string{
		"a/b":                  {"a/b", "", ""},
		"a/b:1":                {"a/b", "1", ""},
		"host:5000/b":          {"host:5000/b", "", ""},
		"host:5000/b:1":        {"host:5000/b", "1", ""},
		"host:5000/b@" + dig:   {"host:5000/b", "", dig},
		"host:5000/b:1@" + dig: {"host:5000/b", "1", dig},
		"b":                    {"b", "", ""},
		"b:dev":                {"b", "dev", ""},
	} {
		r, tg, d := split(in)
		if [3]string{r, tg, d} != want {
			t.Errorf("split(%q) = %q %q %q, want %q", in, r, tg, d, want)
		}
	}
}

func TestReleaseFrom(t *testing.T) {
	d := map[string]string{GitGateway: dig, Proxy: ""}
	cases := []struct {
		name       string
		ld, mainV  string
		vcs        bool
		want       string // the version, or "" for a development build
		wantDigest bool
	}{
		{"release by ldflags", "1.4.0", "", true, "1.4.0", true},
		{"release by ldflags with a v", "v1.4.0", "", false, "1.4.0", true},
		{"dev with no build info", "dev", "", false, "", false},
		{"empty with no build info", "", "(devel)", true, "", false},
		{"snapshot", "0.9.2-SNAPSHOT-abc1234", "", true, "", false},
		{"snapshot even without a revision", "0.9.2-SNAPSHOT-abc1234", "v0.9.2", false, "", false},
		{"pseudo version", "dev", "v0.9.3-0.20260101000000-abcdef123456", false, "", false},
		{"dirty", "dev", "v1.4.0+dirty", false, "", false},
		{"release candidate", "1.4.0-rc1", "", false, "", false},
		{"go install", "dev", "v1.4.0", false, "1.4.0", true},
		{"go install with an empty ldflags version", "", "v1.4.0", false, "1.4.0", true},
		{"clean checkout of a tag records its revision", "dev", "v1.4.0", true, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := releaseFrom(tc.ld, tc.mainV, tc.vcs, d)
			if got.Version != tc.want {
				t.Fatalf("version %q, want %q", got.Version, tc.want)
			}
			if _, has := got.Digests[GitGateway]; has != tc.wantDigest {
				t.Errorf("digest present = %v, want %v", has, tc.wantDigest)
			}
			if _, has := got.Digests[Proxy]; has {
				t.Error("an empty digest must not be recorded")
			}
		})
	}
}

func TestDevelopmentBuildIgnoresConfiguredRepository(t *testing.T) {
	got, err := ResolveFor(devBuild, "registry.example.com:5000/mirror/ccodolo-proxy", Proxy)
	if err != nil || got.Image != "ccodolo-proxy:dev" || !got.Local {
		t.Errorf("got %+v, %v", got, err)
	}
	// A tag or digest is still used exactly, and may be pulled.
	got, _ = ResolveFor(devBuild, "registry.example.com/x:3", Proxy)
	if got.Image != "registry.example.com/x:3" || got.Local {
		t.Errorf("got %+v", got)
	}
}
