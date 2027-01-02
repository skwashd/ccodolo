package secrets

import (
	"context"
	"errors"
	"fmt"
)

// SecretResolver is an optional second interface for a Provider. It reads one
// secret by reference, such as "op://vault/item/field", where Fetch reads a
// set of variables. A provider that cannot do this leaves it out.
type SecretResolver interface {
	// ResolveSecret returns the value the reference names. The value is a
	// string because the provider's SDK gives one, so the caller cannot clear
	// it from memory. It must never be put in an error.
	ResolveSecret(ctx context.Context, ref string) (string, error)
}

// ResolveSecret reads one secret from the named provider, with the same wait
// as Resolve: the call ends on a timeout or Ctrl+C even if the provider is
// stuck on an approval prompt it never shows. The context carries the
// deadline, as it does for Resolve.
//
// A provider that is not compiled into this build gives the Lookup error, which
// names the build to install.
func ResolveSecret(ctx context.Context, provider, ref string) (string, error) {
	p, err := Lookup(provider)
	if err != nil {
		return "", err
	}
	r, ok := p.(SecretResolver)
	if !ok {
		return "", fmt.Errorf("the %s provider cannot read a single secret", provider)
	}

	type result struct {
		value string
		err   error
	}
	// Buffered, so an abandoned call can still send and finish.
	done := make(chan result, 1)
	go func() {
		v, err := r.ResolveSecret(ctx, ref)
		done <- result{v, err}
	}()

	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return "", fmt.Errorf("timed out; if %s showed an approval prompt, it was not answered in time", provider)
		}
		return "", errors.New("cancelled")
	case r := <-done:
		return r.value, r.err
	}
}
