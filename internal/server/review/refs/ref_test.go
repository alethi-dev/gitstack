package refs

import (
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

const testULID = "01HPABCDEFGHJKMNPQRSTVWXYZ"

func TestPatchsetRef(t *testing.T) {
	got, err := PatchsetRef("R7", 3)
	if err != nil {
		t.Fatal(err)
	}
	if got != "refs/gitstack/reviews/R7/patchsets/3" {
		t.Errorf("PatchsetRef = %q", got)
	}
	if _, err := PatchsetRef("R7", 0); err == nil {
		t.Errorf("PatchsetRef num=0 accepted; want error")
	}
	if _, err := PatchsetRef("R7", -1); err == nil {
		t.Errorf("PatchsetRef num=-1 accepted; want error")
	}
}

func TestManifestRef(t *testing.T) {
	got, err := ManifestRef("add-auth")
	if err != nil {
		t.Fatal(err)
	}
	if got != "refs/gitstack/branches/add-auth/manifest" {
		t.Errorf("ManifestRef = %q", got)
	}
	for _, bad := range []string{"", "a b", "a~b", "_next_push_id"} {
		if _, err := ManifestRef(bad); err == nil {
			t.Errorf("ManifestRef(%q) accepted; want error", bad)
		}
	}
}

func TestSystemULID(t *testing.T) {
	if len(SystemULID) != 26 {
		t.Errorf("SystemULID len = %d; want 26", len(SystemULID))
	}
	if !ulid.Valid(SystemULID) {
		t.Errorf("SystemULID %q must satisfy ulid.Valid", SystemULID)
	}
}

func TestValidBranchNameRejectsLeadingDash(t *testing.T) {
	for _, bad := range []string{"", "-x", "--exec=x", "-", "a b", "a~b"} {
		if err := ValidBranchName(bad); err == nil {
			t.Errorf("ValidBranchName(%q) accepted; want error", bad)
		}
		if _, err := ManifestRef(bad); err == nil {
			t.Errorf("ManifestRef(%q) accepted; want error", bad)
		}
	}
	for _, ok := range []string{"main", "feat-x", "feat/-x", "a-", "_x", "v1.2"} {
		if err := ValidBranchName(ok); err != nil {
			t.Errorf("ValidBranchName(%q) = %v; want nil", ok, err)
		}
	}
}

// TestBranchNameRulesMatchManifest pins the server ref validator and the
// manifest branch regex to the same accept/reject set, so a name that one
// side refuses can never be accepted by the other.
func TestBranchNameRulesMatchManifest(t *testing.T) {
	names := []string{"", "-x", "--exec=x", "-", "a b", "a~b", "main", "feat-x", "feat/-x", "a-", "_x", "v1.2", "refs/heads/x"}
	for _, name := range names {
		refsOK := ValidBranchName(name) == nil
		manifestOK := (&manifest.Manifest{Branch: name}).Validate() == nil
		if refsOK != manifestOK {
			t.Errorf("branch %q: refs.ValidBranchName ok=%v, manifest.Validate ok=%v; want agreement", name, refsOK, manifestOK)
		}
	}
}
