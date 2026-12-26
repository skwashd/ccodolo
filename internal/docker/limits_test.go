package docker

import (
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
