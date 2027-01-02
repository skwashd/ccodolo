package docker

import (
	"context"
	"encoding/json"
	"os/exec"
	"path"
	"time"
)

// agentUser is the user that runs the agent, and so every command that
// ccodolo starts inside the agent's container.
const agentUser = "coder"

// ExecTarget says how a command is started in a container, which depends on the
// runtime and on whether the container has the route lock.
//
//   - Docker: nothing is named. The container's own user is already coder, so the
//     argv is what it always was.
//   - Apple's runtime, no lock: --user coder.
//   - Apple's runtime with [network] on (LockDir set): the container starts as root, so
//     an exec with no user is root with the container's capabilities, and one that is
//     coder still has them in its bounding set and no no_new_privs, because it is not a
//     child of PID 1. So the exec is root, and runs the lock's as-coder entry point, which
//     gives it the drop that the agent has and changes to LockDir.
//
// --user is in `container exec` in Apple's command reference at 1.2.0, the oldest release
// that ccodolo runs with:
// https://github.com/apple/container/blob/1.2.0/docs/command-reference.md#container-exec
type ExecTarget struct {
	Runtime Runtime
	// LockDir is the container's workspace, an absolute container path, and is set only
	// for a container that was started through the lock.
	LockDir string
}

// lockDirOf checks a workspace path read from a label. It is a container path, so it is
// inspected with path and not path/filepath. A label that is not a clean absolute path
// still means that the container has the lock, so the exec goes through it, in /.
func lockDirOf(label string) string {
	if label == "" {
		return ""
	}
	if path.IsAbs(label) && path.Clean(label) == label {
		return label
	}
	return "/"
}

// lockEnv finds a program by name for a command that goes through the lock. The lock takes
// a command with an absolute path only, and most commands here are a name (tmux, sh, ps). env
// runs after the lock's drop, so the search is coder's, with the container's PATH.
const lockEnv = "/usr/bin/env"

// execArgs is the one place that builds the argv of a runtime `exec`. flags go
// before the container, as they must, and the command goes after it.
//
// Every `exec` in this package goes through here, so that none can be root by
// forgetting to say otherwise. TestEveryExecGoesThroughExecArgs parses the
// source and fails if a literal "exec" appears in any other function.
func execArgs(t ExecTarget, flags []string, container string, command ...string) []string {
	args := []string{"exec"}
	args = append(args, flags...)
	switch {
	case t.Runtime == RuntimeApple && t.LockDir != "":
		args = append(args, "--user", "root", container, lockEntrypoint, "--as-coder", "--workdir", lockDirOf(t.LockDir), "--")
		if len(command) > 0 && !path.IsAbs(command[0]) {
			args = append(args, lockEnv)
		}
	case t.Runtime == RuntimeApple:
		args = append(args, "--user", agentUser, container)
	default:
		args = append(args, container)
	}
	return append(args, command...)
}

// appleExecTarget reads the container's labels, to say whether it was started through the
// lock. The container CLI's inspect prints configuration.labels
// (Sources/ContainerResource/Container, ManagedContainer).
func appleExecTarget(id string) (ExecTarget, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "container", "inspect", id).Output()
	if err != nil {
		return ExecTarget{}, unavailable(err)
	}
	return parseAppleExecTarget(out)
}

// parseAppleExecTarget reads the output of `container inspect <id>`.
func parseAppleExecTarget(out []byte) (ExecTarget, error) {
	var raw []struct {
		Configuration struct {
			Labels map[string]string `json:"labels"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return ExecTarget{}, err
	}
	t := ExecTarget{Runtime: RuntimeApple}
	if len(raw) == 1 {
		t.LockDir = lockDirOf(raw[0].Configuration.Labels[LabelLock])
	}
	return t, nil
}
