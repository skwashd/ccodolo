package docker

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files in testdata/")

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *updateGolden {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading golden file (run with -update to create it): %v", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from the golden copy; the default image must not change. Run with -update only for an intended change, and say why in the commit message.\n got: %.300q", name, got)
	}
}

func TestGoldenDefaultDockerfileAndTag(t *testing.T) {
	for name, cfg := range goldenConfigs {
		t.Run(name, func(t *testing.T) {
			df, err := renderFrom(cfg, standInAgent, standInTools, false)
			if err != nil {
				t.Fatal(err)
			}
			checkGolden(t, name+".Dockerfile", df)
			checkGolden(t, name+".tag", ImageTag("golden", cfg.Agent, df, nil)+"\n")
			if strings.Contains(df, "ccodolo-agent") || strings.Contains(df, "CCODOLO_LIFELINE") {
				t.Error("the default Dockerfile must not mention the helper")
			}
		})
	}
}

// RenderDockerfile, which takes the real catalog, is the stand in render with
// the real agent and tools: no helper lines appear for a config with no section.
func TestRenderDockerfileHasNoHelperByDefault(t *testing.T) {
	df, err := RenderDockerfile(goldenConfigs["default"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(df, "ccodolo-agent") || strings.Contains(df, "CCODOLO_LIFELINE") {
		t.Error("the default Dockerfile must not mention the helper")
	}
}

func TestHelperDockerfileInstallsAgentAndLifeline(t *testing.T) {
	cfg := goldenConfigs["default"]
	df, err := renderFrom(cfg, standInAgent, standInTools, true)
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(df, "'if [ -n \"${CCODOLO_LIFELINE:-}\"")
	j := strings.Index(df, "git-hygiene.sh ||")
	if i < 0 || j < 0 || i > j {
		t.Fatalf("the lifeline must come before git hygiene (%d, %d)", i, j)
	}
	for _, want := range []string{
		"COPY --chmod=0755 " + HelperContextPath + " /usr/local/bin/ccodolo-agent\n",
		`'    export CCODOLO_HELD=1' \`,
		`'    exec ccodolo-agent hold $CCODOLO_LIFELINE -- "$0" "$@"' \`,
		// session.sh stays the last thing the runner execs.
		`'exec sh /etc/ccodolo/session.sh "$@"' \`,
	} {
		if !strings.Contains(df, want) {
			t.Errorf("Dockerfile should contain %q", want)
		}
	}
	// Everything else is the default Dockerfile, line for line.
	def, _ := renderFrom(cfg, standInAgent, standInTools, false)
	var kept []string
	for _, l := range strings.Split(df, "\n") {
		if strings.Contains(l, "ccodolo-agent") || strings.Contains(l, "CCODOLO_HELD") ||
			strings.Contains(l, "CCODOLO_LIFELINE") || strings.Contains(l, "Hold the lifeline") || l == "    'fi' \\" {
			continue
		}
		kept = append(kept, l)
	}
	if strings.Join(kept, "\n") != def {
		t.Error("the helper must add only its own lines")
	}
}

func TestHelperContentsChangeTheTag(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ccodolo-agent")
	df, _ := renderFrom(goldenConfigs["default"], standInAgent, standInTools, true)
	tags := map[string]bool{}
	for _, content := range []string{"one", "two"} {
		if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
			t.Fatal(err)
		}
		tags[ImageTag("p", "claude", df, []stagedFile{{RelPath: HelperContextPath, SrcPath: path}})] = true
	}
	if len(tags) != 2 {
		t.Error("another helper must give another tag")
	}
	def, _ := renderFrom(goldenConfigs["default"], standInAgent, standInTools, false)
	if tags[ImageTag("p", "claude", def, nil)] {
		t.Error("the default tag must differ from a helper tag")
	}
}
