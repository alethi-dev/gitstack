package repo

import "testing"

// An imported branch named like a lane key is dropped with the other
// foreign refs.
func TestImportDropsLaneShapedBranches(t *testing.T) {
	for ref, kept := range map[string]bool{"refs/heads/main": true, "refs/tags/v1": true, "refs/heads/@01HPABCDEFGHJKMNPQRSTVWXYZ/x": false, "refs/heads/@x": false} {
		if got := keptImportedRef(ref); got != kept {
			t.Errorf("keptImportedRef(%q) = %v; want %v", ref, got, kept)
		}
	}
}
