//go:build !linux

package main

import (
	"fmt"
	"os"
)

// The program runs in Linux containers. This file lets the other platforms
// build and vet the whole module.
func main() {
	fmt.Fprintln(os.Stderr, "ccodolo-agent runs on Linux only")
	os.Exit(1)
}
