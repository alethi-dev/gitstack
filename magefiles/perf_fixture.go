//go:build mage

package main

import (
	"context"

	"github.com/pkg/errors"
)

// errFixtureOnVolume is why `mage sandbox fixture` refuses, as
// cmd/sandboxperf fixture does: the fixture is written on the volume,
// which the storage core, the only storage, never reads.
var errFixtureOnVolume = errors.New("the fixture is written on the volume, which the storage core, the only storage, " +
	"never reads; it waits until cmd/sandboxperf fixture writes through the core")

// sandboxFixture is `mage sandbox fixture`: dev/fixture, a repo shaped
// like GitStack's own in production, for `mage sandbox perf --repo
// fixture` (cmd/sandboxperf/fixture.go). cmd/sandboxperf fixture writes
// it on the volume, which the storage core never reads, and refuses
// under the core; so does this target, before it does any work.
func sandboxFixture(_ context.Context, _ string, _ Profile, _ []string) error {
	return errFixtureOnVolume
}
