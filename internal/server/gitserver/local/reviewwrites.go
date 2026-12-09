package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	gogit "github.com/go-git/go-git/v5"
	"go.opentelemetry.io/otel/attribute"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// The review writes wrap the op-log, review-record and description code
// the API and web handlers used to call with a repo path. Op appends stay
// lock-free (they lock the repo's row in Postgres); record and
// description edits take the repo lock, as their handlers did.

// writeReviews runs fn on the review data handle of a review data write
// made without the repo lock (op appends, CI request drops), opened on
// the repo's read view. A write never runs twice, so a failure is not
// retried. Under the storage core the write takes no lease, which is
// safe: review data is Postgres rows, never refs in the cache.
func (s *Server) writeReviews(ctx context.Context, repo gitserver.RepoID, fn func(h *store.Handle) error) error {
	v, err := s.viewRepo(ctx, repo)
	if err != nil {
		return err
	}
	defer v.Close()
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: v.Dir()})
	if err != nil {
		return err
	}
	defer h.Close()
	return fn(h)
}

// readReviews runs fn on the review data handle of one read made without
// the repo lock, opened on the repo's read view (readRepo).
func readReviews[T any](ctx context.Context, s *Server, repo gitserver.RepoID, fn func(h *store.Handle) (T, error)) (T, error) {
	return readBare(ctx, s, repo, func(bare string) (T, error) {
		h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
		if err != nil {
			var zero T
			return zero, err
		}
		defer h.Close()
		return fn(h)
	})
}

var _ gitserver.Reviews = (*Server)(nil)

// Comment implements gitserver.ReviewChecks.
func (s *Server) Comment(ctx context.Context, repo gitserver.RepoID, reviewID, commentID string) (projection.Comment, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.Comment", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (projection.Comment, error) {
		c, err := projection.LookupCommentByID(ctx, h, reviewID, commentID)
		if errors.Is(err, projection.ErrCommentNotFound) {
			return projection.Comment{}, gitserver.ErrCommentNotFound
		}
		if err != nil {
			return projection.Comment{}, err
		}
		return *c, nil
	})
}

// OwnComment implements gitserver.ReviewChecks.
func (s *Server) OwnComment(ctx context.Context, repo gitserver.RepoID, reviewID, actorULID, commentID string) (projection.Comment, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.OwnComment", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (projection.Comment, error) {
		// An actor id no op log can have holds no comments.
		mine, err := projection.WalkUserRef(ctx, h, reviewID, actorULID)
		if err != nil {
			return projection.Comment{}, err
		}
		for _, c := range mine {
			if c.ID == commentID {
				return c, nil
			}
		}
		return projection.Comment{}, gitserver.ErrCommentNotFound
	})
}

// LGTMs implements gitserver.ReviewChecks.
func (s *Server) LGTMs(ctx context.Context, repo gitserver.RepoID, reviewID string) (map[string]projection.LGTM, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.LGTMs", attribute.String("repo", repo.String()))
	defer endSpan()
	return readReviews(ctx, s, repo, func(h *store.Handle) (map[string]projection.LGTM, error) {
		return projection.LGTMState(ctx, h, reviewID)
	})
}

// TouchesConfig implements gitserver.ReviewChecks.
func (s *Server) TouchesConfig(ctx context.Context, repo gitserver.RepoID, rev store.Review) (bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.TouchesConfig", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (bool, error) {
		return reviewpolicy.ReviewTouchesOwnersFile(ctx, bare, &rev)
	})
}

// ChangedFiles implements gitserver.ReviewChecks.
func (s *Server) ChangedFiles(ctx context.Context, repo gitserver.RepoID, rev store.Review) ([]string, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ChangedFiles", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) ([]string, error) {
		return reviewpolicy.ReviewChangedFiles(ctx, bare, &rev)
	})
}

// PolicyChange implements gitserver.ReviewReads.
func (s *Server) PolicyChange(ctx context.Context, repo gitserver.RepoID, rev store.Review) (gitserver.PolicyChange, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.PolicyChange", attribute.String("repo", repo.String()))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (gitserver.PolicyChange, error) {
		return policyChange(ctx, bare, &rev, newBaseTips(bare).tip(rev.BaseBranch))
	})
}

// policyChange is reviewpolicy.ReviewPolicyChangeAt as a
// gitserver.PolicyChange; baseTip is rev's base branch tip, read in
// process ("" for git to resolve it).
func policyChange(ctx context.Context, bare string, rev *store.Review, baseTip string) (gitserver.PolicyChange, error) {
	rc, err := reviewpolicy.ReviewPolicyChangeAt(ctx, bare, rev, baseTip)
	if err != nil {
		return gitserver.PolicyChange{}, err
	}
	return gitserver.PolicyChange{Change: rc.Change, TouchesScript: rc.TouchesScript, NewScript: rc.NewScript}, nil
}

// baseTips reads branch tips in process, each once, for
// reviewpolicy.ReviewPolicyChangeAt, which memoizes a review's stack base
// by them instead of asking git for a merge base on every read.
type baseTips struct {
	bare   string
	opened bool
	r      *gogit.Repository
	tips   map[string]string
}

func newBaseTips(bare string) *baseTips {
	return &baseTips{bare: bare, tips: map[string]string{}}
}

// tip is branch's tip, "" when it can't be read in process (git then
// resolves the branch itself).
func (b *baseTips) tip(branch string) string {
	if branch == "" {
		return ""
	}
	if t, ok := b.tips[branch]; ok {
		return t
	}
	if !b.opened {
		b.opened = true
		b.r, _ = gogit.PlainOpen(b.bare)
	}
	t := ""
	if b.r != nil {
		t = refTip(b.r, "refs/heads/"+branch)
	}
	b.tips[branch] = t
	return t
}

// AppendOps implements gitserver.Reviews. The uniqueness check runs on
// every CAS attempt against the freshly read ref tip, so two concurrent
// writers cannot both pass it and then race.
func (s *Server) AppendOps(ctx context.Context, req gitserver.AppendOpsRequest) (gitserver.AppendOpsResult, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.AppendOps")
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.AppendOpsResult{}, err
	}
	if err := store.CheckOpAuthor(req.ReviewID, req.ActorULID); err != nil {
		return gitserver.AppendOpsResult{}, &gitserver.Refusal{Code: "invalid_ulid", Message: err.Error()}
	}
	var res gitserver.AppendOpsResult
	bundle := make([]json.RawMessage, len(req.Ops))
	for i, op := range req.Ops {
		var env struct {
			Op        string `json:"op"`
			OpID      string `json:"op_id"`
			CommentID string `json:"comment_id"`
		}
		if err := json.Unmarshal(op, &env); err != nil {
			return gitserver.AppendOpsResult{}, fmt.Errorf("op %d: %w", i, err)
		}
		res.OpIDs = append(res.OpIDs, env.OpID)
		if env.Op == "comment_created" {
			res.CommentIDs = append(res.CommentIDs, env.CommentID)
		}
		bundle[i] = op
	}
	if err := s.writeReviews(ctx, req.Repo, func(h *store.Handle) error {
		return store.Apply(ctx, h, func(w store.Writer) error {
			return w.AppendOps(ctx, store.OpBundle{
				ReviewID:   req.ReviewID,
				AuthorULID: req.ActorULID,
				Ops:        bundle,
				At:         req.At.UTC(),
				Message:    req.Message,
				Unique:     !req.AllowDuplicateOpIDs,
			})
		})
	}); err != nil {
		return gitserver.AppendOpsResult{}, err
	}
	s.touchSize(req.Repo, bare)
	return res, nil
}

// EditReview implements gitserver.Reviews.
func (s *Server) EditReview(ctx context.Context, req gitserver.EditReviewRequest) (_ gitserver.ReviewRecord, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.EditReview")
	defer endSpan()
	if req.Title != nil {
		if err := ops.CheckTitle(*req.Title); err != nil {
			return gitserver.ReviewRecord{}, err
		}
	}
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	defer s.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	defer h.Close()
	// The edit saves the whole record: one a push still owes is recorded
	// first (a review only that push carries included), so the edit lands
	// on it.
	if owed, err = catchUpReviews(ctx, h, req.Repo, bare, "", req.ReviewID); err != nil {
		return gitserver.ReviewRecord{}, catchUpRefusal(err)
	}
	rec, version, err := store.MutateRecord(ctx, h, req.ReviewID, func(rec *store.Review) error {
		title, kind, reviewers := rec.Title, rec.DefaultMergeKind, slices.Clone(rec.ReviewerULIDs)
		if req.Title != nil {
			rec.Title = *req.Title
		}
		if req.DefaultMergeKind != nil {
			rec.DefaultMergeKind = *req.DefaultMergeKind
		}
		for _, add := range req.AddReviewers {
			if !slices.Contains(rec.ReviewerULIDs, add) {
				rec.ReviewerULIDs = append(rec.ReviewerULIDs, add)
			}
		}
		if len(req.RemoveReviewers) > 0 {
			out := rec.ReviewerULIDs[:0]
			for _, entry := range rec.ReviewerULIDs {
				if !slices.Contains(req.RemoveReviewers, entry) {
					out = append(out, entry)
				}
			}
			rec.ReviewerULIDs = out
		}
		// A change is activity on the review (activity_at); an edit that
		// leaves every field as it was is not.
		if rec.Title != title || rec.DefaultMergeKind != kind || !slices.Equal(rec.ReviewerULIDs, reviewers) {
			rec.MarkEdited(time.Now())
		}
		return nil
	})
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.ReviewRecord{}, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	return gitserver.ReviewRecord{Review: *rec, Version: version}, nil
}

// SetDescription implements gitserver.Reviews. The branch check runs
// before the lock, as it did in the handlers.
func (s *Server) SetDescription(ctx context.Context, repo gitserver.RepoID, branch, text, actorULID string) (err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.SetDescription", attribute.String("repo", repo.String()))
	defer endSpan()
	bare, err := s.path(repo)
	if err != nil {
		return err
	}
	// Only the branch check failing is ErrBranchNotFound; a view that
	// cannot be opened (the repo gone, the truth unreachable) is its own
	// error.
	if err := s.readRepo(ctx, repo, func(dir string) error {
		if _, found, err := revParseVerify(ctx, dir, refs.StackTipRef(branch)); err != nil || !found {
			return gitserver.ErrBranchNotFound
		}
		return nil
	}); err != nil {
		return err
	}
	defer s.touchSize(repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, repo, bare)
	if err != nil {
		return err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: repo.ID, Bare: bare})
	if err != nil {
		return err
	}
	defer h.Close()
	if owed, err = catchUpFirst(ctx, h, repo, bare, "", branch); err != nil {
		return catchUpRefusal(err)
	}
	return store.SetBranchDescription(ctx, h, branch, text, actorULID)
}

// SetReadyLine implements gitserver.Reviews. The stack is read after the
// catch-up, in manifest order, so the line moves over the stack the
// client last pushed.
func (s *Server) SetReadyLine(ctx context.Context, req gitserver.ReadyLineRequest) (_ gitserver.ReadyLineResult, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.SetReadyLine", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	defer h.Close()
	rev, _, err := h.LoadReview(ctx, req.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.ReadyLineResult{}, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	branch := rev.BranchName
	if refs.ValidStackKey(branch) != nil {
		return gitserver.ReadyLineResult{}, &gitserver.Refusal{Code: "not_open", Message: req.ReviewID + " is not in a stack"}
	}
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, "", branch); err != nil {
		return gitserver.ReadyLineResult{}, catchUpRefusal(err)
	}
	stack, _, err := store.OpenStack(ctx, h, bare, req.Repo.String(), branch)
	if err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	order := store.ReviewIDs(stack)
	if !slices.Contains(order, req.ReviewID) {
		return gitserver.ReadyLineResult{}, &gitserver.Refusal{Code: "not_open", Message: req.ReviewID + " is not open in the stack on " + branch}
	}
	res := gitserver.ReadyLineResult{Branch: branch}
	undone := ""
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		var err error
		if req.Ready {
			res.Before, undone, err = store.MarkReadyIn(ctx, w, branch, order, req.ReviewID, req.ActorULID)
			res.ReadyThrough = req.ReviewID
		} else {
			res.Before, res.ReadyThrough, err = store.MarkDraftIn(ctx, w, branch, order, req.ReviewID, req.ActorULID)
		}
		return err
	}); err != nil {
		return gitserver.ReadyLineResult{}, err
	}
	res.NewlyReady = newlyReady(stack, res.Before, res.ReadyThrough)
	res.NoLongerReady = noLongerReady(stack, res.Before, res.ReadyThrough)
	// An undo puts back the reviews a draft took out of ready moments ago.
	for i, r := range res.NewlyReady {
		if i+store.ReadyCount(order, res.Before) < store.ReadyCount(order, undone) {
			res.Restored = append(res.Restored, r.Review.ReviewID)
		}
	}
	return res, nil
}

// noLongerReady are the ids of the reviews of stack (bottom first) a move
// of its ready line from before to after took out of ready.
func noLongerReady(stack []*store.Review, before, after string) []string {
	order := store.ReviewIDs(stack)
	lo, hi := store.ReadyCount(order, after), store.ReadyCount(order, before)
	if lo >= hi {
		return nil
	}
	return order[lo:hi]
}

// newlyReady are the reviews of stack (bottom first) a move of its ready
// line from before to after made ready.
func newlyReady(stack []*store.Review, before, after string) []gitserver.ReviewRecord {
	order := store.ReviewIDs(stack)
	var out []gitserver.ReviewRecord
	for _, r := range stack[store.ReadyCount(order, before):max(store.ReadyCount(order, after), store.ReadyCount(order, before))] {
		out = append(out, gitserver.ReviewRecord{Review: *r})
	}
	return out
}

// EditReviewers implements gitserver.Reviews. The stack is read after the
// catch-up, in manifest order, inside the unit of work that changes it, so
// the records it saves compare on the versions it read.
func (s *Server) EditReviewers(ctx context.Context, req gitserver.EditReviewersRequest) (_ gitserver.EditReviewersResult, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.EditReviewers", attribute.String("repo", req.Repo.String()))
	defer endSpan()
	bare, err := s.path(req.Repo)
	if err != nil {
		return gitserver.EditReviewersResult{}, err
	}
	defer s.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { s.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.EditReviewersResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.EditReviewersResult{}, err
	}
	defer h.Close()
	rev, _, err := h.LoadReview(ctx, req.ReviewID)
	if errors.Is(err, store.ErrNotFound) {
		return gitserver.EditReviewersResult{}, gitserver.ErrReviewNotFound
	}
	if err != nil {
		return gitserver.EditReviewersResult{}, err
	}
	if rev.Status != store.StatusOpen {
		return gitserver.EditReviewersResult{}, store.ErrReviewNotOpen
	}
	branch := rev.BranchName
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, "", branch); err != nil {
		return gitserver.EditReviewersResult{}, catchUpRefusal(err)
	}
	edit := store.ReviewerEdit{
		ReviewID: req.ReviewID, Scope: req.Scope, Add: req.Add, Remove: req.Remove,
		Spellings: req.Spellings, Reset: req.Reset, ActorULID: req.ActorULID,
	}
	if !req.RemoveAny {
		edit.MayRemove = func(r *store.Review) bool { return slices.Contains(req.MayRemoveOn, r.ReviewID) }
	}
	res := gitserver.EditReviewersResult{Branch: branch}
	var out store.ReviewerEditResult
	var stack []store.Record
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		var err error
		stack, _, err = store.OpenStackRecords(ctx, w, bare, req.Repo.String(), branch)
		if err != nil {
			return err
		}
		out, err = store.EditReviewers(ctx, w, stack, edit)
		return err
	}); err != nil {
		return gitserver.EditReviewersResult{}, err
	}
	res.Skipped = out.Skipped
	for _, r := range stack {
		if slices.Contains(out.Changed, r.Review.ReviewID) {
			res.Changed = append(res.Changed, gitserver.ReviewRecord{Review: *r.Review, Version: r.Version})
		}
		if r.Review.ReviewID == req.ReviewID {
			res.Review = gitserver.ReviewRecord{Review: *r.Review, Version: r.Version}
		}
	}
	return res, nil
}
