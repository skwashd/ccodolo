package docker

import (
	"slices"
	"testing"

	"github.com/skwashd/ccodolo/internal/config"
)

func TestDefaultCPUsFor(t *testing.T) {
	for info, want := range map[string]int{
		"8 true\n":  2,
		"2 true\n":  2,
		"1 true\n":  1, // docker refuses more CPUs than it has
		"8 false\n": 0, // docker refuses any limit
		"":          2,
		"0 true":    2,
		"nonsense":  2,
	} {
		if got := defaultCPUsFor(info); got != want {
			t.Errorf("defaultCPUsFor(%q) = %d, want %d", info, got, want)
		}
	}
}

func TestCPULimitConfiguredWins(t *testing.T) {
	six := 6
	for _, rt := range []Runtime{RuntimeDocker, RuntimeApple} {
		if got := CPULimit(rt, &config.Config{CPUs: &six}, t.Output()); got != 6 {
			t.Errorf("%s: got %d, want 6", rt, got)
		}
	}
	if got := CPULimit(RuntimeApple, &config.Config{}, t.Output()); got != defaultCPUs {
		t.Errorf("apple default: got %d, want %d", got, defaultCPUs)
	}
}

func TestPortArgsBindLoopback(t *testing.T) {
	got, err := portArgs(&config.Config{Ports: []string{"1234", "1235:1234"}})
	want := []string{"--publish", "127.0.0.1:1234:1234", "--publish", "127.0.0.1:1235:1234"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %q, %v; want %q", got, err, want)
	}
	if _, err := portArgs(&config.Config{Ports: []string{"0.0.0.0:1:1"}}); err == nil {
		t.Error("an address must be an error")
	}
}
