package server

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
)

// TestReviewDepsNilOrgMembers pins that reviewDeps tolerates Options
// without an OrgMembers store (it is documented optional): no panic,
// and the deps carry a nil OrgMembershipsFor meaning "no org grants".
func TestReviewDepsNilOrgMembers(t *testing.T) {
	t.Parallel()
	s := &Server{opts: Options{RepoRoot: "/nonexistent", Settings: local.New("/nonexistent")}}
	deps := s.reviewDeps()
	if deps.OrgMembershipsFor != nil {
		t.Errorf("OrgMembershipsFor = non-nil; want nil when Options.OrgMembers is nil")
	}
	// Reviews are read through the git side, never under a root the app
	// holds.
	if deps.RepoRoot != "" {
		t.Errorf("RepoRoot = %q; want no root", deps.RepoRoot)
	}
}
