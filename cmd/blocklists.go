package cmd

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"

	"github.com/skwashd/ccodolo/internal/blocklist"
	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/docker"
)

// The bad site and repository lists (task 16). ccodolo fetches them on the host,
// at launch, with the host's own network. It parses them, keeps the parsed copy as a
// file in the project's sidecar/cache directory, and tells each sidecar which file
// to read. The proxy also fetches them again each day. The agent never has the
// directory: docker.CheckSidecarMount covers the whole of sidecar/.
//
// The lists do not turn [network] on. With [network] on they are for the proxy
// and for the gateway. With [network] off and [git] on they are for Git alone.
// With neither, nothing is fetched and the launch says so.

// blockFetcher fetches the lists. A test replaces it with one that trusts its server.
var blockFetcher = &blocklist.Fetcher{}

// blockLaunch is a launch's lists.
type blockLaunch struct {
	// ref is what the sidecars are sent, and cacheDir is the host directory that holds the file.
	ref      *blocklist.Ref
	cacheDir string
	set      *blocklist.Set
	// stale is the warning for a fetch that failed and fell back to the last good copy.
	stale string
	// netOn is true when [network] is on, which is when the proxy has the lists.
	netOn bool
	// sources is how many lists the user named.
	sources int
}

// ensureCacheDir makes the project's sidecar/cache directory, which the proxy writes
// the refreshed lists to. Like the log directory it is open to the user that a sidecar
// runs as, and sidecar/ above it is 0700.
func ensureCacheDir(projectPath string) (string, error) {
	dir := docker.SidecarDir(projectPath)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("making %s: %w", dir, err)
	}
	cache := filepath.Join(dir, "cache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return "", fmt.Errorf("making %s: %w", cache, err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(cache, 0o777); err != nil { //nolint:gosec // only the person can reach it, and the sidecar's user has to write here
			return "", fmt.Errorf("opening %s to the proxy: %w", cache, err)
		}
	}
	return cache, nil
}

// gitHostNames are the host names of the merged [[git.hosts]].
func gitHostNames(cfg *config.Config) []string {
	if !cfg.GitEnabled() {
		return nil
	}
	out := make([]string, 0, len(cfg.Git.Hosts))
	for _, h := range cfg.Git.Hosts {
		out = append(out, h.Host)
	}
	return out
}

// prepareBlocklists fetches the lists and keeps the copy, or returns nil when there
// is nothing to do: no lists named, or neither [network] nor [git] on. When the
// fetch fails it uses the last good copy and says so. With no copy it is an error,
// and the launch stops, because a list that cannot be read is not one with nothing on
// it. Nothing is started here, so an error leaves nothing to clean up.
func prepareBlocklists(ctx context.Context, cfg *config.Config, projectPath string) (*blockLaunch, error) {
	sources := cfg.Network.BlocklistSources()
	if len(sources) == 0 || (!cfg.NetworkEnabled() && !cfg.GitEnabled()) {
		return nil, nil
	}
	dir, err := ensureCacheDir(projectPath)
	if err != nil {
		return nil, err
	}
	res, err := blockFetcher.Resolve(ctx, sources, dir)
	if err != nil {
		return nil, fmt.Errorf("[network] blocklists: %w", err)
	}
	b := &blockLaunch{
		ref:      &blocklist.Ref{File: res.File, Version: res.Lists.Version},
		cacheDir: dir, set: blocklist.NewSet(res.Lists, gitHostNames(cfg)),
		netOn: cfg.NetworkEnabled(), sources: len(sources),
	}
	if b.netOn {
		// Only the proxy fetches again, so only it is told where from.
		b.ref.Sources = slices.Clone(sources)
	}
	if res.Stale {
		b.stale = res.Warning
	}
	return b, nil
}

// listsRef returns what the load document of a sidecar carries, nil for no lists.
func (b *blockLaunch) listsRef() *blocklist.Ref {
	if b == nil {
		return nil
	}
	return b.ref
}

func (b *blockLaunch) cacheDirOrEmpty() string {
	if b == nil {
		return ""
	}
	return b.cacheDir
}

// lines are what the launch says about the lists. They are not printed for a
// launch that has none.
func (b *blockLaunch) lines(cfg *config.Config) []string {
	if b == nil {
		return nil
	}
	hosts, urls, repos := b.set.Counts()
	count := fmt.Sprintf("%d %s: %d hosts, %d URLs, %d of them repositories. Version %s.",
		b.sources, plural(b.sources, "list", "lists"), hosts, urls, repos, b.set.Version())
	var out []string
	if b.netOn {
		out = append(out, "Bad site and repository lists, refused before allow: "+count)
		if cfg.GitEnabled() {
			out = append(out, "The proxy fetches the lists again each day. The git gateway keeps the copy it started with, so after a refresh the log's list version tells which refused a request.")
		} else {
			out = append(out, "The proxy fetches the lists again each day, and keeps the last good copy if a refresh fails.")
		}
	} else {
		out = append(out, "[network] is off, so blocklists applies to Git alone: a listed repository is refused over SSH. "+count+
			" A long session keeps the copy it started with, because only the proxy fetches again. Turn [network] on (unknown = ...) to cover the web as well.")
	}
	if n := len(b.set.Partial()); n > 0 {
		if b.netOn {
			out = append(out, fmt.Sprintf("%d %s on a git host name a part of a repository (a file or a release), not the repository. They refuse that URL on the web and are not applied to Git. The log of the proxy lists them.", n, plural(n, "entry", "entries")))
		} else {
			out = append(out, fmt.Sprintf("%d %s on a git host name a part of a repository, and are not used without [network].", n, plural(n, "entry", "entries")))
		}
	}
	return append(out, b.listedInGit(cfg)...)
}

// listedInGit names each repository in push or fetch that a list also names. The
// list wins, so the repository is refused, and that is worth saying at launch.
func (b *blockLaunch) listedInGit(cfg *config.Config) []string {
	if b == nil || !cfg.GitEnabled() {
		return nil
	}
	var out []string
	for _, h := range cfg.Git.Hosts {
		for _, kind := range []struct {
			name  string
			repos []string
		}{{"push", h.Push}, {"fetch", h.Fetch}} {
			for _, repo := range kind.repos {
				if b.set.RepositoryListed(h.Host, repo) {
					out = append(out, fmt.Sprintf("Warning: %s on %s is in %s and is on a list of bad repositories, so it is refused, over SSH and over HTTPS. Take it out of %s, or take the list off.", repo, h.Host, kind.name, kind.name))
				}
			}
		}
	}
	return out
}

// reportUnusedBlocklists says so when blocklists is set and nothing would use it.
func reportUnusedBlocklists(cfg *config.Config) {
	if len(cfg.Network.BlocklistSources()) == 0 || cfg.NetworkEnabled() || cfg.GitEnabled() {
		return
	}
	fmt.Fprintln(os.Stderr, "Note: [network] blocklists is set, but neither [network] (unknown) nor [git] is on, so no list is fetched and nothing is limited.")
}
