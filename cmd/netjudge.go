package cmd

import (
	"context"
	"fmt"
	"slices"

	"github.com/skwashd/ccodolo/internal/config"
	"github.com/skwashd/ccodolo/internal/judge"
	"github.com/skwashd/ccodolo/internal/netpolicy"
	"github.com/skwashd/ccodolo/internal/secrets"
)

// The parts of a launch that are about the judge (task 18, unknown = "judge"). Nothing here
// runs unless the merged config has unknown = "judge": with "deny" or "allow", a
// [network.judge] table is read and checked as before, and nothing is looked up, loaded,
// started, mounted or printed for it.

// judgeResolver looks up the name of a judge that is reached over plain http, to see
// whether it is private. A test replaces it.
var judgeResolver judge.Resolver = judge.SystemResolver

// judgeOn reports whether this launch uses a judge.
func judgeOn(cfg *config.Config) bool {
	return cfg.NetworkEnabled() && cfg.Network.Unknown == "judge" && cfg.Network.Judge != nil
}

// judgeKeyName is the name of the variable that holds the judge's key, or "" when there is
// no judge or no key.
func judgeKeyName(cfg *config.Config) string {
	if !judgeOn(cfg) {
		return ""
	}
	return cfg.Network.Judge.Key
}

// checkJudgeAddress applies the rule for the judge's address: https may go anywhere, and
// plain http only to an address that is private or loopback, because the question holds URLs
// and request bodies. The proxy sidecar checks again, with its own resolver. The error never
// has a user part or a query: validation refused those already.
func checkJudgeAddress(ctx context.Context, cfg *config.Config) (judge.Reach, error) {
	if !judgeOn(cfg) {
		return judge.Reach{}, nil
	}
	r, err := judge.CheckURL(ctx, cfg.Network.Judge.URL, judgeResolver)
	if err != nil {
		return r, fmt.Errorf("[network.judge] %w", err)
	}
	return r, nil
}

// checkNetworkJudgeKey stops a launch when the variable named in [network.judge] key has no
// value, in the secrets that were fetched or the environment of the shell. It names the
// variable and never shows a value.
func checkNetworkJudgeKey(cfg *config.Config, vars []secrets.Var, getenv func(string) string) error {
	name := judgeKeyName(cfg)
	if name == "" {
		return nil
	}
	if v, ok := judgeKeyValue(name, vars, getenv); !ok || v == "" {
		return fmt.Errorf("[network.judge] key names %s, which has no value or an empty one. Set it in [secrets], or in the environment of the shell that runs ccodolo, or remove key", name)
	}
	return nil
}

func judgeKeyValue(name string, vars []secrets.Var, getenv func(string) string) (string, bool) {
	for _, v := range vars {
		if v.Name == name && v.Value != "" {
			return v.Value, true
		}
	}
	if v := getenv(name); v != "" {
		return v, true
	}
	return "", false
}

// takeJudgeKey returns the judge's key as bytes that the caller clears, and the secrets
// without the variable of that name: the key goes to the proxy only, and the agent must not get
// it, whatever [secrets] says. With no key it returns the secrets as they are.
func takeJudgeKey(cfg *config.Config, vars []secrets.Var, getenv func(string) string) ([]byte, []secrets.Var) {
	name := judgeKeyName(cfg)
	if name == "" {
		return nil, vars
	}
	v, _ := judgeKeyValue(name, vars, getenv)
	return []byte(v), slices.DeleteFunc(slices.Clone(vars), func(s secrets.Var) bool { return s.Name == name })
}

// judgeLaunchLines say what unknown = "judge" does, and what it does not. The judge is a
// guess that an endpoint makes, and the lines say so.
func judgeLaunchLines(j judgeLaunchInfo, budget string) []string {
	lines := []string{fmt.Sprintf(`unknown = "judge": a host that nothing names is asked about at %s, and allowed when its score is %.2f or more. The judge sees the focus, the method, the URL, the headers that are not standard and the first %d KB of the body of each request it is asked about. A wrong judge will let some leaks through, and the judge is no replacement for the host list: docs/network.md says what was measured, and the threshold is a guess until it has been. A request the judge refuses has still counted against the budget (%s).`,
		j.URL, j.Threshold, netpolicy.JudgeBodyShown>>10, budget)}
	if j.Remote {
		lines = append(lines, "The judge is not on this machine or a private network, so whoever runs it sees these URLs and bodies. The URLs are written by the agent and can hold what it read.")
	}
	switch j.Source {
	case config.FocusFlag:
		lines = append(lines, "The focus that the judge is given is the --focus of this run: "+j.Focus)
	case config.FocusGeneric:
		lines = append(lines, "No focus is set, so the judge is given a generic one: "+j.Focus+" A focus that says what this session reads makes the judge refuse less: start with --focus \"...\", or set focus in [network].")
	default:
		lines = append(lines, "The focus that the judge is given is focus in [network]: "+j.Focus+" --focus \"...\" gives one session another.")
	}
	return lines
}

// judgeLaunchInfo is what the launch lines need about the judge.
type judgeLaunchInfo struct {
	URL       string
	Threshold float64
	Remote    bool
	// Focus is what the judge is given, and Source where it came from.
	Focus  string
	Source config.FocusSource
}
