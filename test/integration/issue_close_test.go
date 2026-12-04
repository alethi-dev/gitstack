//go:build integration

package integration_test

import (
	"strings"
	"testing"
)

// TestIssueCloseReasons closes issues through the real CLI and server
// with each reason: a duplicate names the issue it repeats, which a
// duplicate needs and which no other reason takes, and not-planned
// closes as such.
func TestIssueCloseReasons(t *testing.T) {
	t.Parallel()
	repo, clone := newRepoAndClone(t)
	mustGS(t, clone, "issue", "create", "-t", "Conversions drift by a cent", "--repo", repo)
	mustGS(t, clone, "issue", "create", "-t", "Partial refunds round the wrong way", "--repo", repo)

	if out, err := runGS(clone, "issue", "close", "I2", "--reason", "duplicate", "--repo", repo); err == nil || !strings.Contains(out, "--duplicate-of") {
		t.Errorf("duplicate without --duplicate-of = %v:\n%s", err, out)
	}
	if out, err := runGS(clone, "issue", "close", "I2", "--reason", "not-planned", "--duplicate-of", "I1", "--repo", repo); err == nil {
		t.Errorf("not-planned with --duplicate-of closed:\n%s", out)
	}
	if out, err := runGS(clone, "issue", "close", "I2", "--duplicate-of", "I2", "--repo", repo); err == nil || !strings.Contains(out, "duplicate of itself") {
		t.Errorf("a duplicate of itself = %v:\n%s", err, out)
	}
	out := mustGS(t, clone, "issue", "close", "I2", "--duplicate-of", "I1", "--repo", repo)
	if !strings.Contains(out, "closed I2 Partial refunds round the wrong way as a duplicate of I1") {
		t.Errorf("close as duplicate: %s", out)
	}
	if out := mustGS(t, clone, "issue", "list", "--state", "closed", "--repo", repo); !strings.Contains(out, "duplicate of I1") {
		t.Errorf("closed list: %s", out)
	}
	if out := mustGS(t, clone, "issue", "close", "I1", "--reason", "not-planned", "--repo", repo); !strings.Contains(out, "closed as not planned I1") {
		t.Errorf("close as not planned: %s", out)
	}
}
