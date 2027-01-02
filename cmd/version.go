package cmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/skwashd/ccodolo/internal/secrets"
	"github.com/skwashd/ccodolo/internal/sidecar"
)

var (
	buildVersion = "dev"
	buildCommit  = "none"
	buildDate    = "unknown"
)

// SetVersionInfo sets the build version information from main.go ldflags.
func SetVersionInfo(version, commit, date string) {
	buildVersion = version
	buildCommit = commit
	buildDate = date
	secrets.SetVersion(version)
	sidecar.Version = version
}

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "Print the version",
	Run: func(cmd *cobra.Command, args []string) {
		printVersion(cmd.OutOrStdout())
	},
}

// printVersion writes the version line, then which secrets providers this
// build has: the default build has none, and each provider ships as its own
// build (see internal/secrets).
func printVersion(w io.Writer) {
	_, _ = fmt.Fprintf(w, "ccodolo %s (commit: %s, built: %s)\n", buildVersion, buildCommit, buildDate)
	providers := "none"
	if compiled := secrets.Compiled(); len(compiled) > 0 {
		providers = strings.Join(compiled, ", ")
	}
	_, _ = fmt.Fprintf(w, "secrets: %s\n", providers)
	for _, l := range imageLines(sidecar.Current()) {
		_, _ = fmt.Fprintln(w, l)
	}
}

// imageLines says which sidecar images this build uses, one line each, for the
// release check in scripts/sidecar-release.sh, which reads the word after
// "image:". It is the reference that a launch hands to the runtime, so a release
// build shows repo:version@sha256:..., a build with no digest shows the tag
// and says so, and a development build shows its local image. The proxy line
// appears once a digest was built in, which is when a release has that image.
func imageLines(rel sidecar.Release) []string {
	var lines []string
	for _, img := range []struct{ label, name string }{
		{"git gateway", sidecar.GitGateway},
		{"proxy", sidecar.Proxy},
	} {
		if img.name == sidecar.Proxy && rel.Digests[img.name] == "" {
			continue
		}
		ref, err := sidecar.ResolveFor(rel, "", img.name)
		if err != nil {
			continue
		}
		note := ""
		switch {
		case ref.Local:
			note = " (development build, not pulled)"
		case !ref.Checked:
			note = " (no digest, not checked)"
		}
		lines = append(lines, fmt.Sprintf("%s image: %s%s", img.label, ref.Image, note))
	}
	return lines
}
