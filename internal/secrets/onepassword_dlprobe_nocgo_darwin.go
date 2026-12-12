//go:build secrets_1password && darwin && !cgo

package secrets

// probeLibraryLoad cannot call dlopen without cgo. A build without cgo never
// gets this far anyway: the SDK refuses desktop-app mode with "requires CGO".
func probeLibraryLoad(string) string { return "" }
