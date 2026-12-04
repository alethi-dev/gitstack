package local

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

func opJSON(t *testing.T, m map[string]any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestReviewChecks(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()

	c, err := s.Comment(ctx, fixtureRepo, "R1", reviewfixture.Reply)
	if err != nil || c.ParentID != reviewfixture.LineComment || c.Author != reviewfixture.Owner {
		t.Errorf("Comment(Reply) = %+v, %v; want Owner's reply to LineComment", c, err)
	}
	if _, err := s.Comment(ctx, fixtureRepo, "R1", "01HZ0000000000000000000C99"); !errors.Is(err, gitserver.ErrCommentNotFound) {
		t.Errorf("Comment(missing) err = %v; want ErrCommentNotFound", err)
	}
	// OwnComment only looks at the actor's own ops.
	if c, err := s.OwnComment(ctx, fixtureRepo, "R1", reviewfixture.Owner, reviewfixture.Reply); err != nil || c.ID != reviewfixture.Reply {
		t.Errorf("OwnComment(Owner, Reply) = %+v, %v", c, err)
	}
	if _, err := s.OwnComment(ctx, fixtureRepo, "R1", reviewfixture.Writer, reviewfixture.Reply); !errors.Is(err, gitserver.ErrCommentNotFound) {
		t.Errorf("OwnComment(Writer, Owner's reply) err = %v; want ErrCommentNotFound", err)
	}

	lgtms, err := s.LGTMs(ctx, fixtureRepo, "R1")
	if err != nil || lgtms[reviewfixture.Reviewer].Status != "active" || len(lgtms) != 1 {
		t.Errorf("LGTMs(R1) = %+v, %v; want Reviewer's active LGTM", lgtms, err)
	}

	r3, _, err := storetest.LoadReview(ctx, fx.Bare, "R3")
	if err != nil {
		t.Fatal(err)
	}
	if touches, err := s.TouchesConfig(ctx, fixtureRepo, *r3); err != nil || touches {
		t.Errorf("TouchesConfig(R3) = %v, %v; want false", touches, err)
	}
	if _, err := s.Comment(ctx, gitserver.RepoID{Namespace: "acme", Name: "site"}, "R1", reviewfixture.Reply); !errors.Is(err, gitserver.ErrRepoNotFound) {
		t.Errorf("Comment on a bad repo id err = %v; want ErrRepoNotFound", err)
	}
}

// TestAppendOps pins what AppendOps writes and the op id uniqueness check,
// which a request can opt out of.
func TestAppendOps(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.FixedZone("x", 3600))
	op1 := opJSON(t, map[string]any{"op": "comment_created", "op_id": "01HY0000000000000000000Q01",
		"comment_id": "01HZ0000000000000000000Q11", "body": "hi"})
	op2 := opJSON(t, map[string]any{"op": "thread_resolved", "op_id": "01HY0000000000000000000Q02",
		"thread_id": reviewfixture.LineComment})
	req := gitserver.AppendOpsRequest{Repo: fixtureRepo, ReviewID: "R2", ActorULID: reviewfixture.Reviewer,
		Ops: []json.RawMessage{op1, op2}, At: at, Message: "submit review: 2 ops"}
	res, err := s.AppendOps(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(res.OpIDs, ",") != "01HY0000000000000000000Q01,01HY0000000000000000000Q02" ||
		strings.Join(res.CommentIDs, ",") != "01HZ0000000000000000000Q11" {
		t.Errorf("result = %+v", res)
	}
	// opIDs lists the op ids on Reviewer's op log on R2, in order.
	opIDs := func() string {
		t.Helper()
		raw, err := storetest.MustOpen(t, fx.Bare).UserOps(ctx, "R2", reviewfixture.Reviewer)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, op := range raw {
			var env struct {
				OpID string `json:"op_id"`
			}
			if err := json.Unmarshal(op, &env); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, env.OpID)
		}
		return strings.Join(ids, ",")
	}
	if got, want := opIDs(), "01HY0000000000000000000Q01,01HY0000000000000000000Q02"; got != want {
		t.Errorf("ops = %s; want %s", got, want)
	}

	// The same op id again is refused, and nothing is written.
	before := opIDs()
	req.Ops = []json.RawMessage{op2}
	if _, err := s.AppendOps(ctx, req); !errors.Is(err, gitserver.ErrOpIDCollision) {
		t.Fatalf("duplicate op id err = %v; want ErrOpIDCollision", err)
	}
	if opIDs() != before {
		t.Errorf("a refused append wrote ops")
	}
	// Twice in one request is refused too.
	op3 := opJSON(t, map[string]any{"op": "thread_unresolved", "op_id": "01HY0000000000000000000Q03"})
	req.Ops = []json.RawMessage{op3, op3}
	if _, err := s.AppendOps(ctx, req); !errors.Is(err, gitserver.ErrOpIDCollision) {
		t.Errorf("op id twice in a request err = %v; want ErrOpIDCollision", err)
	}
	// A request that opts out appends it again.
	req.Ops, req.AllowDuplicateOpIDs = []json.RawMessage{op2}, true
	if _, err := s.AppendOps(ctx, req); err != nil {
		t.Fatalf("opted-out duplicate: %v", err)
	}
	if got, want := opIDs(), before+",01HY0000000000000000000Q02"; got != want {
		t.Errorf("ops = %s; want %s", got, want)
	}

	req.ActorULID = "nope"
	var ref2 *gitserver.Refusal
	if _, err := s.AppendOps(ctx, req); !errors.As(err, &ref2) || ref2.Code != "invalid_ulid" {
		t.Errorf("bad actor err = %v; want an invalid_ulid refusal", err)
	}
}

func TestEditReview(t *testing.T) {
	s, _, _ := newReviewFixture(t)
	ctx := context.Background()
	title, kind := "retitled", store.MergeKindRebase
	rec, err := s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "R3",
		Title: &title, DefaultMergeKind: &kind, AddReviewers: []string{"wren", reviewfixture.Owner, "Rhea"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Review(ctx, fixtureRepo, "R3")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Version != got.Version || got.Review.Title != title || got.Review.DefaultMergeKind != kind ||
		strings.Join(got.Review.ReviewerULIDs, ",") != reviewfixture.Owner+",wren,Rhea" {
		t.Errorf("after edit: %+v at %s (returned %s)", got.Review, got.Version, rec.Version)
	}
	// Removal drops exactly the entries named, every copy, and nothing
	// that merely spells the same user differently.
	if _, err := s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "R3",
		AddReviewers: []string{reviewfixture.Reviewer}}); err != nil {
		t.Fatal(err)
	}
	rec, err = s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "R3",
		RemoveReviewers: []string{"Rhea", reviewfixture.Reviewer, "nobody"}})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rec.Review.ReviewerULIDs, ","); got != reviewfixture.Owner+",wren" {
		t.Errorf("after removing Rhea and her ULID: %s", got)
	}
	rec, err = s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "R3",
		RemoveReviewers: []string{"WREN"}})
	if err != nil || strings.Join(rec.Review.ReviewerULIDs, ",") != reviewfixture.Owner+",wren" {
		t.Errorf("removing WREN dropped another spelling: %v %v", rec.Review.ReviewerULIDs, err)
	}

	if _, err := s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "R99", Title: &title}); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("EditReview(R99) err = %v; want ErrReviewNotFound", err)
	}
	if _, err := s.EditReview(ctx, gitserver.EditReviewRequest{Repo: fixtureRepo, ReviewID: "x1", Title: &title}); !errors.Is(err, gitserver.ErrReviewNotFound) {
		t.Errorf("EditReview(x1) err = %v; want ErrReviewNotFound", err)
	}
}

func TestSetDescription(t *testing.T) {
	s, fx, _ := newReviewFixture(t)
	ctx := context.Background()
	if err := s.SetDescription(ctx, fixtureRepo, "solo", "  solo stack  ", reviewfixture.Writer); err != nil {
		t.Fatal(err)
	}
	d, _, err := storetest.LoadBranchDescription(ctx, fx.Bare, "solo")
	if err != nil || d.Description != "solo stack" || d.UpdatedBy != reviewfixture.Writer {
		t.Errorf("description = %+v, %v", d, err)
	}
	if err := s.SetDescription(ctx, fixtureRepo, "solo", " ", reviewfixture.Writer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := storetest.LoadBranchDescription(ctx, fx.Bare, "solo"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("whitespace did not clear the description: %v", err)
	}
	if err := s.SetDescription(ctx, fixtureRepo, "nope", "x", ""); !errors.Is(err, gitserver.ErrBranchNotFound) {
		t.Errorf("SetDescription(nope) err = %v; want ErrBranchNotFound", err)
	}
}
