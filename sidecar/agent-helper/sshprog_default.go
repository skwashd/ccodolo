//go:build !ccodolotest

package main

// sshProgram is the ssh that carries the text to the gateway. It is a fixed
// absolute path, so nothing in the environment can redirect it. The build
// tag ccodolotest, which only the tests use, reads it from the environment
// instead: see sshprog_test_tag.go.
func sshProgram() string { return "/usr/bin/ssh" }
