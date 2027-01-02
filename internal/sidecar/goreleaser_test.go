package sidecar

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The release stamps the digests of the sidecar images into the binary with -X.
// The 1Password build repeats its ldflags in each override, and an override
// replaces the list, so a list that was left out would build a binary that
// pulls an image it cannot check, with nothing to say so. This reads the real
// .goreleaser.yml and fails if any ldflags list that stamps the version leaves
// out either digest.
func TestGoreleaserStampsEveryBuild(t *testing.T) {
	data, err := os.ReadFile("../../.goreleaser.yml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Builds []struct {
			ID        string   `yaml:"id"`
			Ldflags   []string `yaml:"ldflags"`
			Overrides []struct {
				Goos    string   `yaml:"goos"`
				Goarch  string   `yaml:"goarch"`
				Ldflags []string `yaml:"ldflags"`
			} `yaml:"overrides"`
		} `yaml:"builds"`
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if len(cfg.Builds) == 0 {
		t.Fatal("no builds in .goreleaser.yml")
	}

	pkg := reflect.TypeOf(Release{}).PkgPath()
	vars := map[string]string{
		"GitGatewayDigest": "CCODOLO_GIT_GATEWAY_DIGEST",
		"ProxyDigest":      "CCODOLO_PROXY_DIGEST",
	}
	check := func(where string, flags []string) {
		t.Helper()
		stampsVersion := false
		for _, f := range flags {
			if strings.HasPrefix(f, "-X main.version=") {
				stampsVersion = true
			}
		}
		if !stampsVersion {
			return
		}
		for name, env := range vars {
			prefix := "-X " + pkg + "." + name + "="
			n := 0
			for _, f := range flags {
				if !strings.HasPrefix(f, prefix) {
					continue
				}
				n++
				// A release reads the variable and fails when it is not set.
				// A snapshot has a default.
				if !strings.Contains(f, ".Env."+env) || !strings.Contains(f, `envOrDefault "`+env+`"`) {
					t.Errorf("%s: %q does not read %s the way a release and a snapshot need", where, f, env)
				}
			}
			if n != 1 {
				t.Errorf("%s: sets %s %d times, want once", where, name, n)
			}
		}
	}
	checked := 0
	for _, b := range cfg.Builds {
		check("build "+b.ID, b.Ldflags)
		checked++
		for _, o := range b.Overrides {
			if o.Ldflags != nil {
				check("build "+b.ID+" override "+o.Goos+"/"+o.Goarch, o.Ldflags)
				checked++
			}
		}
	}
	if checked < 4 {
		t.Errorf("checked %d ldflags lists, want at least the two builds and the two darwin overrides", checked)
	}
}
