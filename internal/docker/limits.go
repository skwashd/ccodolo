package docker

import "strconv"

// pidsLimit stops a fork bomb. It counts threads too, so it is far above what
// a build, a browser and a language server use together.
const pidsLimit = 4096

// hardeningArgs returns the flags that take away what the container never
// needs. It starts as coder, which holds no capabilities, so these stop a
// process from gaining any.
//
// Apple's CLI has no flag for no-new-privileges or for a process limit. Each
// of its containers is a VM of its own, so a fork bomb there ends the session
// and not the host.
func hardeningArgs(rt Runtime) []string {
	args := []string{"--cap-drop", "ALL"}
	if rt == RuntimeDocker {
		args = append(args,
			"--security-opt", "no-new-privileges",
			"--pids-limit", strconv.Itoa(pidsLimit))
	}
	return args
}
