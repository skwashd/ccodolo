package logline

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Describe is one line of text for a line of the log, for `ccodolo net log` and
// the dashboard. It starts with what happened and to what, and ends with the
// decision and the reason. Every field is cleaned again here, so a Line that
// was made some other way cannot put a control character on a screen. A likely
// leak starts with "LEAK", so it stands out where there is no colour.
func (l Line) Describe() string {
	l.Sanitize()
	var b strings.Builder
	if l.Leak() {
		b.WriteString("LEAK ")
	}
	switch l.Kind {
	case KindDecision, KindTCP:
		b.WriteString(l.target())
		switch {
		case l.Decision == "":
		case l.Refused():
			b.WriteString("  refused")
		default:
			b.WriteString("  " + l.Decision)
		}
		if why := firstNonEmpty(l.Code, l.Reason); why != "" {
			b.WriteString("  " + why)
		}
		if l.Secret != "" {
			b.WriteString("  (" + l.Secret + ")")
		}
		if l.Judged || l.JudgeScore > 0 {
			fmt.Fprintf(&b, "  (judge %.2f)", l.JudgeScore)
		}
		switch {
		case l.BodyUnreadable:
			b.WriteString("  (body in a coding that is not read)")
		case l.Inspected == InspectedPart:
			b.WriteString("  (part)")
		}
		if n := l.Times(); n > 1 || l.Repeat {
			b.WriteString("  x" + strconv.Itoa(n))
			if l.Repeat {
				b.WriteString(" more")
			}
		}
	case KindBudget:
		b.WriteString("[budget] " + firstNonEmpty(l.Host, "all unknown hosts"))
		fmt.Fprintf(&b, "  %d bytes counted, %d requests, %d refused", l.Counted, l.Requests, l.Rejected)
	default:
		b.WriteString("[" + firstNonEmpty(l.Kind, "event") + "]")
		for _, s := range []string{l.Level, l.Host, l.Msg, l.Error} {
			if s != "" {
				b.WriteString(" " + s)
			}
		}
	}
	return b.String()
}

// target is what a request was for: the method, the host and port and the path.
func (l Line) target() string {
	var b strings.Builder
	action := l.Action
	switch action {
	case ActionHTTP, "":
		if l.Method != "" {
			b.WriteString(l.Method + " ")
		}
	default:
		b.WriteString(action + " ")
	}
	b.WriteString(l.Host)
	if l.Port != 0 {
		b.WriteString(":" + strconv.Itoa(l.Port))
	}
	b.WriteString(l.Path)
	if l.Repository != "" {
		b.WriteString(" " + l.Repository)
	}
	if l.SignKind != "" {
		b.WriteString(" " + l.SignKind)
	}
	return b.String()
}

func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

// Clock is the time of the line for a person: the time of day, and the date as
// well when it is not the day of now, in the zone of now.
func (l Line) Clock(now time.Time) string {
	t := l.Parsed()
	if t.IsZero() {
		return strings.Repeat("?", 8)
	}
	t = t.In(now.Location())
	if y1, m1, d1 := t.Date(); y1 == now.Year() && m1 == now.Month() && d1 == now.Day() {
		return t.Format("15:04:05")
	}
	return t.Format("2006-01-02 15:04:05")
}

// Row is Clock and Describe, with the session when it is not empty.
func (l Line) Row(now time.Time, withSession bool) string {
	s := fmt.Sprintf("%s  %s", l.Clock(now), l.Describe())
	if withSession && l.Session != "" {
		s += "  [" + l.Session + "]"
	}
	return s
}
