package docker

import (
	"fmt"
	"strconv"
)

// This file builds the argv of every runtime call that a sidecar session
// makes, for both backends, in pure functions. The calls themselves go through
// Backend (sidecar_backend.go), which tests replace.
//
// Every flag here appears in Docker's reference, or in Apple's command
// reference (docs/command-reference.md of github.com/apple/container) for its
// minimum release. Where Apple has no flag, or a flag whose effect on a
// non root sidecar could not be confirmed, the function leaves it out and says
// so. A flag that was only guessed would be a faked limit.

const (
	// sidecarMemory caps a sidecar on Docker. A sidecar is a small program.
	// Apple's VM has its own memory, and its default is left alone unless a spec sets Memory.
	sidecarMemory = "128m"

	// sidecarUID is the user that a sidecar image runs as. The images set
	// USER, and this is the owner that the tmpfs of the control socket needs.
	sidecarUID = 65532
)

// SidecarMount is a host directory that a sidecar can write. It is a bind
// mount, built the way the agent's are: --mount on Docker, -v on Apple.
type SidecarMount struct {
	Host, Container string
	// ReadOnly mounts it so the sidecar cannot change it.
	ReadOnly bool
}

// SidecarTmpfs is a writable directory in memory for a sidecar whose root file
// system is read only. Only Docker has it: see sidecarRunArgs.
type SidecarTmpfs struct {
	Path string
	// UID and GID own the directory, and Mode is its permission bits, such
	// as "0700".
	UID, GID int
	Mode     string
	// NoSize leaves the size at the runtime's default (half the memory), as
	// the proxy's notes say. Otherwise it is 1 MiB.
	NoSize bool
}

// SidecarSpec describes one sidecar container. The same struct starts the
// git gateway, and the proxy and holder later.
type SidecarSpec struct {
	Role string
	ID   string
	// Project is the project's name, set as the label ccodolo.project, so that
	// `ccodolo net` finds the sessions of a project by label. Empty adds none.
	Project string
	Image   string
	Network string
	// Args follow the image name. The image's entrypoint comes first.
	Args   []string
	Mounts []SidecarMount
	Tmpfs  []SidecarTmpfs

	// The fields below are for the proxy and the holder, and are Docker only: a
	// spec that sets one for Apple's runtime is refused, because a flag that
	// cannot be given there would be a faked limit. Each is empty for the git
	// gateway, whose argv does not change.

	// IP is the address on Network. Empty means the runtime picks one.
	IP string
	// User is "uid:gid". Empty leaves it to the image.
	User string
	// Memory overrides the default memory limit.
	Memory string
	// Sysctls are "name=value" for --sysctl.
	Sysctls []string
	// DNS is the one DNS server of the container.
	DNS string
	// Publish are the values of --publish.
	Publish []string
	// Entrypoint replaces the image's entrypoint.
	Entrypoint string
	// AddHosts are the values of --add-host, "name=host-gateway" for the host. Docker only. See
	// sidecarRunArgs for where Docker documents it.
	AddHosts []string

	// Networks and CapAdd are for Apple's runtime, where a container cannot join
	// a network after it starts and so is started on every network it needs,
	// the first of them first: that one gets the default route and the published
	// ports. Docker refuses Networks, which it does with `network connect`.
	// CapAdd is for either runtime.
	Networks []string
	CapAdd   []string
}

// Name is the container's name.
func (s SidecarSpec) Name() string { return SidecarName(s.Role, s.ID) }

// networkCreateArgs makes the ordinary bridge network of one session, with the
// labels that the stale network cleanup looks for. The agent keeps its open
// network access, so it is not --internal.
func networkCreateArgs(_ Runtime, id string) []string {
	args := []string{"network", "create"}
	args = append(args, sidecarLabels(RoleNetwork, id)...)
	return append(args, SidecarName(RoleNetwork, id))
}

// networkRemoveArgs removes a network. Apple's command is delete, with rm as
// an alias.
func networkRemoveArgs(rt Runtime, name string) []string {
	if rt == RuntimeApple {
		return []string{"network", "delete", name}
	}
	return []string{"network", "rm", name}
}

// sidecarRunArgs starts a sidecar in the background and removes it when it
// stops. It has no published port, and its only mounts are spec.Mounts.
//
// Docker gets the full set: no capabilities, no new privileges, a process
// limit, 128 MB of memory, a read only root file system, and a tmpfs for the
// control socket.
//
// Apple gets --cap-drop ALL, which ccodolo already gives the agent, and --memory
// when the spec sets one (the proxy does). It gets no
// --read-only and no --tmpfs: Apple's reference documents both, but not who
// owns a tmpfs, and the gateway runs as a user that is not root, so a root
// owned socket directory would stop it. The image makes the directory, owned
// by that user, and each sidecar is a VM of its own, which is why Apple's
// hardeningArgs leaves out the process limit as well. This is to be checked on
// a Mac: see docs/development/testing.md.
func sidecarRunArgs(rt Runtime, spec SidecarSpec) ([]string, error) {
	if rt != RuntimeDocker {
		if spec.IP != "" || spec.User != "" || len(spec.Sysctls) > 0 || spec.DNS != "" || spec.Entrypoint != "" || len(spec.AddHosts) > 0 {
			return nil, fmt.Errorf("a %s sidecar with a user, sysctl, DNS server, entrypoint or address is not supported on this runtime", spec.Role)
		}
	} else if len(spec.Networks) > 0 {
		return nil, fmt.Errorf("a %s sidecar on several networks at start is for Apple's runtime: Docker connects it afterwards", spec.Role)
	}
	args := []string{"run", "-d", "--rm", "--name", spec.Name()}
	networks := spec.Networks
	if len(networks) == 0 {
		networks = []string{spec.Network}
	}
	for _, n := range networks {
		args = append(args, "--network", n)
	}
	if spec.IP != "" {
		args = append(args, "--ip", spec.IP)
	}
	args = append(args, sidecarLabels(spec.Role, spec.ID)...)
	if spec.Project != "" {
		args = append(args, "--label", LabelProject+"="+spec.Project)
	}
	args = append(args, hardeningArgs(rt)...)
	for _, c := range spec.CapAdd {
		args = append(args, "--cap-add", c)
	}
	if rt == RuntimeApple {
		// https://github.com/apple/container/blob/1.2.0/docs/command-reference.md#container-run
		// has -p, --publish with the format [host-ip:]host-port:container-port.
		for _, p := range spec.Publish {
			args = append(args, "--publish", p)
		}
		// An Apple VM has 1 GB unless told otherwise, and the proxy needs more: the same --memory
		// flag that the agent's container gets (memoryArgs). A sidecar with no Memory keeps the
		// default of the VM.
		if spec.Memory != "" {
			args = append(args, "--memory", spec.Memory)
		}
	}
	if rt == RuntimeDocker {
		memory := sidecarMemory
		if spec.Memory != "" {
			memory = spec.Memory
		}
		args = append(args, "--memory", memory, "--read-only")
		if spec.User != "" {
			args = append(args, "--user", spec.User)
		}
		for _, s := range spec.Sysctls {
			args = append(args, "--sysctl", s)
		}
		if spec.DNS != "" {
			args = append(args, "--dns", spec.DNS)
		}
		// --add-host name=host-gateway adds a line to the container's /etc/hosts for the host's
		// internal address. host-gateway is the value that Docker documents for it, and
		// host.docker.internal is the name that its documentation conventionally gives it
		// ("It's conventional to use host.docker.internal as the hostname referring to host-gateway.")
		// https://docs.docker.com/reference/cli/docker/container/run/#add-host
		// Linux needs it. Docker Desktop resolves the name itself. It is for the proxy only, and
		// only when the judge's URL names that host: the agent's container is on an isolated
		// network and has no route to the host. The argument is the form of the documentation's
		// example, name=value (the docs say a : separator is accepted too).
		for _, h := range spec.AddHosts {
			args = append(args, "--add-host", h)
		}
		for _, p := range spec.Publish {
			args = append(args, "--publish", p)
		}
		if spec.Entrypoint != "" {
			args = append(args, "--entrypoint", spec.Entrypoint)
		}
		for _, t := range spec.Tmpfs {
			opts := "rw,noexec,nosuid,"
			if !t.NoSize {
				opts += "size=1m,"
			}
			opts += "uid=" + strconv.Itoa(t.UID) + ",gid=" + strconv.Itoa(t.GID) + ",mode=" + t.Mode
			args = append(args, "--tmpfs", t.Path+":"+opts)
		}
	}
	for _, m := range spec.Mounts {
		pair, err := mountArg(rt, m.Host, m.Container, m.ReadOnly)
		if err != nil {
			return nil, err
		}
		args = append(args, pair...)
	}
	args = append(args, spec.Image)
	return append(args, spec.Args...), nil
}

// containerInspectArgs inspects one container, which has the name given.
func containerInspectArgs(rt Runtime, name string) []string {
	if rt == RuntimeApple {
		return []string{"inspect", name}
	}
	return []string{"container", "inspect", name}
}

// loadExecArgs runs the sidecar's load command, which reads the settings from
// standard input: nothing secret is in argv. -i keeps standard input open.
func loadExecArgs(_ Runtime, name, binary string) []string {
	// A sidecar is not the agent's container. It runs as its image's own user,
	// which has no user called coder, so no user is named.
	return execArgs(ExecTarget{}, []string{"-i"}, name, binary, "load")
}

// removeSidecarArgs returns the calls that stop a sidecar and remove it, in
// order. A sidecar that is already gone makes them fail, which is fine.
func removeSidecarArgs(rt Runtime, name string) [][]string {
	if rt == RuntimeApple {
		return [][]string{{"stop", name}, {"delete", "--force", name}}
	}
	return [][]string{{"rm", "--force", name}}
}

// listSidecarNetworksArgs finds the networks that carry our label. Docker can
// filter by label and then inspect the ids it prints. Apple's network list has
// no filter, so it lists every network as JSON and the caller filters.
func listSidecarNetworksArgs(rt Runtime) []string {
	if rt == RuntimeApple {
		return []string{"network", "list", "--format", "json"}
	}
	return []string{"network", "ls", "--filter", "label=" + LabelRole + "=" + RoleNetwork, "--format", "{{.ID}}"}
}

// inspectNetworksArgs is Docker's second call: the details of those networks,
// with the containers on each.
func inspectNetworksArgs(ids []string) []string {
	return append([]string{"network", "inspect"}, ids...)
}

// listContainersJSONArgs is Apple's list of every container with its network
// attachments, which says whether a network has any.
func listContainersJSONArgs() []string {
	return []string{"ls", "-a", "--format", "json"}
}

// HostGatewayAddHost is the value of --add-host that makes host.docker.internal the address of
// the host, for the one container that has to reach a judge on the host. See sidecarRunArgs.
const HostGatewayAddHost = "host.docker.internal=host-gateway"
