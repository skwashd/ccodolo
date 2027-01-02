package main

import (
	"context"
	"fmt"

	"github.com/skwashd/ccodolo/internal/netproof"
)

// runProof makes the network proof when the container was started with
// netproof.EnvVar, and does nothing when it was not. lookup is os.LookupEnv, and
// prover turns the network's first address into the Prover.
//
// The agent cannot skip this. It runs in hold, which runs from
// ccodolo-startup, the first thing the container does, before session.sh and so
// before the agent exists. hold replaces itself with the command only when this
// returns nil. A variable that is set and does not hold an address fails the
// proof, and so does an empty one: "set" is what turns the proof on, and only a
// launch without [network] leaves it unset.
func runProof(ctx context.Context, lookup func(string) (string, bool), prover func(first string, targets []string) netproof.Prover) error {
	v, ok := lookup(netproof.EnvVar)
	if !ok {
		return nil
	}
	first, err := netproof.ParseFirst(v)
	if err != nil {
		return err
	}
	// The public addresses come from the launch, which left out every address that it
	// put on the loopback interface. Without them the proof does not guess.
	tv, ok := lookup(netproof.TargetsEnvVar)
	if !ok {
		return fmt.Errorf("%s is set and %s is not", netproof.EnvVar, netproof.TargetsEnvVar)
	}
	targets, err := netproof.ParseTargets(tv)
	if err != nil {
		return err
	}
	if err := prover(first, targets).Run(ctx); err != nil {
		return err
	}
	return nil
}
