package netpolicy

import (
	"fmt"
	"strconv"
	"strings"
)

// DeniedHeader is the header of a refusal that carries its Code.
const DeniedHeader = "X-Ccodolo-Denied"

// RefusalStatus is the HTTP status of a refusal.
const RefusalStatus = 403

// hintTarget is what to give `ccodolo net allow` for the host and port of a
// decision: the host for the web ports, and "host:port" for another.
func (d Decision) hintTarget() string {
	if d.Port == 0 || d.Port == 443 || d.Port == 80 {
		return d.Host
	}
	return d.Host + ":" + strconv.Itoa(d.Port)
}

// Message is the text of a refusal, for the agent to read. It repeats no text
// of the request except the host that was checked, which is in the form
// NormalizeHost returns. It names `ccodolo net allow` only when that command
// would let the request pass. project is the name of the project, from the
// settings of the proxy and never from a request.
//
// It returns "" for a decision that allows.
func (d Decision) Message(project string) string {
	if d.Allow {
		return ""
	}
	name := d.Host
	if name == "" {
		name = "this host"
	}
	const noRoute = " Do not try another route."
	var sb strings.Builder
	sb.WriteString("ccodolo: ")
	switch d.Code {
	case CodeNotAllowed:
		fmt.Fprintf(&sb, "%s is not allowed for this project.%s", name, noRoute)
	case CodeJudgeUnavailable:
		fmt.Fprintf(&sb, "%s is not allowed for this project, and the judge was not asked.%s", name, noRoute)
	case CodeJudgeRefused:
		fmt.Fprintf(&sb, "the judge of this project looked at that request to %s and refused it: it does not fit the purpose of the project, or it may carry private data. Ask the user to add %s to allow if it should pass.%s", name, name, noRoute)
	case CodeJudgeFailed:
		fmt.Fprintf(&sb, "the judge of this project did not answer for that request to %s, so it was refused. It may pass if you try again later.%s", name, noRoute)
	case CodeJudgeTooLong:
		fmt.Fprintf(&sb, "that request to %s is longer than the judge of this project is shown (a body over %d KB, or a long URL or header), so it was refused without asking.%s", name, JudgeBodyShown>>10, noRoute)
	case CodeBudget:
		what := "what the agent may send to hosts that are not in allow, in all of them together"
		if d.Rule == ScopeDomain {
			what = "what the agent may send to " + name + " and the other hosts of its domain, which are not in allow"
		}
		fmt.Fprintf(&sb, "this project has used up %s. The limit is on the text the agent writes: paths, queries, bodies and unusual headers.%s", what, noRoute)
	case CodeStream:
		fmt.Fprintf(&sb, "that request to %s asks for a stream (a WebSocket or another protocol upgrade, or a tunnel), and what is sent on a stream cannot be counted, so it is refused to a host that is not in allow. Add %s to allow if the project needs it.%s", name, name, noRoute)
	case CodeHeaders:
		fmt.Fprintf(&sb, "that request to %s has more header lines, or more header bytes, than any normal client sends, so it was refused.%s", name, noRoute)
	case CodeDenied:
		fmt.Fprintf(&sb, "%s is denied for this project.%s", name, noRoute)
	case CodeListedSite:
		fmt.Fprintf(&sb, "that request to %s matches a list of bad sites that this project uses, so it was refused.%s", name, noRoute)
	case CodeListedRepository:
		fmt.Fprintf(&sb, "that repository on %s is on a list of bad repositories that this project uses, and is refused, even where its [git] settings would allow it.%s", name, noRoute)
	case CodeIPAddress:
		fmt.Fprintf(&sb, "%s is an IP address. Only names can be inspected.%s", name, noRoute)
	case CodeDNSOverHTTPS:
		fmt.Fprintf(&sb, "DNS over HTTPS is not allowed.%s", noRoute)
	case CodePort:
		if d.Port != 0 {
			fmt.Fprintf(&sb, "port %d on %s is not allowed for this project.%s", d.Port, name, noRoute)
		} else {
			fmt.Fprintf(&sb, "that port is not allowed.%s", noRoute)
		}
	case CodePlainHTTP:
		fmt.Fprintf(&sb, "plain HTTP to %s is limited to GET and HEAD with no credential, cookie or body. Use https.%s", name, noRoute)
	case CodeGitRepository:
		verb := "fetch"
		if d.Push {
			verb = "push to"
		}
		fmt.Fprintf(&sb, "this project may not %s that repository on %s. Its [git] settings list the repositories it may use.%s", verb, name, noRoute)
	case CodeGitRequest:
		fmt.Fprintf(&sb, "that Git request on %s could not be checked against the repositories this project may use.%s", name, noRoute)
	case CodeBodyCut:
		fmt.Fprintf(&sb, "that request to %s is too large to check, and %s is not in allow.%s", name, name, noRoute)
	case CodePrivateAddress:
		fmt.Fprintf(&sb, "%s leads to the address of a private host that this project listed under another name.%s", name, noRoute)
	case CodeBodyUnreadable:
		fmt.Fprintf(&sb, "that request to %s has a body in a coding that this proxy cannot read, or that did not unpack, so it could not be checked for secrets, and %s is not in allow.%s", name, name, noRoute)
	case CodeBodyTooLarge:
		fmt.Fprintf(&sb, "that request to %s has a body that this proxy cannot send on whole, so it was refused and not cut short.%s", name, noRoute)
	case CodeLookupFailed:
		fmt.Fprintf(&sb, "%s could not be looked up, so the request was refused. This is a DNS problem and not the policy of this project. It may pass if you try again.", name)
	case CodeSecretLeak:
		fmt.Fprintf(&sb, "that request to %s carries a secret in a place it does not belong, so it was refused. This is logged as a likely leak.%s", name, noRoute)
	case CodeSecretHost:
		fmt.Fprintf(&sb, "that request to %s carries the value of %s, which this project passed in with passthrough_vars or [secrets], and %s is not in allow for this project.%s", name, d.secretNames(), name, noRoute)
	case CodePinned:
		fmt.Fprintf(&sb, "%s takes the credential that this project gave the agent, and no other. A request with its own key, token or cookie was refused. Send the request with no credential, or with the one the agent was given.%s", name, noRoute)
	case CodeHostMismatch:
		fmt.Fprintf(&sb, "that request names more than one host, so it was refused.%s", noRoute)
	case CodeBadRequest:
		fmt.Fprintf(&sb, "that request could not be read, so it was refused.%s", noRoute)
	case CodeTimeout:
		fmt.Fprintf(&sb, "the check took too long, so the request was refused.%s", noRoute)
	default:
		fmt.Fprintf(&sb, "the request was refused.%s", noRoute)
	}
	if d.Hint && d.Host != "" {
		sb.WriteString("\nAsk the user to run: ccodolo net allow")
		if project != "" && safeProject(project) {
			sb.WriteString(" --project " + project)
		}
		sb.WriteString(" " + d.hintTarget())
	}
	sb.WriteString("\n")
	return sb.String()
}

// safeProject reports whether a project name can go in the command line of the
// refusal as it is. Anything else is left out, so that the line is always one
// that a person can run.
func safeProject(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

// secretNames is the variables that a refusal for a secret is about, for the text
// of the refusal. They are names from the user's own config, never values.
func (d Decision) secretNames() string {
	if d.Secret == "" {
		return "a variable"
	}
	return strings.ReplaceAll(d.Secret, ",", " and ")
}
