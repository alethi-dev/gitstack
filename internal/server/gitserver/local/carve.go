package local

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// CarveReview implements gitserver.Stacks for POST /api/v1/reviews (gs
// review create). It holds the repo lock from the branch check through the
// save, as the handler it replaced did: split, abandon and land renumber
// stack positions, so the open-review count and the save must see a
// settled stack or the new review can mint a colliding position.
func (st *Stacks) CarveReview(ctx context.Context, req gitserver.CarveRequest) (_ gitserver.ReviewRecord, err error) {
	if e := st.authorizeStack(ctx, req.Repo, req.AuthorULID, req.Branch); e != nil {
		return gitserver.ReviewRecord{}, e
	}
	if code, msg, ok := store.CheckMergeKind(req.MergeKind); !ok {
		return gitserver.ReviewRecord{}, stackErr(400, code, msg, nil)
	}
	if e := textErr(map[string]string{"title": req.Title}); e != nil {
		return gitserver.ReviewRecord{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	defer st.srv.touchSize(req.Repo, bare)
	var owed []gitserver.Event
	defer func() { st.srv.publishOwed(ctx, owed) }()
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.ReviewRecord{}, internalErr("review_store", err)
	}
	defer h.Close()
	// The new review goes on top of the branch's stack as its records say,
	// and a requested base is checked against that base's records: both
	// must include whatever the branches still owe.
	base := req.Base
	if base == req.DefaultBranch {
		base = ""
	}
	if owed, err = catchUpFirst(ctx, h, req.Repo, bare, req.DefaultBranch, req.Branch, base); err != nil {
		return gitserver.ReviewRecord{}, catchUpStackErr(err)
	}
	if _, found, err := revParseVerify(ctx, bare, refs.StackTipRef(req.Branch)); err != nil || !found {
		return gitserver.ReviewRecord{}, stackErr(404, "branch_not_found", "no such branch on server", nil)
	}
	rec, version, err := carveLocked(ctx, bare, h, req)
	if err != nil {
		return gitserver.ReviewRecord{}, err
	}
	return gitserver.ReviewRecord{Review: *rec, Version: version}, nil
}

// carveLocked writes the record of a new open review on top of req.Branch's
// stack, with no patchset, and returns it with its version. CarveReview
// checks the branch exists first; an API commit (CommitFiles) carves for a
// branch its own push creates. The caller holds the repo lock and h, the
// repo's review store handle.
func carveLocked(ctx context.Context, bare string, h *store.Handle, req gitserver.CarveRequest) (*store.Review, string, error) {
	repoQual := req.Repo.String()
	base, err := carveBase(ctx, h, bare, req.Branch, req.Base, req.DefaultBranch)
	if err != nil {
		return nil, "", err
	}
	author := req.AuthorULID
	if author == "" {
		author = refs.SystemULID
	}
	mergeKind := req.MergeKind
	if mergeKind == "" {
		mergeKind = store.MergeKindSquash
	}
	// The stack's membership, from its manifest, before the unit of work
	// (no git inside it). Then, in one unit: close any position gaps so the
	// new review lands above the current top, take its position and number,
	// and save it. On Postgres the carve happens whole or not at all.
	rows, err := store.ManifestRows(ctx, bare, req.Branch)
	if err != nil {
		return nil, "", internalErr("compact_positions", err)
	}
	var (
		rec     *store.Review
		version string
	)
	if err := store.Apply(ctx, h, func(w store.Writer) error {
		if err := store.CompactOpenPositionsIn(ctx, w, rows, repoQual, req.Branch); err != nil {
			return unitStep("compact_positions", err)
		}
		// The new review goes on top of the stack. Strays (open reviews whose
		// manifest row a push dropped) hold no position, so they
		// never push it up.
		position, err := store.NextOpenPositionIn(ctx, w, rows, repoQual, req.Branch)
		if err != nil {
			return unitStep("list", err)
		}
		num, err := w.AllocateReviewID(ctx)
		if err != nil {
			return unitStep("allocator", err)
		}
		rec = &store.Review{
			ReviewID:         fmt.Sprintf("R%d", num),
			Repo:             repoQual,
			BranchName:       req.Branch,
			BaseBranch:       base,
			PositionInStack:  position,
			AuthorULID:       author,
			Title:            req.Title,
			Status:           store.StatusOpen,
			CreatedAt:        time.Now().UTC().Format(time.RFC3339),
			DefaultMergeKind: mergeKind,
		}
		// A new review starts from the stack's reviewer list.
		if err := store.SeedReviewers(ctx, w, rec); err != nil {
			return unitStep("reviewers", err)
		}
		if version, err = w.SaveReview(ctx, rec, ""); err != nil {
			return unitStep("save", err)
		}
		return nil
	}); err != nil {
		return nil, "", unitErr("save", err)
	}
	return rec, version, nil
}

// carveBase picks the base branch of a review carved on branch: the base
// the branch's open reviews already carry, else the requested one, else
// the repo default. A requested base that differs from the stack's is
// refused (the stack was likely retargeted elsewhere; gs sync adopts
// that). A new base must pass store.CheckStackBase, a carried one only has
// to exist, and the first review on a branch may not start a stack on
// another stack's base (store.CheckStackHome). The caller holds the repo
// lock and h.
func carveBase(ctx context.Context, h *store.Handle, bare, branch, requested, repoDefault string) (string, error) {
	stored, err := store.StoredStackBase(ctx, h, bare, branch)
	if err != nil {
		return "", internalErr("stack_base", err)
	}
	base := repoDefault
	switch {
	case stored != "" && requested != "" && requested != stored:
		return "", stackErr(409, "base_mismatch", fmt.Sprintf(
			"this stack lands into %s on the server, not %s; run gs sync (the stack may have been retargeted)", stored, requested), nil)
	case stored != "":
		base = stored
	case requested != "":
		base = requested
	}
	if stored == "" {
		err = store.CheckStackHome(ctx, h, branch)
	}
	if err == nil {
		switch base {
		case repoDefault:
		case stored:
			err = store.CheckStoredBase(ctx, bare, base)
		default:
			err = store.CheckStackBase(ctx, h, bare, branch, base, reviewpolicy.ManagedChecker(ctx, bare, repoDefault))
		}
	}
	if err != nil {
		var be *store.BaseError
		if errors.As(err, &be) {
			return "", stackErr(409, "bad_base", be.Msg, nil)
		}
		return "", internalErr("stack_base", err)
	}
	return base, nil
}
