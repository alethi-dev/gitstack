package connect_test

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/connect/webhook"
)

// TestKindsAreTheConnectors keeps checks.Kinds, the kinds a policy name
// may be pinned to, the same as the CI connectors that ship.
func TestKindsAreTheConnectors(t *testing.T) {
	var kinds []string
	for _, ci := range []connect.CI{githubactions.CI{}, buildkite.CI{}, webhook.CI{}} {
		kinds = append(kinds, ci.Kind())
	}
	want := slices.Clone(checks.Kinds)
	slices.Sort(kinds)
	slices.Sort(want)
	if !slices.Equal(kinds, want) {
		t.Fatalf("connector kinds %v, checks.Kinds %v", kinds, want)
	}
}
