package reviewdb

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestManyRepoReads pins the reads over many repos (manyrepos.go) to each
// repo's own: the open records, the stack descriptions and the summaries
// of two repos, read together, are what each repo's handle reads.
func TestManyRepoReads(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	type repo struct {
		key string
		h   *store.Handle
	}
	var repos []repo
	for i := range 2 {
		b, key := newRepo(t)
		h := store.NewHandle(b)
		author := ulid.Make().String()
		if err := store.Apply(ctx, h, func(w store.Writer) error {
			for n, status := range []string{store.StatusOpen, store.StatusLanded, store.StatusOpen} {
				id := fmt.Sprintf("R%d", n+1)
				if _, err := w.SaveReview(ctx, &store.Review{ReviewID: id, Repo: "app", BranchName: "feat", Status: status,
					AuthorULID: author, DefaultMergeKind: store.MergeKindSquash, CreatedAt: "2026-10-20T10:00:00Z"}, ""); err != nil {
					return err
				}
			}
			if i == 0 {
				if _, err := w.SaveBranchDescription(ctx, &store.BranchDescription{Branch: "feat", Description: "why", UpdatedAt: "2026-10-20T10:00:00Z"}, ""); err != nil {
					return err
				}
			}
			op, _ := json.Marshal(map[string]any{"op": "lgtm_given", "op_id": ulid.Make().String(), "patchset": 1})
			return w.AppendOps(ctx, store.OpBundle{ReviewID: "R1", AuthorULID: ulid.Make().String(), Ops: []json.RawMessage{op}, At: time.Now()})
		}); err != nil {
			t.Fatal(err)
		}
		repos = append(repos, repo{key: key, h: h})
	}
	keys := []string{repos[0].key, repos[1].key}
	open, err := db.openRecords(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	descs, err := db.branchDescriptions(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	// R1 of the first repo is named twice: its LGTMs must come back once.
	sums, err := db.reviewSummaries(ctx, []string{keys[0], keys[0], keys[1], keys[0]}, []int32{1, 3, 1, 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range repos {
		wantOpen, err := r.h.ListReviewRecords(ctx, store.Filter{Status: store.StatusOpen})
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(open[r.key], wantOpen) || len(wantOpen) != 2 {
			t.Errorf("open records of %s = %+v, want %+v", r.key, open[r.key], wantOpen)
		}
		wantDescs, err := r.h.BranchDescriptions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(wantDescs) == 0 && len(descs[r.key]) == 0 {
			continue
		}
		if !reflect.DeepEqual(descs[r.key], wantDescs) {
			t.Errorf("descriptions of %s = %+v, want %+v", r.key, descs[r.key], wantDescs)
		}
	}
	for i, ids := range [][]string{{"R1", "R3"}, {"R1"}} {
		want, err := repos[i].h.ReviewSummaries(ctx, ids)
		if err != nil {
			t.Fatal(err)
		}
		if len(want["R1"].LGTMs) != 1 {
			t.Fatalf("the fixture's R1 of %s has LGTMs %+v, want one", keys[i], want["R1"].LGTMs)
		}
		if !reflect.DeepEqual(sums[keys[i]], want) {
			t.Errorf("summaries of %s = %+v, want %+v", keys[i], sums[keys[i]], want)
		}
	}
}
