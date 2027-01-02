package docker

// agentUser is the user that runs the agent, and so every command that
// ccodolo starts inside the agent's container.
const agentUser = "coder"

// agentExecUser is the user that `exec` must name to start a command in the
// agent's container, for this runtime.
//
// On Docker the container's own user is already coder, so nothing is named and
// the argv is what it always was. On Apple's runtime a container with [network]
// on starts as root, so that the lock script can set its routes (see
// embedded/scripts/lock.sh), and an `exec` with no user would be root, with
// whatever capabilities the container has. So every `exec` there names coder.
// That is also true of a container without [network]: it is coder either way,
// and naming it costs nothing.
//
// `container exec` has --user in Apple's command reference for 1.2.0, the
// oldest release that ccodolo runs with, and for every release since:
// https://github.com/apple/container/blob/1.2.0/docs/command-reference.md#container-exec
func agentExecUser(rt Runtime) string {
	if rt == RuntimeApple {
		return agentUser
	}
	return ""
}

// execArgs is the one place that builds the argv of a runtime `exec`. flags go
// before the container, as they must, and the command goes after it. A user
// that is not empty is passed as --user, after the flags and before the
// container.
//
// Every `exec` in this package goes through here, so that none can be root by
// forgetting to say otherwise. TestEveryExecGoesThroughExecArgs parses the
// source and fails if a literal "exec" appears in any other function.
func execArgs(user string, flags []string, container string, command ...string) []string {
	args := []string{"exec"}
	args = append(args, flags...)
	if user != "" {
		args = append(args, "--user", user)
	}
	args = append(args, container)
	return append(args, command...)
}
