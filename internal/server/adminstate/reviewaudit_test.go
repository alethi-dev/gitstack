package adminstate

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewdb/reviewdbtest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"

// plantReview writes a review record straight into the bare repo, bypassing
// SaveReview's validation, the way a --mirror import before #253 did.
func plantReview(t *testing.T, bare, id, baseSHA string) {
	t.Helper()
	ctx := context.Background()
	// A record the store loads must point at an object the repo really has,
	// or the audit's dangling-patchset scan (the pin kind) flags it; the
	// option-shaped record never loads, so its synthetic tip is never checked.
	tip := testSHA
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
		ReviewID: id, Repo: "alice/site", BranchName: "b", BaseBranch: "main", PositionInStack: 1,
		AuthorULID: ulidAlice, Title: "planted", Status: store.StatusOpen, CreatedAt: "2026-06-01T00:00:00Z",
		DefaultMergeKind: store.MergeKindSquash,
		Patchsets: []store.Patchset{{
			Num: 1, Kind: store.PatchsetKindInitial, TipSHA: tip, BaseSHA: baseSHA,
			CommitSHAs: []string{tip}, BranchPushID: "P1", CreatedAt: "2026-06-01T00:00:00Z", PushedByULID: ulidAlice,
		}},
	}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	reviewdbtest.PlantRecord(t, bare, id, body)
}

// The audit tests read through diskRepos, an auditor over the repos'
// review data, and plant their records as rows.

func TestReviewAuditReportsFindingsPerRepo(t *testing.T) {
	q, root := seed(t)
	ctx := context.Background()
	bare := repotest.Path(root, "alice", "site")
	plantReview(t, bare, "R1", "")
	plantReview(t, bare, "R2", "--exec=true")

	rep, err := ReviewAuditWith(ctx, q, diskRepos(root).audit, "alice", "site")
	if err != nil {
		t.Fatalf("ReviewAudit: %v", err)
	}
	if rep.Namespace != "alice" || rep.Name != "site" || rep.Walked != 2 {
		t.Errorf("report header = %+v", rep)
	}
	if len(rep.Invalid) != 1 || rep.Invalid[0].ReviewID != "R2" || rep.Invalid[0].Kind != store.AuditKindValidation {
		t.Errorf("Invalid = %+v; want just R2 (validation)", rep.Invalid)
	}
	if len(rep.ForeignRefs) != 0 {
		t.Errorf("ForeignRefs = %v; want none", rep.ForeignRefs)
	}

	if _, err := ReviewAuditWith(ctx, q, diskRepos(root).audit, "alice", "nope"); !errors.Is(err, ErrRepoNotFound) {
		t.Errorf("unknown repo err = %v; want ErrRepoNotFound", err)
	}
}

func TestReviewAuditAllListsOnlyReposWithFindings(t *testing.T) {
	q, root := seed(t)
	ctx := context.Background()
	// A second registered repo with no bare dir must be skipped, not fatal.
	if err := q.InsertRepo(ctx, db.InsertRepoParams{
		ID:        repotest.ID("bob", "ghost"),
		Namespace: "bob", Name: "ghost", OwnerULID: ulidBob,
		CreatedAt: "2026-06-03T00:00:00Z", Visibility: "private", DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}

	clean, err := ReviewAuditAllWith(ctx, q, diskRepos(root).audit)
	if err != nil {
		t.Fatalf("ReviewAuditAll: %v", err)
	}
	if clean.Scanned != 1 || len(clean.Repos) != 0 || len(clean.Skipped) != 1 || clean.Skipped[0] != "bob/ghost" {
		t.Errorf("clean sweep = %+v; want 1 scanned, none listed, bob/ghost skipped", clean)
	}

	bare := repotest.Path(root, "alice", "site")
	plantReview(t, bare, "R7", "HEAD")
	dirty, err := ReviewAuditAllWith(ctx, q, diskRepos(root).audit)
	if err != nil {
		t.Fatalf("ReviewAuditAll: %v", err)
	}
	if len(dirty.Repos) != 1 || dirty.Repos[0].Name != "site" || len(dirty.Repos[0].Invalid) != 1 {
		t.Errorf("dirty sweep = %+v; want alice/site with one finding", dirty)
	}
}
