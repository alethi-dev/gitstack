package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local/rewrite"
	"github.com/alethi-dev/gitstack/internal/server/repos/repolock"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/internal/storage/refstore"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// History rewrites (docs/design/2026-12-26-rewrite-landed-history.md, "How
// the switch works"). A check builds the new history as a store of its own
// beside the repo's, and applying it points the repo there. The old
// history is never edited and never served again: every read and write asks
// which store the repo is on.

var (
	_ gitserver.Rewrites = (*Server)(nil)

	errNoRewriter   = errors.New("gitserver: rewrite: no app callback wired (WithRewriter)")
	errNoRewriteDB  = errors.New("gitserver: rewrite: no review database wired")
	maxReportLists  = 200
	rewriteKeepPast = 24 * time.Hour // past RewriteWait, so a store outlives its rewrite
)

// Rewriter is the app's part of a rewrite.
type Rewriter interface {
	// CommitRewrite writes the audit record on tx, the transaction that
	// moves the repo. Its error stops the move and is returned as it is.
	CommitRewrite(ctx context.Context, tx refstore.Tx, rw gitserver.AppliedRewrite) error
	// UpdateRewritten carries the app's own tables over, a step after the
	// move. It may run again after it succeeded.
	UpdateRewritten(ctx context.Context, rw gitserver.RewrittenRepo) error
	// MirrorRules returns the name of the GitHub repo that repo pushes to,
	// "" for none, and what refuses a force push to each of branches there.
	MirrorRules(ctx context.Context, repo gitserver.RepoID, branches []string) (string, map[string]string, error)
	// PushMirror makes moves on repo's GitHub mirror through the queue its
	// other pushes take, and returns once each was tried, with the error of
	// one that was refused. The queue goes on with those left when ctx ends
	// first.
	PushMirror(ctx context.Context, repo gitserver.RepoID, moves []gitserver.MirrorMove) error
}

// WithRewriter sets the app's part of a rewrite. Without it ApplyRewrite
// fails.
func WithRewriter(r Rewriter) Option {
	return func(o *options) { o.rewriter = r }
}

// maxRefusalItems bounds a refusal's Items.
const maxRefusalItems = 20

func refuseRewrite(code, message string, items ...string) error {
	return &gitserver.RewriteRefusal{Code: code, Message: message, Items: items[:min(len(items), maxRefusalItems)]}
}

// CheckRewrite implements gitserver.Rewrites.
func (s *Server) CheckRewrite(ctx context.Context, req gitserver.CheckRewriteRequest) (_ gitserver.Rewrite, err error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CheckRewrite")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, sw, err := s.rewriteParts(req.Repo)
	if err != nil {
		return none, err
	}
	rec := store.Repo{ID: req.Repo.ID, Bare: p}
	all, err := admin.Rewrites(ctx, rec)
	if err != nil {
		return none, err
	}
	for _, rw := range all {
		if rw.State == store.RewriteVerified && !rewriteExpired(rw.CreatedAt) {
			return none, refuseRewrite(gitserver.RewriteWaiting, "another rewrite waits to be confirmed; cancel it first")
		}
	}
	commits, err := rewrite.ParseCommitMap(req.CommitMap)
	if err != nil {
		return none, err
	}
	work, err := repolock.WorkDir("rewrite")
	if err != nil {
		return none, err
	}
	defer os.RemoveAll(work)
	bundle := filepath.Join(work, "upload.bundle")
	if err := writeFile(bundle, req.Bundle); err != nil {
		return none, fmt.Errorf("rewrite: keep the upload: %w", err)
	}

	from, err := sw.Store(ctx, repolock.Repo{ID: req.Repo.ID, Bare: p})
	if err != nil {
		return none, err
	}
	v, err := s.viewRepo(ctx, req.Repo)
	if err != nil {
		return none, err
	}
	defer v.Close()
	in := rewrite.Input{Repo: v.Dir(), Scratch: filepath.Join(work, "new.git"), Bundle: bundle, Commits: commits, Lease: req.Lease}
	if in.Refs, in.Head, err = refsAndHead(ctx, v.Dir()); err != nil {
		return none, err
	}
	reviews, err := s.reviewsForRewrite(ctx, store.Repo{ID: req.Repo.ID, Bare: v.Dir()})
	if err != nil {
		return none, err
	}
	open := map[string][]string{}
	for _, r := range reviews {
		if r.Status != store.StatusOpen {
			continue
		}
		if len(open[r.BranchName]) == 0 {
			ref, err := refs.ManifestRef(r.BranchName)
			if err != nil {
				return none, err
			}
			in.OpenStacks = append(in.OpenStacks, ref)
		}
		open[r.BranchName] = append(open[r.BranchName], r.ReviewID)
	}
	res, err := rewrite.Verify(ctx, in)
	if err != nil {
		return none, err
	}
	// A second rewrite made from an old clone must not undo the first.
	var again *store.RemovedError
	if err := store.CheckRemoved(ctx, rec, res.Added); errors.As(err, &again) {
		refused := &gitserver.RewriteRefusal{Code: gitserver.RewriteBringsBack, Message: "the new history contains " + again.Error(), Items: append(again.Commits, again.Files...)}
		refused.Items = refused.Items[:min(len(refused.Items), maxRefusalItems)]
		if len(again.Commits) == 0 {
			refused.Allow = again.Files
		}
		return none, refused
	} else if err != nil {
		return none, err
	}
	// The owner lands or abandons reviews, so the report names those too.
	for i, ref := range res.Report.Blocking {
		if stack, _, ok, err := refs.ParseStackRef(ref); ok && err == nil {
			res.Report.Blocking[i] = stack.Key() + " (" + strings.Join(open[stack.Key()], ", ") + ")"
		}
	}
	changed, err := reportReviews(ctx, v.Dir(), res, reviews)
	if err != nil {
		return none, err
	}
	comments, total, err := admin.CommentsOn(ctx, rec, res.Files, maxReportLists)
	if err != nil {
		return none, err
	}
	res.Report.CommentCount = total
	for _, c := range comments {
		res.Report.Comments = append(res.Report.Comments, gitserver.RewrittenFileComment(c))
	}
	if res.Report.GitHub, err = s.reportGitHub(ctx, req.Repo, v.Dir(), res.Refs, in.Refs, res.NewCommits()); err != nil {
		return none, err
	}
	if len(res.Report.Blocking) > 0 {
		return gitserver.Rewrite{Report: res.Report}, nil
	}

	to, err := sw.Stage(ctx, in.Scratch, in.Head, res.Removed, gitserver.RewriteWait+rewriteKeepPast)
	if err != nil {
		return none, fmt.Errorf("rewrite: build the new history: %w", err)
	}
	defer func() {
		if err != nil {
			s.dropStaged(ctx, sw, to)
		}
	}()
	rw := store.NewRewrite{Commits: res.NewCommits(), RemovedBlobs: res.RemovedBlobs, RemovedPaths: res.RemovedPaths, Patchsets: changed, Stacks: leftStacks(in.Refs, res.Refs)}
	if rw.ID, err = ulid.New(); err != nil {
		return none, err
	}
	rw.OldStore, rw.NewStore, rw.Refs, rw.CreatedBy = from, to, rewrite.Leased(in.Refs), req.ActorULID
	if rw.Report, err = json.Marshal(res.Report); err != nil {
		return none, err
	}
	// One left past its time no longer stands in the way.
	for _, old := range all {
		if old.State == store.RewriteVerified {
			if err := s.cancelRewrite(ctx, admin, sw, rec, old); err != nil {
				return none, err
			}
		}
	}
	if err := admin.RecordRewrite(ctx, rec, rw); err != nil {
		if errors.Is(err, store.ErrRewriteWaiting) {
			return none, refuseRewrite(gitserver.RewriteWaiting, "another rewrite waits to be confirmed; cancel it first")
		}
		return none, err
	}
	return s.oneRewrite(ctx, admin, rec, rw.ID)
}

// ApplyRewrite implements gitserver.Rewrites.
func (s *Server) ApplyRewrite(ctx context.Context, req gitserver.ApplyRewriteRequest) (gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ApplyRewrite")
	defer endSpan()
	var none gitserver.Rewrite
	p, admin, sw, err := s.rewriteParts(req.Repo)
	if err != nil {
		return none, err
	}
	if s.opts.rewriter == nil {
		return none, errNoRewriter
	}
	rec := store.Repo{ID: req.Repo.ID, Bare: p}
	rw, err := findRewrite(ctx, admin, rec, req.ID)
	if err != nil {
		return none, err
	}
	switch {
	case rw.State == store.RewriteSwitched || rw.State == store.RewriteDone:
		return toRewrite(rw)
	case rw.State != store.RewriteVerified:
		return none, refuseRewrite(gitserver.RewriteNotFound, "this rewrite was cancelled")
	case rewriteExpired(rw.CreatedAt):
		return none, refuseRewrite(gitserver.RewriteExpired, "this rewrite was prepared too long ago; discard it and start again")
	}
	if err := earlierFinished(ctx, admin, rec, req.ID); err != nil {
		return none, err
	}
	if err := refusePendingPushes(ctx, req.Repo, p); err != nil {
		return none, err
	}
	if err := s.switchTo(ctx, admin, sw, p, rw, req); err != nil {
		// The answer can be lost on a switch that happened. The record
		// changed with it, so it knows.
		now, ferr := findRewrite(context.WithoutCancel(ctx), admin, rec, req.ID)
		if ferr != nil || now.State != store.RewriteSwitched {
			return none, err
		}
		log.WarnContext(ctx, "rewrite: the switch happened, though it reported a failure", "repo", req.Repo.String(), "rewrite", req.ID, "err", err)
	}
	log.InfoContext(ctx, "rewrite: the repo serves its new history", "repo", req.Repo.String(), "rewrite", req.ID)
	// The history is replaced: what follows is done again by the job when
	// it fails here, and is never this call's failure.
	after := context.WithoutCancel(ctx)
	size := func(ctx context.Context) { s.reportSize(ctx, req.Repo, p) }
	if req.Background {
		s.finishAfter(after, req.Repo, req.ID, size)
	} else {
		s.finishNow(after, req.Repo, req.ID, size)
	}
	return s.oneRewrite(after, admin, rec, req.ID)
}

// earlierFinished refuses while an earlier rewrite has a step left that
// reads the store it moved the repo to, which this one would replace.
func earlierFinished(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, id string) error {
	all, err := admin.Rewrites(ctx, rec)
	if err != nil {
		return err
	}
	for _, rw := range all {
		if rw.ID == id || rw.State != store.RewriteSwitched && rw.State != store.RewriteUndoing {
			continue
		}
		earlier, err := toRewrite(rw)
		if err != nil {
			return err
		}
		for _, name := range []string{gitserver.RewriteStepMarker, gitserver.RewriteStepApp} {
			if !earlier.Steps[name].Finished() {
				return refuseRewrite(gitserver.RewriteBusy, "an earlier rewrite is still finishing (step "+name+")")
			}
		}
	}
	return nil
}

// switchTo moves the repo to rw's store and its review data with it, under
// the repo's write.
func (s *Server) switchTo(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, p string, rw store.Rewrite, req gitserver.ApplyRewriteRequest) error {
	wl, err := lockRepo(ctx, req.Repo, p)
	if err != nil {
		return err
	}
	// The lease is on the store the repo leaves, so an End after the
	// switch may find it lost. That says nothing about the switch.
	defer func() { _ = wl.End(context.WithoutCancel(ctx)) }()
	wctx := wl.Context(ctx)
	now, head, err := refsAndHead(wctx, wl.Dir())
	if err != nil {
		return err
	}
	if moved := rewrite.Moved(now, rw.Refs); len(moved) > 0 {
		return refuseRewrite(gitserver.RewriteRefsMoved, "the repo changed after the rewrite was prepared; discard it and start again", moved...)
	}
	repo := repolock.Repo{ID: req.Repo.ID, Bare: p}
	on, err := sw.Store(wctx, repo)
	if err != nil {
		return err
	}
	if on != rw.OldStore {
		return refuseRewrite(gitserver.RewriteRefsMoved, "another rewrite was applied since this one was prepared; discard it and start again")
	}
	var report gitserver.RewriteReport
	if err := json.Unmarshal(rw.Report, &report); err != nil {
		return fmt.Errorf("rewrite %s: its report: %w", rw.ID, err)
	}
	err = sw.Switch(wctx, repo, wl, rw.NewStore, func(ctx context.Context, tx refstore.Tx, refs map[string]string) error {
		if err := admin.ApplyRewrite(ctx, tx, store.Repo{ID: req.Repo.ID, Bare: p}, store.ApplyRewrite{
			ID: rw.ID, By: req.ActorULID, Reason: req.Reason, DeleteNow: req.DeleteNow, Refs: refs,
		}); err != nil {
			return err
		}
		tip := "refs/heads/" + head
		return s.opts.rewriter.CommitRewrite(ctx, tx, gitserver.AppliedRewrite{Repo: req.Repo, ID: rw.ID, ActorULID: req.ActorULID,
			Reason: req.Reason, OldTip: now[tip], NewTip: refs[tip], Rewritten: report.Rewritten})
	})
	switch {
	case errors.Is(err, store.ErrLandUnfinished), errors.Is(err, refstore.ErrStoreBusy), errors.Is(err, refstore.ErrStoreMoved):
		return refuseRewrite(gitserver.RewriteBusy, "a push or a land of this repo has not finished; try again in a moment")
	case errors.Is(err, refstore.ErrNotStaged):
		return refuseRewrite(gitserver.RewriteExpired, "this rewrite was prepared too long ago; discard it and start again")
	}
	return err
}

// CancelRewrite implements gitserver.Rewrites.
func (s *Server) CancelRewrite(ctx context.Context, repo gitserver.RepoID, id string) error {
	ctx, endSpan := tracing.Start(ctx, "gitserver.CancelRewrite")
	defer endSpan()
	p, admin, sw, err := s.rewriteParts(repo)
	if err != nil {
		return err
	}
	rec := store.Repo{ID: repo.ID, Bare: p}
	rw, err := findRewrite(ctx, admin, rec, id)
	if err != nil {
		return err
	}
	return s.cancelRewrite(ctx, admin, sw, rec, rw)
}

func (s *Server) cancelRewrite(ctx context.Context, admin store.RewriteAdmin, sw repolock.Switcher, rec store.Repo, rw store.Rewrite) error {
	// A database restored to before it was applied has it waiting still.
	// Its store then holds the repo's only current history.
	if by, _, err := sw.ReplacedBy(ctx, rw.OldStore); err != nil {
		return err
	} else if by == rw.ID {
		return refuseRewrite(gitserver.RewriteBusy, "this rewrite was applied, and the database was restored to before it; recover it instead")
	}
	err := admin.CancelRewrite(ctx, rec, rw.ID)
	if errors.Is(err, store.ErrNoRewrite) {
		return refuseRewrite(gitserver.RewriteNotFound, "no rewrite waits by that id")
	}
	if err != nil {
		return err
	}
	s.dropStaged(ctx, sw, rw.NewStore)
	return nil
}

// dropStaged lets the purge take a store no rewrite needs any more. A
// failure only costs the space until the store's own date.
func (s *Server) dropStaged(ctx context.Context, sw repolock.Switcher, id string) {
	if err := sw.Release(context.WithoutCancel(ctx), id, 0); err != nil {
		log.WarnContext(ctx, "rewrite: release an unused store; its purge date takes it", "store", id, "err", err)
	}
}

// ResumeRewrite implements gitserver.Rewrites.
func (s *Server) ResumeRewrite(ctx context.Context, req gitserver.ResumeRewriteRequest) (gitserver.Rewrite, error) {
	repo, id := req.Repo, req.ID
	ctx, endSpan := tracing.Start(ctx, "gitserver.ResumeRewrite")
	defer endSpan()
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return gitserver.Rewrite{}, err
	}
	rec := store.Repo{ID: repo.ID, Bare: p}
	rw, err := s.oneRewrite(ctx, admin, rec, id)
	if err != nil {
		return rw, err
	}
	if rw.State != gitserver.RewriteSwitched && rw.State != gitserver.RewriteUndoing {
		return rw, nil
	}
	after := context.WithoutCancel(ctx)
	nothing := func(context.Context) {}
	if req.Background {
		if err := clearFailures(after, admin, rec, rw); err != nil {
			return gitserver.Rewrite{}, err
		}
		s.finishAfter(after, repo, id, nothing)
	} else {
		s.finishNow(after, repo, id, nothing)
	}
	return s.oneRewrite(after, admin, rec, id)
}

// ListRewrites implements gitserver.Rewrites.
func (s *Server) ListRewrites(ctx context.Context, repo gitserver.RepoID) ([]gitserver.Rewrite, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ListRewrites")
	defer endSpan()
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return nil, err
	}
	all, err := admin.Rewrites(ctx, store.Repo{ID: repo.ID, Bare: p})
	if err != nil {
		return nil, err
	}
	out := make([]gitserver.Rewrite, len(all))
	for i, rw := range all {
		if out[i], err = toRewrite(rw); err != nil {
			return nil, err
		}
	}
	return out, nil
}

var fullBlobID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// RemovedFiles implements gitserver.Rewrites.
func (s *Server) RemovedFiles(ctx context.Context, repo gitserver.RepoID, blobs []string) ([]gitserver.RemovedFile, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.RemovedFiles")
	defer endSpan()
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return nil, err
	}
	files, err := admin.RemovedFiles(ctx, store.Repo{ID: repo.ID, Bare: p}, fullBlobIDs(blobs))
	return toRemovedFiles(files), err
}

// AllowRemovedFiles implements gitserver.Rewrites.
func (s *Server) AllowRemovedFiles(ctx context.Context, repo gitserver.RepoID, blobs []string, actorULID string) error {
	ctx, endSpan := tracing.Start(ctx, "gitserver.AllowRemovedFiles")
	defer endSpan()
	p, admin, _, err := s.rewriteParts(repo)
	if err != nil {
		return err
	}
	held := false
	if ids := fullBlobIDs(blobs); len(ids) > 0 {
		if held, err = admin.AllowBlobs(ctx, store.Repo{ID: repo.ID, Bare: p}, ids, actorULID); err != nil {
			return err
		}
	}
	if !held {
		return refuseRewrite(gitserver.RewriteFileNotRemoved, "no rewrite keeps a file with this id out of the repo")
	}
	return nil
}

func fullBlobIDs(blobs []string) []string {
	var out []string
	for _, id := range blobs {
		if fullBlobID.MatchString(id) {
			out = append(out, id)
		}
	}
	return out
}

func toRemovedFiles(files []store.RemovedFile) []gitserver.RemovedFile {
	out := make([]gitserver.RemovedFile, len(files))
	for i, f := range files {
		out[i] = gitserver.RemovedFile{ID: f.SHA, Path: f.Path, RewriteID: f.RewriteID, AllowedAt: f.AllowedAt, AllowedBy: f.AllowedBy}
	}
	return out
}

// AnyRewritten implements gitserver.Rewrites.
func (s *Server) AnyRewritten(ctx context.Context) (bool, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.AnyRewritten")
	defer endSpan()
	sw, err := repolock.Switchers()
	if err != nil {
		return false, err
	}
	return sw.AnyMoved(ctx)
}

// RewrittenCommits implements gitserver.Rewrites.
func (s *Server) RewrittenCommits(ctx context.Context, repo gitserver.RepoID, shas []string) (map[string]string, error) {
	if !repolock.Moved(repolock.Repo{ID: repo.ID}) {
		return nil, nil
	}
	ctx, endSpan := tracing.Start(ctx, "gitserver.RewrittenCommits")
	defer endSpan()
	p, err := s.path(repo)
	if err != nil {
		return nil, err
	}
	admin := store.Rewrites()
	if admin == nil {
		return nil, nil
	}
	return admin.RewrittenCommits(ctx, store.Repo{ID: repo.ID, Bare: p}, shas)
}

// CurrentRev implements gitserver.Rewrites.
func (s *Server) CurrentRev(ctx context.Context, repo gitserver.RepoID, rev string) (string, error) {
	if !repolock.Moved(repolock.Repo{ID: repo.ID}) {
		return "", nil
	}
	p, ok := gitserver.ParseRev(rev)
	if !ok || !gitserver.IsHexID(p.Base) {
		return "", nil
	}
	ctx, endSpan := tracing.Start(ctx, "gitserver.CurrentRev")
	defer endSpan()
	bare, err := s.path(repo)
	if err != nil {
		return "", err
	}
	admin := store.Rewrites()
	if admin == nil {
		return "", nil
	}
	rec := store.Repo{ID: repo.ID, Bare: bare}
	old := strings.ToLower(p.Base)
	if !isFullSHA(old) {
		if old, err = admin.RewrittenByPrefix(ctx, rec, old); err != nil || old == "" {
			return "", err
		}
	}
	now, err := admin.RewrittenCommits(ctx, rec, []string{old})
	if err != nil || now[old] == "" {
		return "", err
	}
	return now[old] + rev[len(p.Base):], nil
}

func (s *Server) rewriteParts(repo gitserver.RepoID) (string, store.RewriteAdmin, repolock.Switcher, error) {
	p, err := s.path(repo)
	if err != nil {
		return "", nil, nil, err
	}
	admin := store.Rewrites()
	if admin == nil {
		return "", nil, nil, errNoRewriteDB
	}
	sw, err := repolock.Switchers()
	return p, admin, sw, err
}

func rewriteExpired(created time.Time) bool { return time.Since(created) > gitserver.RewriteWait }

func findRewrite(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, id string) (store.Rewrite, error) {
	all, err := admin.Rewrites(ctx, rec)
	if err != nil {
		return store.Rewrite{}, err
	}
	for _, rw := range all {
		if rw.ID == id {
			return rw, nil
		}
	}
	return store.Rewrite{}, refuseRewrite(gitserver.RewriteNotFound, "the repo has no rewrite by that id")
}

func (s *Server) oneRewrite(ctx context.Context, admin store.RewriteAdmin, rec store.Repo, id string) (gitserver.Rewrite, error) {
	rw, err := findRewrite(ctx, admin, rec, id)
	if err != nil {
		return gitserver.Rewrite{}, err
	}
	return toRewrite(rw)
}

func toRewrite(rw store.Rewrite) (gitserver.Rewrite, error) {
	out := gitserver.Rewrite{ID: rw.ID, State: rw.State, CreatedAt: rw.CreatedAt, CreatedBy: rw.CreatedBy, AppliedAt: rw.AppliedAt,
		AppliedBy: rw.AppliedBy, UndoneAt: rw.UndoneAt, UndoneBy: rw.UndoneBy, Reason: rw.Reason, DeleteNow: rw.DeleteNow, Steps: map[string]gitserver.RewriteStep{}}
	if err := json.Unmarshal(rw.Report, &out.Report); err != nil {
		return out, fmt.Errorf("rewrite %s: its report: %w", rw.ID, err)
	}
	if rw.State != store.RewriteVerified {
		out.Report.Files = nil
		for i := range out.Report.Comments {
			out.Report.Comments[i].File = ""
		}
	}
	for name, raw := range rw.Steps {
		var step gitserver.RewriteStep
		if err := json.Unmarshal(raw, &step); err != nil {
			return out, fmt.Errorf("rewrite %s: step %s: %w", rw.ID, name, err)
		}
		out.Steps[name] = step
	}
	return out, nil
}

func (s *Server) reviewsForRewrite(ctx context.Context, rec store.Repo) ([]*store.Review, error) {
	h, err := store.Open(ctx, rec)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return store.ListReviews(ctx, h, store.Filter{})
}

// reportReviews adds to the report what becomes of the patchsets' diffs,
// and returns those that change.
func reportReviews(ctx context.Context, bare string, res *rewrite.Result, reviews []*store.Review) ([]store.PatchsetKey, error) {
	var (
		keys   []gitserver.RewrittenPatchset
		ranges []rewrite.Range
	)
	for _, r := range reviews {
		for _, ps := range r.Patchsets {
			key := gitserver.RewrittenPatchset{ReviewID: r.ReviewID, Patchset: ps.Num}
			if !res.Known(ps.TipSHA) {
				res.Report.Lost = append(res.Report.Lost, key)
				continue
			}
			if _, replaced := res.Commits[ps.TipSHA]; !replaced {
				continue
			}
			// The base its page shows the diff from: a review on the base
			// branch itself has none on record.
			base, err := patchsetOwnBase(ctx, bare, r.Origin, r.BaseBranch, r.LandedBaseSHA, ps)
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if err == nil && res.Known(base) {
				keys, ranges = append(keys, key), append(ranges, rewrite.Range{Base: base, Tip: ps.TipSHA})
			}
		}
	}
	changed, err := res.ChangedDiffs(ctx, ranges)
	if err != nil {
		return nil, err
	}
	var out []store.PatchsetKey
	for i, key := range keys {
		if !changed[i] {
			continue
		}
		num, err := strconv.Atoi(strings.TrimPrefix(key.ReviewID, "R"))
		if err != nil {
			return nil, fmt.Errorf("rewrite: review id %q: %w", key.ReviewID, err)
		}
		out = append(out, store.PatchsetKey{Review: num, Patchset: key.Patchset})
		res.Report.Diffs = append(res.Report.Diffs, key)
	}
	return out, nil
}

// leftStacks are the keys of the stacks whose manifest is in before and
// not in after.
func leftStacks(before, after map[string]string) []string {
	var out []string
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if _, kept := after[name]; kept || !strings.HasSuffix(name, "/manifest") {
			continue
		}
		if st, _, ok, err := refs.ParseStackRef(name); ok && err == nil {
			out = append(out, st.Key())
		}
	}
	return out
}

// refsAndHead reads a bare repo's refs and its default branch.
func refsAndHead(ctx context.Context, dir string) (map[string]string, string, error) {
	out, err := refs.GitOut(ctx, dir, "for-each-ref", "--format=%(objectname) %(refname)")
	if err != nil {
		return nil, "", err
	}
	all := map[string]string{}
	for line := range strings.Lines(out) {
		if oid, name, ok := strings.Cut(strings.TrimSpace(line), " "); ok {
			all[name] = oid
		}
	}
	head, err := refs.GitOut(ctx, dir, "symbolic-ref", "--short", "HEAD")
	return all, strings.TrimSpace(head), err
}

func writeFile(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}
