package gitrules

import "strings"

// GitEmail returns the address git writes into a commit when user.email is
// email. Git strips the bytes it calls crud from both ends (a byte of value 32
// or less, and , : ; < > " \ '), and takes < and > out of the middle. A dot, a
// hyphen and a quote of another kind are kept. The gateway compares the
// address in a commit with email byte for byte, so an email that differs from
// GitEmail(email) would have every commit refused. A test compares this with
// real git.
func GitEmail(email string) string {
	crud := func(c byte) bool { return c <= ' ' || strings.IndexByte(",:;<>\"\\'", c) >= 0 }
	s := email
	for len(s) > 0 && crud(s[0]) {
		s = s[1:]
	}
	for len(s) > 0 && crud(s[len(s)-1]) {
		s = s[:len(s)-1]
	}
	return strings.NewReplacer("<", "", ">", "").Replace(s)
}

// EmailProblem says what to remove from email so that git writes it as it is,
// or "" when it is fine. It never quotes the address back.
func EmailProblem(email string) string {
	if GitEmail(email) == email {
		return ""
	}
	return "git would write it differently: remove any space or control character, and any of , : ; < > \" \\ ' at its start or end, and any < or > in it"
}
