package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// reviewSize is the size fields a review list row or GET .../reviews/{id}
// carries; nil fields are absent ones.
type reviewSize struct {
	ReviewID     string `json:"review_id"`
	Additions    *int   `json:"additions"`
	Deletions    *int   `json:"deletions"`
	ChangedFiles *int   `json:"changed_files"`
}

func (s reviewSize) known() bool {
	return s.Additions != nil && s.Deletions != nil && s.ChangedFiles != nil
}

func (s reviewSize) triple() [3]int { return [3]int{*s.Additions, *s.Deletions, *s.ChangedFiles} }

// listSizes reads the tester/demo review list with query q, by review id.
func listSizes(t *testing.T, ts *httptest.Server, q string) map[string]reviewSize {
	t.Helper()
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews"+q)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("GET reviews%s = %d: %s", q, res.StatusCode, body)
	}
	var out struct {
		Reviews []reviewSize `json:"reviews"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	m := map[string]reviewSize{}
	for _, r := range out.Reviews {
		m[r.ReviewID] = r
	}
	return m
}

func detailSize(t *testing.T, ts *httptest.Server, id string) reviewSize {
	t.Helper()
	res := authedGet(t, ts.URL+"/api/v1/repos/tester/demo/reviews/"+id)
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 {
		t.Fatalf("GET reviews/%s = %d: %s", id, res.StatusCode, body)
	}
	var out reviewSize
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return out
}

// TestReviewListRowsCarryDetailSizes is the list's size contract: every
// row, in every shape of the list (unpaged, paged, fields=summary), carries
// additions, deletions and changed_files equal to what GET
// .../reviews/{id} gives the same review, for a bottom review recorded
// with no base, a review above it, and both again after the bottom one
// lands and the other is restacked. A review whose size cannot be read
// lists without them.
func TestReviewListRowsCarryDetailSizes(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	mustCreateRepo(t, srv, "tester", "demo")
	bare := registeredBare(t, srv, "tester", "demo")
	base := commitFile(t, bare, "", "m.txt", "m\n")
	mustUpdateRef(t, bare, "refs/heads/main", base)
	// R1 rewrites m.txt's line and adds a two-line a.txt: 3 added, 1
	// removed, 2 files. R2 adds b.txt: 1, 0, 1.
	tip1 := gittest.WriteCommits(t, bare, gittest.Commit{Parent: base, Files: map[string]string{"m.txt": "x\n", "a.txt": "a\nb\n"}, Message: "c"})[0]
	tip2 := commitFile(t, bare, tip1, "b.txt", "b\n")
	// A main commit after the stack forked, so a size taken from main's tip
	// rather than the merge-base would differ.
	mustUpdateRef(t, bare, "refs/heads/main", commitFile(t, bare, base, "z.txt", "z\n"))
	r1 := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, "", tip1)
	r2 := openReviewWithPatchsetTree(t, bare, "R2", "feat", 2, tip1, tip2)
	// R3 names commits the repo does not have, so its size cannot be read.
	r3 := openReviewWithPatchset("R3", "other", 1, fakeSHA("R3base"), fakeSHA("R3"))
	for _, r := range []*store.Review{r1, r2, r3} {
		_, err := storetest.SaveReview(context.Background(), bare, r, "")
		must2(t, err)
	}
	mustUpdateRef(t, bare, "refs/heads/feat", tip2)
	seedManifestBlob(t, bare, "feat", []manifest.ManifestRow{{ReviewID: "R1", TipSHA: tip1}, {ReviewID: "R2", TipSHA: tip2}}, nil)

	check := func(t *testing.T, want map[string][3]int) {
		t.Helper()
		for _, q := range []string{"", "?fields=summary", "?limit=10", "?limit=10&fields=summary&sort=activity"} {
			rows := listSizes(t, ts, q)
			for id, w := range want {
				row := rows[id]
				if !row.known() {
					t.Fatalf("list%s: %s has no size: %+v", q, id, row)
				}
				if row.triple() != w {
					t.Errorf("list%s: %s size = %v; want %v", q, id, row.triple(), w)
				}
				if d := detailSize(t, ts, id); !d.known() || d.triple() != row.triple() {
					t.Errorf("list%s: %s size %v; detail says %+v", q, id, row.triple(), d)
				}
			}
			if r3 := rows["R3"]; r3.Additions != nil || r3.Deletions != nil || r3.ChangedFiles != nil {
				t.Errorf("list%s: R3 size %+v; want the fields absent", q, r3)
			}
		}
	}
	check(t, map[string][3]int{"R1": {3, 1, 2}, "R2": {1, 0, 1}})

	if code, ec := postStatus(t, ts.URL+"/api/v1/repos/tester/demo/reviews/R1/land", `{}`); code != 200 {
		t.Fatalf("land R1: %d %s", code, ec)
	}
	// R1 keeps its size once landed; R2, restacked onto main, still adds
	// b.txt alone.
	check(t, map[string][3]int{"R1": {3, 1, 2}, "R2": {1, 0, 1}})
}
