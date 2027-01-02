package scripts

import "testing"

// These tests catch mistakes in scripts/verify.sh that bash -n cannot, because
// nobody can run the container checks on every machine: a call that was pasted
// inside a quoted string is valid shell, and never runs. They read the script
// with scanShell (shellscan_test.go), which knows enough shell quoting not to
// be fooled by an apostrophe inside a double quoted string.

// Every function whose name ends in _checks is called, on a line of its own,
// outside a quoted string.
func TestEveryChecksFunctionIsCalled(t *testing.T) {
	sc := scanShell(readFile(t, "verify.sh"))
	if len(checksDef.FindAllString(sc.code, -1)) == 0 {
		t.Fatal("found no *_checks functions")
	}
	for _, name := range uncalledChecks(sc) {
		t.Errorf("%s is defined in verify.sh and never called outside a quoted string", name)
	}
}

// Every body given to sh -c in single quotes parses with sh -n.
func TestShellBodiesParse(t *testing.T) {
	sc := scanShell(readFile(t, "verify.sh"))
	if len(sc.cBodies) == 0 {
		t.Fatal("found no sh -c bodies")
	}
	for _, bad := range unparsedBodies(t, sc) {
		t.Errorf("a body does not parse with sh -n:\n%s", bad)
	}
}
