package stackref

import "testing"

const testULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

func TestKeysAndRefsRoundTrip(t *testing.T) {
	cases := []struct {
		key, tip, manifest string
		lane               bool
	}{
		{"add-auth", "refs/heads/add-auth", "refs/gitstack/branches/add-auth/manifest", false},
		{"feat/x", "refs/heads/feat/x", "refs/gitstack/branches/feat/x/manifest", false},
		{"@" + testULID + "/fix-parser", "refs/lanes/" + testULID + "/fix-parser",
			"refs/gitstack/lanes/" + testULID + "/fix-parser/manifest", true},
		{"@" + testULID + "/a/b", "refs/lanes/" + testULID + "/a/b",
			"refs/gitstack/lanes/" + testULID + "/a/b/manifest", true},
	}
	for _, c := range cases {
		s, err := ParseKey(c.key)
		if err != nil {
			t.Fatalf("ParseKey(%q): %v", c.key, err)
		}
		if s.IsLane() != c.lane || s.Key() != c.key || IsLaneKey(c.key) != c.lane {
			t.Errorf("ParseKey(%q) = %+v (lane %v, key %q)", c.key, s, s.IsLane(), s.Key())
		}
		if s.TipRef() != c.tip || s.ManifestRef() != c.manifest {
			t.Errorf("%q refs = %q, %q; want %q, %q", c.key, s.TipRef(), s.ManifestRef(), c.tip, c.manifest)
		}
		for ref, kind := range map[string]RefKind{c.tip: TipRef, c.manifest: ManifestRef} {
			if got, k, ok, err := ParseRef(ref); err != nil || !ok || got != s || k != kind {
				t.Errorf("ParseRef(%q) = %+v, %v, %v, %v; want %+v, %v", ref, got, k, ok, err, s, kind)
			}
		}
	}
}

func TestParseKeyRejects(t *testing.T) {
	for _, bad := range []string{
		"", "-x", "a b", "_next_push_id",
		"@", "@" + testULID, "@" + testULID + "/", "@" + testULID + "/-x",
		"@not-a-ulid/x", "@01hpabcdefghjkmnpqrstvwxyz/x", // lower case is not canonical
		"@" + testULID + "x/y",
	} {
		if _, err := ParseKey(bad); err == nil {
			t.Errorf("ParseKey(%q) accepted; want error", bad)
		}
	}
	// A lane branch may use the name the owner namespace reserves: the
	// reservation is about refs/gitstack/branches/.
	if _, err := ParseKey("@" + testULID + "/_next_push_id"); err != nil {
		t.Errorf("lane branch _next_push_id refused: %v", err)
	}
}

// No lane key is a valid owner branch name, so the two can share one
// column of review data.
func TestLaneKeyIsNeverABranch(t *testing.T) {
	key := Lane(testULID, "x").Key()
	if ValidBranchName(key) == nil {
		t.Fatalf("lane key %q passes ValidBranchName; lane and owner stacks would collide", key)
	}
}

func TestParseRefMalformedLanes(t *testing.T) {
	for _, ref := range []string{
		"refs/lanes/" + testULID,
		"refs/lanes/" + testULID + "/",
		"refs/lanes/nope/x",
		"refs/lanes/" + testULID + "/-x",
		"refs/gitstack/lanes/" + testULID + "/x",
		"refs/gitstack/lanes/" + testULID + "/manifest",
		"refs/gitstack/lanes/nope/x/manifest",
	} {
		if _, _, ok, err := ParseRef(ref); !ok || err == nil {
			t.Errorf("ParseRef(%q) ok=%v err=%v; want ok and an error", ref, ok, err)
		}
	}
	for _, ref := range []string{"refs/tags/v1", "refs/gitstack/reviews/R1/patchsets/1", "refs/lanesx/y", "refs/gitstack/branches/x/other"} {
		if _, _, ok, _ := ParseRef(ref); ok {
			t.Errorf("ParseRef(%q) ok; want not a stack ref", ref)
		}
	}
}

func TestLaneOwnerOfRef(t *testing.T) {
	cases := map[string]string{
		"refs/lanes/" + testULID + "/x":                   testULID,
		"refs/gitstack/lanes/" + testULID + "/x/manifest": testULID,
		"refs/lanes/whatever/x":                           "whatever",
		"refs/gitstack/lanes/" + testULID:                 testULID,
	}
	for ref, want := range cases {
		if got, ok := LaneOwnerOfRef(ref); !ok || got != want {
			t.Errorf("LaneOwnerOfRef(%q) = %q, %v; want %q", ref, got, ok, want)
		}
	}
	for _, ref := range []string{"refs/heads/x", "refs/gitstack/branches/x/manifest", "refs/lanesx/y"} {
		if _, ok := LaneOwnerOfRef(ref); ok {
			t.Errorf("LaneOwnerOfRef(%q) ok; want not a lane ref", ref)
		}
	}
}
