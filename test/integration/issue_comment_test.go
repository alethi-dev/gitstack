//go:build integration

package integration_test

import (
	"regexp"
	"strings"
	"testing"
)

// TestIssueCommentEditDelete edits and deletes a comment through the real
// CLI and server, by the id gs issue show prints.
func TestIssueCommentEditDelete(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "issue", "create", "-t", "Flaky login", "--repo", repo)
	mustGS(t, clone, "issue", "comment", "I1", "-m", "first try", "--repo", repo)
	shown := mustGS(t, clone, "issue", "show", "I1", "--repo", repo)
	m := regexp.MustCompile(`\(([0-9A-Z]{26})\):`).FindStringSubmatch(shown)
	if m == nil {
		t.Fatalf("no comment id in:\n%s", shown)
	}
	id := m[1]
	if out := mustGS(t, clone, "issue", "comment", "I1", "--edit", id, "-m", "second try", "--repo", repo); !strings.Contains(out, "edited comment "+id+" on I1") {
		t.Errorf("edit: %s", out)
	}
	if shown := mustGS(t, clone, "issue", "show", "I1", "--repo", repo); !strings.Contains(shown, "second try") || !strings.Contains(shown, id+", edited") {
		t.Errorf("after edit:\n%s", shown)
	}
	if out := mustGS(t, clone, "issue", "comment", "I1", "--delete", id, "--repo", repo); !strings.Contains(out, "deleted comment "+id) {
		t.Errorf("delete: %s", out)
	}
	if shown := mustGS(t, clone, "issue", "show", "I1", "--repo", repo); strings.Contains(shown, "second try") {
		t.Errorf("after delete:\n%s", shown)
	}
}
