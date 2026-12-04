package githubinbound_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// A PR whose head moves on GitHub gets a new patchset, fast_forward or
// force_push, and that withdraws the LGTMs given on the review, as a push
// to a native review does: an approval never carries over to content the
// reviewer has not seen (it would follow the review through an eject).
func TestMaterializeNewHeadWithdrawsLGTMs(t *testing.T) {
	for _, kind := range []string{store.PatchsetKindFastForward, store.PatchsetKindForcePush} {
		t.Run(kind, func(t *testing.T) {
			f := prFixture(t, 7)
			ctx := context.Background()
			if err := f.m.Materialize(ctx, "acme", "app", 7); err != nil {
				t.Fatalf("materialize #1: %v", err)
			}
			pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 7)
			id := pr.ReviewID
			const reviewer = "01HEEEEEEEEEEEEEEEEEEEEEEE"
			if err := store.Apply(ctx, storetest.MustOpen(t, f.bare), func(w store.Writer) error {
				return w.AppendOps(ctx, store.OpBundle{ReviewID: id, AuthorULID: reviewer, At: time.Now(), Ops: []json.RawMessage{json.RawMessage(
					`{"op":"lgtm_given","op_id":"01HV0000000000000000000L01","author":"` + reviewer + `","created_at":"2026-11-29T00:00:00Z","patchset":1}`)}})
			}); err != nil {
				t.Fatal(err)
			}
			if !activeLGTM(t, f.bare, id) {
				t.Fatal("the LGTM on the PR's review is not active")
			}
			parent := f.head
			if kind == store.PatchsetKindForcePush {
				parent = f.base
			}
			head := commitInBare(t, f.source, "refs/pull/7/head", "more.txt", "more\n", parent)
			f.st.setPRHead("acme", "app", 7, head)
			if err := f.m.Materialize(ctx, "acme", "app", 7); err != nil {
				t.Fatalf("materialize #2: %v", err)
			}
			rev, _, err := storetest.LoadReview(ctx, f.bare, id)
			if err != nil {
				t.Fatal(err)
			}
			if n := len(rev.Patchsets); n != 2 || rev.Patchsets[1].Kind != kind {
				t.Fatalf("patchsets = %+v; want a %s patchset 2", rev.Patchsets, kind)
			}
			if activeLGTM(t, f.bare, id) {
				t.Errorf("an LGTM survived the PR's %s", kind)
			}
		})
	}
}

func activeLGTM(t *testing.T, bare, id string) bool {
	t.Helper()
	lgtms, err := projection.LGTMState(context.Background(), storetest.MustOpen(t, bare), id)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lgtms {
		if l.Status == "active" {
			return true
		}
	}
	return false
}
