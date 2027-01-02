package docker

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// SidecarRef is a running sidecar container.
type SidecarRef struct {
	// ID is the session id.
	ID   string
	Name string
	// Project is the label ccodolo.project, or empty for a sidecar that was
	// started before the label, or by a program that sets none.
	Project string
}

// listSidecarsArgs lists the running containers that have role. Docker filters
// by label. Apple's `container ls` has no filter, so it prints every running
// container as JSON and the caller filters.
func listSidecarsArgs(rt Runtime, role string) []string {
	if rt == RuntimeApple {
		return []string{"ls", "--format", "json"}
	}
	return []string{"ps", "--filter", "label=" + LabelRole + "=" + role, "--filter", "status=running", "--format", "{{.Names}}\t{{.Label \"" + LabelProject + "\"}}"}
}

// parseSidecarList reads the output of listSidecarsArgs. A name that is not a
// sidecar name of the role is left out, so nothing else is ever sent a command.
func parseSidecarList(rt Runtime, role string, out []byte) ([]SidecarRef, error) {
	prefix := SidecarName(role, "")
	type named struct{ name, project string }
	var names []named
	if rt == RuntimeApple {
		var all []appleContainer
		if err := json.Unmarshal(out, &all); err != nil {
			return nil, fmt.Errorf("reading the list of containers: %w", err)
		}
		for _, c := range all {
			if c.Configuration.Labels[LabelRole] == role && strings.EqualFold(c.Status.State, "running") {
				names = append(names, named{c.Configuration.ID, c.Configuration.Labels[LabelProject]})
			}
		}
	} else {
		for _, line := range strings.Split(string(out), "\n") {
			name, project, _ := strings.Cut(strings.TrimSpace(line), "\t")
			if name = strings.TrimSpace(name); name != "" {
				names = append(names, named{name, strings.TrimSpace(project)})
			}
		}
	}
	var refs []SidecarRef
	for _, n := range names {
		id, ok := strings.CutPrefix(n.name, prefix)
		if !ok || !validSessionID(id) {
			continue
		}
		refs = append(refs, SidecarRef{ID: id, Name: n.name, Project: n.project})
	}
	return refs, nil
}

// validSessionID is true for the eight hex digits of NewSessionID.
func validSessionID(id string) bool {
	if len(id) != 8 {
		return false
	}
	for _, c := range id {
		hex := c >= '0' && c <= '9' || c >= 'a' && c <= 'f'
		if !hex {
			return false
		}
	}
	return true
}

// RunningSidecars lists the running sidecars with role (RoleProxy, for one),
// found by the label ccodolo.role that every sidecar has.
func (b Backend) RunningSidecars(ctx context.Context, role string) ([]SidecarRef, error) {
	out, err := b.call(ctx, listSidecarsArgs(b.Runtime, role), nil)
	if err != nil {
		return nil, err
	}
	return parseSidecarList(b.Runtime, role, out)
}

// reloadExecArgs runs the sidecar's reload command, which reads the policy
// from standard input: nothing is in argv. Like load, it is not run as the
// agent's user.
func reloadExecArgs(_ Runtime, name, binary string) []string {
	return execArgs(ExecTarget{}, []string{"-i"}, name, binary, "reload")
}

// statusExecArgs runs the sidecar's status command, which takes no input.
func statusExecArgs(_ Runtime, name, binary string) []string {
	return execArgs(ExecTarget{}, nil, name, binary, "status")
}

// Reload sends doc to the running sidecar's reload command on standard input
// and returns its reply. It is tried once: a refusal is the answer, and the
// error holds the sidecar's own message.
func (b Backend) Reload(ctx context.Context, name, binary string, doc []byte) ([]byte, error) {
	return b.call(ctx, reloadExecArgs(b.Runtime, name, binary), doc)
}

// SidecarStatus runs the sidecar's status command and returns its reply.
func (b Backend) SidecarStatus(ctx context.Context, name, binary string) ([]byte, error) {
	return b.call(ctx, statusExecArgs(b.Runtime, name, binary), nil)
}

// SidecarRunning reports whether the sidecar with role for session id is
// running, from its state: a session whose proxy has stopped is still running as
// far as the agent's container goes, and has no web access.
func (b Backend) SidecarRunning(ctx context.Context, role, id string) (bool, error) {
	st, err := b.inspectState(ctx, SidecarName(role, id))
	if err != nil {
		return false, err
	}
	return st.Running, nil
}
