package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

const auditTestSHA = "0123456789abcdef0123456789abcdef01234567"

// plantReviewRecord writes a review record into the repo behind the admin
// fixture without SaveReview's validation, as a pre-#253 import did, as a
// row. Returns its version.
func plantReviewRecord(t *testing.T, repoRoot, id, baseSHA string) string {
	t.Helper()
	ctx := context.Background()
	bare := repotest.Path(repoRoot, "acme", "api")
	// A record the store loads must point at an object the repo really has,
	// or the audit's dangling-patchset scan (the pin kind) flags it; the
	// option-shaped record never loads, so its synthetic tip is never checked.
	tip := auditTestSHA
	if store.ValidSHA(baseSHA) || baseSHA == "" {
		blob, err := refs.HashObject(ctx, bare, []byte("tip "+id))
		if err != nil {
			t.Fatal(err)
		}
		tree, err := refs.MakeTree(ctx, bare, []refs.TreeEntry{{Name: "f", SHA: blob}})
		if err != nil {
			t.Fatal(err)
		}
		tip, err = refs.CommitTree(ctx, bare, refs.CommitTreeArgs{
			Tree: tree, AuthorName: "t", AuthorEmail: "t@x", CommitterName: "t", CommitterEmail: "t@x", Message: "tip",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	r := store.Review{
		ReviewID: id, Repo: "acme/api", BranchName: "b", BaseBranch: "main", PositionInStack: 1,
		AuthorULID: adminUser().ULID, Title: "planted", Status: store.StatusOpen, CreatedAt: "2026-06-01T00:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, BaseSHA: baseSHA,
			CommitSHAs: []string{tip}, BranchPushID: "P1", CreatedAt: "2026-06-01T00:00:00Z", PushedByULID: adminUser().ULID,
		}},
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	h, err := storetest.Open(ctx, bare)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	reviewdbtest.PlantRecord(t, bare, id, body)
	versions, err := h.ReviewVersions(ctx, []string{id})
	if err != nil {
		t.Fatal(err)
	}
	return versions[id]
}

func TestAdminReviewAuditReportsInvalidRecord(t *testing.T) {
	t.Parallel()
	ts, repoRoot := newAdminStateServerRoot(t)
	plantReviewRecord(t, repoRoot, "R1", "")
	badSHA := plantReviewRecord(t, repoRoot, "R2", "--exec=true")

	res := doAuthGET(t, ts, "/api/v1/admin/repos/acme/api/review-audit", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d; want 200", res.StatusCode)
	}
	var rep adminstate.ReviewAuditReport
	if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
		t.Fatal(err)
	}
	if rep.Walked != 2 || len(rep.Invalid) != 1 || rep.Invalid[0].ReviewID != "R2" || rep.Invalid[0].BlobSHA != badSHA {
		t.Errorf("report = %+v; want R2 flagged at %s", rep, badSHA)
	}

	all := doAuthGET(t, ts, "/api/v1/admin/review-audit", adminToken)
	defer all.Body.Close()
	var sweep adminstate.ReviewAuditAllReport
	if err := json.NewDecoder(all.Body).Decode(&sweep); err != nil {
		t.Fatal(err)
	}
	if sweep.Scanned != 1 || len(sweep.Repos) != 1 || sweep.Repos[0].Name != "api" {
		t.Errorf("sweep = %+v; want acme/api listed", sweep)
	}
}

func TestAdminReviewAuditUnknownRepo(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthGET(t, ts, "/api/v1/admin/repos/acme/nope/review-audit", adminToken)
	defer res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d; want 404", res.StatusCode)
	}
}

// The prune deletes the record the audit flags, with its pins and its ops;
// the record is reported apart from the refs.
func TestAdminPruneInvalidReviewsDryRunThenDelete(t *testing.T) {
	t.Parallel()
	ts, repoRoot := newAdminStateServerRoot(t)
	plantReviewRecord(t, repoRoot, "R1", "")
	plantReviewRecord(t, repoRoot, "R2", "--exec=true")
	bare := repotest.Path(repoRoot, "acme", "api")
	ctx := context.Background()
	// R2's pin, and a comment on it.
	tip, err := refs.HashObject(ctx, bare, []byte("R2 pin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := refs.ForceUpdateRef(ctx, bare, "refs/gitstack/reviews/R2/patchsets/1", tip); err != nil {
		t.Fatal(err)
	}
	h := storetest.MustOpen(t, bare)
	const author = "01HY0000000000000000000ABC"
	op, _ := json.Marshal(map[string]any{"op": "comment_created", "op_id": "01HY0000000000000000000A01", "comment_id": "01HY0000000000000000000C01",
		"author": author, "body": "planted", "created_at": "2026-06-01T00:00:00Z"})
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		return w.AppendOps(ctx, store.OpBundle{ReviewID: "R2", AuthorULID: author, Ops: []json.RawMessage{op}, At: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatal(err)
	}
	h.Close()
	wantRefs := []string{"refs/gitstack/reviews/R2/patchsets/1"}
	wantRecords := []string{"R2"}

	decode := func(res *http.Response) (rep struct {
		Repo     string               `json:"repo"`
		DryRun   bool                 `json:"dry_run"`
		Findings []store.AuditFinding `json:"findings"`
		Refs     []string             `json:"refs"`
		Records  []string             `json:"records"`
	}) {
		t.Helper()
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("status = %d; want 200", res.StatusCode)
		}
		if err := json.NewDecoder(res.Body).Decode(&rep); err != nil {
			t.Fatal(err)
		}
		return rep
	}

	planned := func(what string, rep struct {
		Repo     string               `json:"repo"`
		DryRun   bool                 `json:"dry_run"`
		Findings []store.AuditFinding `json:"findings"`
		Refs     []string             `json:"refs"`
		Records  []string             `json:"records"`
	}) {
		t.Helper()
		if len(rep.Findings) != 1 || rep.Findings[0].ReviewID != "R2" || !slices.Equal(rep.Refs, wantRefs) || !slices.Equal(rep.Records, wantRecords) {
			t.Errorf("%s = %+v; want R2 with refs %v and records %v", what, rep, wantRefs, wantRecords)
		}
	}
	dry := decode(doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/repos/acme/api/prune-invalid-reviews", `{"dry_run":true}`, adminToken))
	if !dry.DryRun {
		t.Error("dry run reported as a prune")
	}
	planned("dry run", dry)
	if _, _, err := storetest.LoadReview(ctx, bare, "R2"); !errors.Is(err, store.ErrInvalidRecord) {
		t.Errorf("after the dry run R2 loads as %v; want it still there and invalid", err)
	}

	real := decode(doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/repos/acme/api/prune-invalid-reviews", `{"dry_run":false}`, adminToken))
	if real.DryRun {
		t.Error("prune reported as a dry run")
	}
	planned("prune", real)
	if _, _, err := storetest.LoadReview(ctx, bare, "R2"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("after the prune R2 loads as %v; want it gone", err)
	}
	if _, err := refs.ReadTip(ctx, bare, "refs/gitstack/reviews/R2/patchsets/1"); err == nil {
		t.Error("R2's pin outlived the prune")
	}
	h = storetest.MustOpen(t, bare)
	if rows, err := h.ReviewOps(ctx, "R2"); err != nil || len(rows) != 0 {
		t.Errorf("R2's ops after the prune = %v, %v; want none", rows, err)
	}
	if _, _, err := storetest.LoadReview(ctx, bare, "R1"); err != nil {
		t.Errorf("R1 no longer loads: %v", err)
	}
	// The repo detail page's ListReviews path fails closed before the prune
	// and works after it: the whole point of the verb.
	detail := doAuthGET(t, ts, "/api/v1/admin/repos/acme/api", adminToken)
	detail.Body.Close()
	if detail.StatusCode != http.StatusOK {
		t.Errorf("repo detail after prune = %d; want 200", detail.StatusCode)
	}
}

func TestAdminPruneInvalidReviewsUnknownRepo(t *testing.T) {
	t.Parallel()
	ts := newAdminStateServer(t)
	res := doAuthReq(t, ts, http.MethodPost, "/api/v1/admin/repos/acme/nope/prune-invalid-reviews", `{}`, adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusNotFound {
		t.Errorf("unknown repo prune = %d; want 404", res.StatusCode)
	}
}
