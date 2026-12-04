package githubapp

import (
	"context"
	"strings"
	"testing"
)

func TestIsCIRef(t *testing.T) {
	for ref, want := range map[string]bool{
		"refs/heads/gitstack/ci/R7":   true,
		"refs/heads/gitstack/ci":      true,
		"refs/heads/gitstack/cider":   false,
		"refs/heads/gitstack-ci/R7":   false,
		"refs/heads/main":             false,
		"refs/gitstack/ci/R7":         false,
		"refs/tags/gitstack/ci/R7":    false,
		CIMirrorRef("R908"):           true,
		"refs/heads/feat/gitstack/ci": false,
	} {
		if got := IsCIRef(ref); got != want {
			t.Errorf("IsCIRef(%q) = %v; want %v", ref, got, want)
		}
	}
	if got := CIMirrorRef("R908"); got != "refs/heads/gitstack/ci/R908" {
		t.Errorf("CIMirrorRef = %q", got)
	}
}

// A CI branch push and its deletion reach the mirror but never write a
// per-ref status row: the branch has no forge counterpart, so a row would be
// a phantom branch to mirror health and to the retry sweeps.
func TestMirrorCIBranchRecordsNoRefStatus(t *testing.T) {
	m, rec, source, target, base := leaseRepo(t)
	tip := commitChildOn(t, source, base, "mid-stack review")
	ref := CIMirrorRef("R7")

	if err := mirrorSync(t, m, rec, RefUpdate{New: tip, Ref: ref}); err != nil {
		t.Fatalf("CI push failed: %v", err)
	}
	if got := strings.TrimSpace(gitCapture(t, target, "rev-parse", ref)); got != tip {
		t.Fatalf("mirror %s = %s; want %s", ref, got, tip)
	}
	rows, err := m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.Ref == ref {
			t.Errorf("CI branch wrote a status row: %+v", r)
		}
	}

	if err := mirrorSync(t, m, rec, RefUpdate{New: ZeroSHA, Ref: ref}); err != nil {
		t.Fatalf("CI delete failed: %v", err)
	}
	if out := gitCapture(t, target, "for-each-ref", ref); strings.TrimSpace(out) != "" {
		t.Errorf("CI branch still on mirror: %s", out)
	}
	// the resync must not treat the (row-less) CI branch as anything to fix.
	if _, err := runResync(m, rec); err != nil {
		t.Fatalf("resync: %v", err)
	}
	rows, _ = m.Repos.ListGitHubMirrorRefStatus(context.Background(), "dev", "repo")
	for _, r := range rows {
		if IsCIRef(r.Ref) {
			t.Errorf("status row for CI ref after the resync: %+v", r)
		}
	}
}
