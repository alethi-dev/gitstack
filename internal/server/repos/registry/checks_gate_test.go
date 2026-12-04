package registry

import (
	"context"
	"testing"
)

// Clearing a link that mirrored keeps the required-check gate on; a link
// that never mirrored (still waiting on the GitHub App) does not.
func TestClearingAMirrorKeepsTheChecksGate(t *testing.T) {
	ctx := context.Background()
	s := newGrantsTestStore(t)
	get := func() Repo {
		t.Helper()
		r, ok := s.Get(ctx, "olivia", "app")
		if !ok {
			t.Fatal("no repo")
		}
		return *r
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{Owner: "octo", Repo: "app"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{}); err != nil {
		t.Fatal(err)
	}
	if get().ChecksGateKept {
		t.Fatal("clearing a link that never mirrored kept the gate")
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{Owner: "octo", Repo: "app", RepoID: 7, InstallationID: 1, MirrorEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if get().ChecksGateKept {
		t.Fatal("a mirrored repo has the kept gate already")
	}
	if err := s.SetGitHubLink(ctx, "olivia", "app", GitHubLink{}); err != nil {
		t.Fatal(err)
	}
	if r := get(); !r.ChecksGateKept || r.GitHubLink.Owner != "" {
		t.Fatalf("after clearing a mirror: %+v", r)
	}
}
