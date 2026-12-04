package refs

import "testing"

func TestStackKeyRefs(t *testing.T) {
	for key, want := range map[string][2]string{
		"feat/x": {"refs/heads/feat/x", "refs/gitstack/branches/feat/x/manifest"},
		"@" + testULID + "/fix": {"refs/lanes/" + testULID + "/fix",
			"refs/gitstack/lanes/" + testULID + "/fix/manifest"},
	} {
		if got := StackTipRef(key); got != want[0] {
			t.Errorf("StackTipRef(%q) = %q; want %q", key, got, want[0])
		}
		if got, err := ManifestRef(key); err != nil || got != want[1] {
			t.Errorf("ManifestRef(%q) = %q, %v; want %q", key, got, err, want[1])
		}
	}
}

func TestValidStackKeyRejects(t *testing.T) {
	for _, bad := range []string{"", "-x", "_next_push_id", "@", "@" + testULID, "@not-a-ulid/x"} {
		if err := ValidStackKey(bad); err == nil {
			t.Errorf("ValidStackKey(%q) accepted; want error", bad)
		}
	}
}

// StackTipRef maps an owner branch exactly as "refs/heads/"+branch did:
// the caller's own name checks stand, and a branch imported with an odd
// name stays reachable.
func TestStackTipRefOwnerBranchUnchanged(t *testing.T) {
	for _, b := range []string{"main", "feat/x", "weird+name", "_next_push_id"} {
		if got := StackTipRef(b); got != "refs/heads/"+b {
			t.Errorf("StackTipRef(%q) = %q; want refs/heads/%s", b, got, b)
		}
	}
}

func TestManifestBranch(t *testing.T) {
	for key, want := range map[string]string{"main": "main", "feat/x": "feat/x", LaneStack(testULID, "fix").Key(): "fix", "@bad": "@bad"} {
		if got := ManifestBranch(key); got != want {
			t.Errorf("ManifestBranch(%q) = %q; want %q", key, got, want)
		}
	}
}
