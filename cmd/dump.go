package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/skwashd/ccodolo/internal/config"
)

var flagDumpProject string

var dumpCmd = &cobra.Command{
	Use:   "dump",
	Short: "Print a project's merged config as TOML",
	Long: "Prints the config a launch of --project would use: the global\n" +
		"~/.ccodolo/ccodolo.toml merged with the project's ccodolo.toml.\n" +
		"Each entry says which file it came from, down to each field of an\n" +
		"mcp_servers entry and each name in mcp and plugins, and shows the\n" +
		"value a project entry replaced.\n" +
		"It does not build an image, start a container or change any file.\n" +
		"An invalid config is still printed, then reported as an error.",
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		return dumpConfig(cmd.OutOrStdout(), flagDumpProject)
	},
}

func init() {
	dumpCmd.Flags().StringVar(&flagDumpProject, "project", "", "Project name (required)")
	_ = dumpCmd.MarkFlagRequired("project")
	_ = dumpCmd.RegisterFlagCompletionFunc("project", completeProjects)
	rootCmd.AddCommand(dumpCmd)
}

// dumpConfig writes the merged config for the named project to w, headed by
// a comment naming the files it was merged from.
func dumpConfig(w io.Writer, name string) error {
	projectPath, err := config.ProjectPath(name)
	if err != nil {
		return fmt.Errorf("getting home directory: %w", err)
	}
	if !dirExists(projectPath) {
		return fmt.Errorf("project %q does not exist", name)
	}

	// config.Load migrates a ccodolo.config that has no ccodolo.toml beside
	// it, writing files. dump must not change anything, so stop first.
	projectToml := config.ProjectConfigPath(projectPath)
	if !fileExists(projectToml) && fileExists(filepath.Join(projectPath, "ccodolo.config")) {
		return fmt.Errorf("project %q still has the old ccodolo.config; run `ccodolo --project %s` once to migrate it to ccodolo.toml", name, name)
	}

	// Each file is kept, not only the merge, so every entry can be marked
	// with the file it came from. This is config.Load without its migration.
	global, err := config.LoadGlobalOnly()
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	project, err := config.LoadProjectOnly(projectPath)
	if err != nil {
		return fmt.Errorf("loading config: %w", err)
	}
	cfg := config.Merge(global, project)
	// The same default a launch applies.
	if cfg.Agent == "" {
		cfg.Agent = "claude"
	}

	globalToml, err := config.GlobalConfigPath()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(w, "# Merged config for project "+name)
	for _, f := range []struct{ label, path string }{
		{"global", globalToml},
		{"project", projectToml},
	} {
		if !fileExists(f.path) {
			f.path += " (not found)"
		}
		_, _ = fmt.Fprintf(w, "# %s: %s\n", f.label, f.path)
	}
	_, _ = fmt.Fprintln(w)
	if err := config.WriteAnnotated(w, global, project, cfg); err != nil {
		return fmt.Errorf("writing config: %w", err)
	}

	if err := config.ValidateGitFiles(global, project); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if err := config.ValidateNetworkFiles(global, project); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	if err := config.ValidateMerged(cfg); err != nil {
		return fmt.Errorf("invalid config: %w", err)
	}
	return nil
}

// fileExists returns true if the path exists and is not a directory.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
