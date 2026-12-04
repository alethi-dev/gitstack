package socket

import (
	"context"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A manifest row may name a review with no record only when the repo
// handed its number out: the break-it pass's F5, where a row naming
// R2147483647 auto-created that record, the next allocation overflowed,
// and every review create in the repo failed. A number the repo did hand
// out (a carve's first push, or a record a Postgres restore lost once
// raise-counters ran) still passes and gets its record.
func TestPushRefusesAReviewNumberNeverHandedOut(t *testing.T) {
	t.Run("postgres", func(t *testing.T) {
		tr := newTestRepo(t)
		tr.git("checkout", "-b", "feature")
		a := tr.commit("a.txt", "a")
		tr.pushBranch("feature", "refs/heads/feature")
		storetest.HandOut(t, tr.bare, "R3")
		push := func(id string) error {
			m := &manifest.Manifest{Branch: "feature", BranchTip: a,
				Reviews: []manifest.ManifestRow{{ReviewID: id, TipSHA: a}}}
			_, err := runReviewPush(t, tr.bare, Batch{
				Branch:   &Update{Old: zeroSHA, New: a, Ref: "refs/heads/feature"},
				Manifest: &Update{Old: zeroSHA, New: tr.rawManifestBlob(m), Ref: "refs/gitstack/branches/feature/manifest"},
				BranchOf: "feature",
			}, "", "")
			return err
		}
		for _, tc := range []struct{ id, want string }{
			{"R4", "review R4 was never created on this server"},
			{"R5000", "review R5000 was never created on this server"},
			{"R2147483647", "review R2147483647 is not a review this server can have"},
			{"R99999999999", "review R99999999999 is not a review this server can have"},
			{"R07", "review R07 is not a review this server can have"},
			{"R0", "review R0 is not a review this server can have"},
		} {
			if err := push(tc.id); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("push naming %s = %v, want a refusal containing %q", tc.id, err, tc.want)
			}
		}
		if err := push("R3"); err != nil {
			t.Fatalf("push naming R3, which the repo handed out: %v", err)
		}
		if _, _, err := storetest.LoadReview(context.Background(), tr.bare, "R3"); err != nil {
			t.Fatalf("R3's record after its push: %v", err)
		}
		n, err := storetest.AllocateReviewID(context.Background(), tr.bare)
		if err != nil || n != 4 {
			t.Fatalf("next review number = %d, %v; want 4", n, err)
		}
	})
}
