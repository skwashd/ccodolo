package docker

import (
	"context"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/skwashd/ccodolo/internal/config"
)

const (
	// defaultCPUs is the CPU limit when the config sets none, on both runtimes.
	defaultCPUs = 2

	// pidsLimit stops a fork bomb. It counts threads too, so it is far above
	// what a build, a browser and a language server use together.
	pidsLimit = 4096

	engineQueryTimeout = 10 * time.Second
)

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

// cpuArgs returns the --cpus flag, or nothing when cpus is 0.
func cpuArgs(cpus int) []string {
	if cpus == 0 {
		return nil
	}
	return []string{"--cpus", strconv.Itoa(cpus)}
}

// portArgs returns a --publish flag for each entry of ports, always on the
// loopback address: a bare port would listen on every interface.
func portArgs(cfg *config.Config) ([]string, error) {
	var args []string
	for _, entry := range cfg.Ports {
		p, err := config.ParsePort(entry)
		if err != nil {
			return nil, err
		}
		args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", p.Host, p.Container))
	}
	return args, nil
}

// CPULimit returns the CPU limit for a container. A configured value is used
// as it is, and the engine refuses one it cannot give. The default must never
// stop a launch, so it shrinks to fit a one core engine, and it is dropped,
// with a warning, on an engine that cannot limit CPU (rootless Docker without
// the cpu cgroup controller).
//
// The warning goes to warn, because a caller with a screen up must keep it
// off the terminal. Asking the engine can take seconds, so such a caller asks
// before its screen opens and passes the number on.
func CPULimit(rt Runtime, cfg *config.Config, warn io.Writer) int {
	if cfg.CPUs != nil {
		return *cfg.CPUs
	}
	if rt != RuntimeDocker {
		return defaultCPUs
	}
	ctx, cancel := context.WithTimeout(context.Background(), engineQueryTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "docker", "info", "--format", "{{.NCPU}} {{.CPUCfsQuota}}").Output()
	if err != nil {
		return defaultCPUs // the launch reports an engine that is not there
	}
	cpus := defaultCPUsFor(string(out))
	if cpus == 0 {
		_, _ = fmt.Fprintln(warn, "Warning: this Docker engine cannot limit CPU, so the container can use every core")
	}
	return cpus
}

// defaultCPUsFor picks the default from the output of `docker info`: the core
// count and whether the engine supports a CPU quota.
func defaultCPUsFor(info string) int {
	fields := strings.Fields(info)
	if len(fields) != 2 {
		return defaultCPUs
	}
	if fields[1] == "false" {
		return 0
	}
	if n, err := strconv.Atoi(fields[0]); err == nil && n > 0 {
		return min(n, defaultCPUs)
	}
	return defaultCPUs
}
