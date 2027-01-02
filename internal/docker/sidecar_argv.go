package docker

import (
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
	// Apple's VM has its own memory, and its default is left alone.
	sidecarMemory = "128m"

	// sidecarUID is the user that a sidecar image runs as. The images set
	// USER, and this is the owner that the tmpfs of the control socket needs.
	sidecarUID = 65532
)

// SidecarMount is a host directory that a sidecar can write. It is a bind
// mount, built the way the agent's are: --mount on Docker, -v on Apple.
type SidecarMount struct {
	Host, Container string
}

// SidecarTmpfs is a writable directory in memory for a sidecar whose root file
// system is read only. Only Docker has it: see sidecarRunArgs.
type SidecarTmpfs struct {
	Path string
	// UID and GID own the directory, and Mode is its permission bits, such
	// as "0700".
	UID, GID int
	Mode     string
}

// SidecarSpec describes one sidecar container. The same struct starts the
// git gateway, and the proxy and holder later.
type SidecarSpec struct {
	Role    string
	ID      string
	Image   string
	Network string
	// Args follow the image name. The image's entrypoint comes first.
	Args   []string
	Mounts []SidecarMount
	Tmpfs  []SidecarTmpfs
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
// Apple gets --cap-drop ALL, which ccodolo already gives the agent. It gets no
// --read-only and no --tmpfs: Apple's reference documents both, but not who
// owns a tmpfs, and the gateway runs as a user that is not root, so a root
// owned socket directory would stop it. The image makes the directory, owned
// by that user, and each sidecar is a VM of its own, which is why Apple's
// hardeningArgs leaves out the process limit as well. This is to be checked on
// a Mac: see docs/development/testing.md.
func sidecarRunArgs(rt Runtime, spec SidecarSpec) ([]string, error) {
	args := []string{"run", "-d", "--rm", "--name", spec.Name(), "--network", spec.Network}
	args = append(args, sidecarLabels(spec.Role, spec.ID)...)
	args = append(args, hardeningArgs(rt)...)
	if rt == RuntimeDocker {
		args = append(args, "--memory", sidecarMemory, "--read-only")
		for _, t := range spec.Tmpfs {
			opts := "rw,noexec,nosuid,size=1m,uid=" + strconv.Itoa(t.UID) + ",gid=" + strconv.Itoa(t.GID) + ",mode=" + t.Mode
			args = append(args, "--tmpfs", t.Path+":"+opts)
		}
	}
	for _, m := range spec.Mounts {
		pair, err := mountArg(rt, m.Host, m.Container, false)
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
	return []string{"exec", "-i", name, binary, "load"}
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
