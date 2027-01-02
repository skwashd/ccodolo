//go:build ccodolotest

package main

import "os"

// sshProgram, in a build for tests only, is the program named by
// CCODOLO_TEST_SSH. No release is built with this tag.
func sshProgram() string { return os.Getenv("CCODOLO_TEST_SSH") }
