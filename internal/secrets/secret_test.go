package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// secretProvider is a provider that can read one secret.
type secretProvider struct {
	value   string
	err     error
	release chan struct{} // when set, ResolveSecret waits on it, ignoring ctx
}

func (secretProvider) Fetch(context.Context, string) ([]Var, error) { return nil, nil }

func (p secretProvider) ResolveSecret(context.Context, string) (string, error) {
	if p.release != nil {
		<-p.release
	}
	return p.value, p.err
}

func TestResolveSecret(t *testing.T) {
	useProviders(t, nil, map[string]Provider{"fake": secretProvider{value: "the value"}})
	got, err := ResolveSecret(context.Background(), "fake", "op://v/i/f")
	if err != nil || got != "the value" {
		t.Errorf("ResolveSecret = %q, %v", got, err)
	}
}

func TestResolveSecretProviderError(t *testing.T) {
	boom := errors.New("boom")
	useProviders(t, nil, map[string]Provider{"fake": secretProvider{err: boom}})
	if _, err := ResolveSecret(context.Background(), "fake", "x"); !errors.Is(err, boom) {
		t.Errorf("error = %v, want the provider's", err)
	}
}

func TestResolveSecretNotCompiledIn(t *testing.T) {
	useProviders(t, map[string]string{"1password": "ccodolo-1password"}, nil)
	_, err := ResolveSecret(context.Background(), "1password", "op://v/i/f")
	if err == nil || !strings.Contains(err.Error(), "install the ccodolo-1password build") {
		t.Errorf("error = %v, want the not-compiled-in message", err)
	}
}

func TestResolveSecretProviderWithoutIt(t *testing.T) {
	useProviders(t, nil, map[string]Provider{"block": blockingProvider{make(chan struct{})}})
	if _, err := ResolveSecret(context.Background(), "block", "x"); err == nil {
		t.Error("expected an error from a provider that cannot read one secret")
	}
}

func TestResolveSecretReturnsWhenContextEnds(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	useProviders(t, nil, map[string]Provider{"stuck": secretProvider{release: release}})

	run := func(ctx context.Context) error {
		done := make(chan error, 1)
		go func() {
			_, err := ResolveSecret(ctx, "stuck", "x")
			done <- err
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			t.Fatal("ResolveSecret did not return after its context ended")
			return nil
		}
	}

	t.Run("timeout", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := run(ctx); err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Errorf("error = %v, want a timeout", err)
		}
	})
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		if err := run(ctx); err == nil || err.Error() != "cancelled" {
			t.Errorf("error = %v, want cancelled", err)
		}
	})
}
