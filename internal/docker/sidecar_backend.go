package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Invocation is one call of the runtime CLI. It is everything that can carry a
// secret, so a test that records invocations can check that none does: Args
// never hold one, Stdin holds the settings that "load" reads, and Env holds
// NAME=value entries for the CLI's own environment (the session token on the
// way to execCLI is not one of these: it is not handed to a sidecar call).
type Invocation struct {
	Binary string
	Args   []string
	// Stdin is the standard input, nil for none.
	Stdin []byte
	// Env is added to the environment of the CLI. Nil adds nothing.
	Env []string
}

// CLI runs one invocation and returns what it wrote to standard output. It is
// the one seam of the sidecar code: tests replace it, so no container runtime
// is needed. An error carries the CLI's own message and never the invocation's
// standard input or environment.
type CLI func(ctx context.Context, inv Invocation) ([]byte, error)

// maxCLIMessage is how much of a CLI's error output an error keeps.
const maxCLIMessage = 600

// CLIError is a failed call of the runtime CLI.
type CLIError struct {
	// What names the call, such as "network create". It is never the full argv.
	What   string
	Err    error
	Stderr string
}

func (e *CLIError) Error() string {
	msg := fmt.Sprintf("%s failed: %v", e.What, e.Err)
	if s := strings.TrimSpace(e.Stderr); s != "" {
		msg += ": " + s
	}
	return msg
}

func (e *CLIError) Unwrap() error { return e.Err }

// OSExec runs the CLI for real. Standard error is kept for the error.
func OSExec(ctx context.Context, inv Invocation) ([]byte, error) {
	cmd := exec.CommandContext(ctx, inv.Binary, inv.Args...)
	if len(inv.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(inv.Stdin)
	}
	if len(inv.Env) > 0 {
		cmd.Env = mergeEnv(os.Environ(), inv.Env)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		msg := stderr.String()
		if len(msg) > maxCLIMessage {
			msg = msg[len(msg)-maxCLIMessage:]
		}
		return stdout.Bytes(), &CLIError{What: what(inv.Args), Err: err, Stderr: msg}
	}
	return stdout.Bytes(), nil
}

// what names a call by its command, such as "run" or "network create",
// without the rest of the argv, which holds names and paths.
func what(args []string) string {
	if len(args) == 0 {
		return ""
	}
	switch args[0] {
	case "network", "container", "image", "volume":
		if len(args) > 1 {
			return args[0] + " " + args[1]
		}
	}
	return args[0]
}

// Backend makes the runtime calls of a sidecar session. Run and Sleep are
// seams.
type Backend struct {
	Runtime Runtime
	Run     CLI
	// Sleep waits for d, and returns early with ctx's error.
	Sleep func(ctx context.Context, d time.Duration) error
}

// NewBackend returns a Backend that runs the real CLI.
func NewBackend(rt Runtime) Backend {
	return Backend{Runtime: rt, Run: OSExec, Sleep: sleep}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b Backend) call(ctx context.Context, args []string, stdin []byte) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return b.Run(ctx, Invocation{Binary: b.Runtime.Binary(), Args: args, Stdin: stdin})
}

// CreateNetwork makes the network of session id.
func (b Backend) CreateNetwork(ctx context.Context, id string) error {
	_, err := b.call(ctx, networkCreateArgs(b.Runtime, id), nil)
	return err
}

// RemoveNetwork removes the network of session id.
func (b Backend) RemoveNetwork(ctx context.Context, id string) error {
	_, err := b.call(ctx, networkRemoveArgs(b.Runtime, SidecarName(RoleNetwork, id)), nil)
	return err
}

// StartSidecar starts a sidecar in the background.
func (b Backend) StartSidecar(ctx context.Context, spec SidecarSpec) error {
	args, err := sidecarRunArgs(b.Runtime, spec)
	if err != nil {
		return err
	}
	_, err = b.call(ctx, args, nil)
	return err
}

// StopSidecar stops and removes a sidecar. A sidecar that is already gone is
// not an error.
func (b Backend) StopSidecar(ctx context.Context, role, id string) {
	for _, args := range removeSidecarArgs(b.Runtime, SidecarName(role, id)) {
		_, _ = b.call(ctx, args, nil)
	}
}

// inspectWait and inspectEvery bound the wait for a started sidecar to have an
// address.
const (
	inspectWait  = 30 * time.Second
	inspectEvery = 250 * time.Millisecond
)

// SidecarAddress returns the IPv4 address of the sidecar on network. The
// address, not a name, is what the agent is given: Apple's runtime has no
// names on a custom network. It waits for the sidecar to run.
func (b Backend) SidecarAddress(ctx context.Context, name, network string) (string, error) {
	deadline := inspectWait
	var last error
	lastState := "unknown"
	for waited := time.Duration(0); ; waited += inspectEvery {
		out, err := b.call(ctx, containerInspectArgs(b.Runtime, name), nil)
		if err == nil {
			var st containerState
			if st, err = parseContainerInspect(b.Runtime, out); err == nil {
				lastState = st.State
				switch {
				case st.stopped():
					return "", fmt.Errorf("%s stopped right after it started (state %q)", name, st.State)
				case st.Running:
					if addr := st.Addresses[network]; addr != "" {
						return addr, nil
					}
					err = fmt.Errorf("%s has no address on %s yet", name, network)
				default:
					// created, restarting, paused or unknown: it may still start.
					err = fmt.Errorf("%s is not running yet", name)
				}
			}
		}
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		last = err
		if waited >= deadline {
			return "", fmt.Errorf("finding the address of %s (last state %q): %w", name, lastState, last)
		}
		if err := b.Sleep(ctx, inspectEvery); err != nil {
			return "", err
		}
	}
}

// loadWait bounds the wait for a sidecar's control socket.
const (
	loadWait  = 30 * time.Second
	loadEvery = 250 * time.Millisecond
)

// Load sends doc to the sidecar's load command on standard input and returns
// its reply. The sidecar may still be starting, so a failed call is tried
// again while the sidecar runs, until loadWait has passed. A sidecar that
// refuses a document stops, so a refusal is not tried again: the first message
// is the one returned, once the sidecar is seen to have stopped.
func (b Backend) Load(ctx context.Context, name, binary string, doc []byte) ([]byte, error) {
	var first error
	for waited := time.Duration(0); ; waited += loadEvery {
		out, err := b.call(ctx, loadExecArgs(b.Runtime, name, binary), doc)
		if err == nil {
			return out, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if first == nil {
			first = err
		}
		st, ierr := b.inspectState(ctx, name)
		if ierr != nil || st.stopped() {
			return nil, fmt.Errorf("the sidecar stopped when it was sent its settings: %w", first)
		}
		if waited >= loadWait {
			return nil, fmt.Errorf("the sidecar did not take its settings in %s: %w", loadWait, first)
		}
		if err := b.Sleep(ctx, loadEvery); err != nil {
			return nil, err
		}
	}
}

func (b Backend) inspectState(ctx context.Context, name string) (containerState, error) {
	out, err := b.call(ctx, containerInspectArgs(b.Runtime, name), nil)
	if err != nil {
		return containerState{}, err
	}
	return parseContainerInspect(b.Runtime, out)
}

// listNetworks returns the networks that might be ours, with what the cleanup
// needs to know about each.
func (b Backend) listNetworks(ctx context.Context) ([]netInfo, error) {
	out, err := b.call(ctx, listSidecarNetworksArgs(b.Runtime), nil)
	if err != nil {
		return nil, err
	}
	if b.Runtime == RuntimeApple {
		containers, err := b.call(ctx, listContainersJSONArgs(), nil)
		if err != nil {
			return nil, err
		}
		return parseAppleNetworks(out, containers)
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	details, err := b.call(ctx, inspectNetworksArgs(ids), nil)
	if err != nil {
		return nil, err
	}
	return parseDockerNetworks(details)
}

// CleanStaleNetworks removes the networks that an earlier launch left behind:
// our label, no containers, and more than StaleNetworkAge old at now. The age
// matters, because another launch may have just made one. It returns the names
// it removed, and the first error it met, after trying every network.
func (b Backend) CleanStaleNetworks(ctx context.Context, now time.Time) ([]string, error) {
	nets, err := b.listNetworks(ctx)
	if err != nil {
		return nil, fmt.Errorf("looking for old session networks: %w", err)
	}
	var removed []string
	var errs []error
	for _, name := range staleNetworks(nets, now, StaleNetworkAge) {
		if _, err := b.call(ctx, networkRemoveArgs(b.Runtime, name), nil); err != nil {
			errs = append(errs, err)
			continue
		}
		removed = append(removed, name)
	}
	return removed, errors.Join(errs...)
}
