package local

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/hooks/socket"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/stackref"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// DropLanes implements gitserver.Stacks, under the repo lock: for each of
// the owner's lanes, its open reviews are marked abandoned first, then its
// manifest, tip and stack description go. Records before refs, so a
// failure part way leaves at worst a lane whose reviews are closed and
// whose refs a retry deletes, never open reviews on a lane that is gone.
// Patchset pins stay, as for any abandoned review: the review pages keep
// their history. Nothing is mirrored: a lane never was.
func (st *Stacks) DropLanes(ctx context.Context, req gitserver.DropLanesRequest) (_ gitserver.DropLanesResult, err error) {
	if !req.AllOwners && !ulid.Valid(req.OwnerULID) {
		return gitserver.DropLanesResult{}, stackErr(400, "invalid_user", "not a user id", nil)
	}
	if e := textErr(map[string]string{"reason": req.Reason}); e != nil {
		return gitserver.DropLanesResult{}, e
	}
	bare, err := st.srv.path(req.Repo)
	if err != nil {
		return gitserver.DropLanesResult{}, err
	}
	defer st.srv.touchSize(req.Repo, bare)
	wl, err := lockRepo(ctx, req.Repo, bare)
	if err != nil {
		return gitserver.DropLanesResult{}, err
	}
	defer endWrite(ctx, wl, &err)
	ctx, bare = wl.Context(ctx), wl.Dir()
	h, err := store.Open(ctx, store.Repo{ID: req.Repo.ID, Bare: bare})
	if err != nil {
		return gitserver.DropLanesResult{}, internalErr("review_store", err)
	}
	defer h.Close()

	tips, manifests := refs.LaneRefPrefix+req.OwnerULID+"/", refs.LaneManifestRefPrefix+req.OwnerULID+"/"
	if req.AllOwners {
		tips, manifests = refs.LaneRefPrefix, refs.LaneManifestRefPrefix
	}
	mine := func(s refs.Stack) bool { return s.IsLane() && (req.AllOwners || s.Lane == req.OwnerULID) }
	out, err := gitBytes(ctx, bare, "for-each-ref", "--format=%(refname)", tips, manifests)
	if err != nil {
		return gitserver.DropLanesResult{}, internalErr("list_lanes", err)
	}
	lanes := map[string]refs.Stack{}
	for line := range strings.Lines(string(out)) {
		ref := strings.TrimSpace(line)
		if st, _, ok, perr := refs.ParseStackRef(ref); ok && perr == nil && mine(st) {
			lanes[st.Key()] = st
		}
	}
	// Open reviews on the owner's lanes, including a lane whose refs are
	// already gone.
	var res gitserver.DropLanesResult
	allOpen, err := store.ListReviews(ctx, h, store.Filter{Status: store.StatusOpen})
	if err != nil {
		return res, internalErr("list_reviews", err)
	}
	openOn := map[string][]*store.Review{}
	for _, rev := range allOpen {
		if st, perr := refs.ParseStackKey(rev.BranchName); perr == nil && mine(st) {
			openOn[rev.BranchName] = append(openOn[rev.BranchName], rev)
			lanes[rev.BranchName] = st
		}
	}
	now := time.Now().UTC()
	res.AbandonedOn = map[string]string{}
	for key, lane := range lanes {
		// Top first, as abandon_stack does, so no abandon hands its
		// commits to a review above it.
		open := openOn[key]
		sort.Slice(open, func(i, j int) bool { return open[i].PositionInStack > open[j].PositionInStack })
		for _, rev := range open {
			if _, err := abandonReviewAndRewriteStack(ctx, bare, h, rev.ReviewID, req.ActorULID, true, req.Reason, now); err != nil {
				// The lane goes either way: mark the review abandoned as it is.
				log.WarnContext(ctx, "drop lane: abandon", "lane", key, "review_id", rev.ReviewID, "err", err)
				if err := store.Mutate(ctx, h, rev.ReviewID, func(r *store.Review) error {
					if r.Status != store.StatusOpen {
						return nil
					}
					r.Status = store.StatusAbandoned
					r.AbandonedAt = now.Format(time.RFC3339)
					r.AbandonedReason = req.Reason
					return nil
				}); err != nil {
					return res, internalErr("abandon", fmt.Errorf("%s: %w", rev.ReviewID, err))
				}
			}
			res.Abandoned = append(res.Abandoned, rev.ReviewID)
			res.AbandonedOn[rev.ReviewID] = key
		}
		if err := socket.DeleteManifestRef(ctx, h, bare, key); err != nil && !errors.Is(err, refs.ErrNoSuchRef) {
			log.WarnContext(ctx, "drop lane: delete manifest", "lane", key, "err", err)
		}
		if err := refs.DeleteRef(ctx, bare, lane.TipRef()); err != nil {
			log.WarnContext(ctx, "drop lane: delete tip", "lane", key, "err", err)
		}
		if err := store.DeleteBranchDescription(ctx, h, key); err != nil {
			log.WarnContext(ctx, "drop lane: clear description", "lane", key, "err", err)
		}
		res.Lanes = append(res.Lanes, key)
	}
	return res, nil
}

// Lanes implements gitserver.ReviewReads: one for-each-ref over both lane
// namespaces, sorted by stack key.
func (s *Server) Lanes(ctx context.Context, repo gitserver.RepoID) ([]gitserver.Lane, error) {
	return readBare(ctx, s, repo, func(bare string) ([]gitserver.Lane, error) {
		if !mayHaveLanes(bare) {
			return nil, nil
		}
		out, err := gitBytes(ctx, bare, "for-each-ref", "--format=%(objectname) %(refname)", refs.LaneRefPrefix, refs.LaneManifestRefPrefix)
		if err != nil {
			return nil, err
		}
		byKey := map[string]*gitserver.Lane{}
		var keys []string
		for line := range strings.Lines(string(out)) {
			sha, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
			if !ok {
				continue
			}
			st, kind, ok, perr := refs.ParseStackRef(ref)
			if !ok || perr != nil || !st.IsLane() {
				continue
			}
			l, ok := byKey[st.Key()]
			if !ok {
				l = &gitserver.Lane{Key: st.Key(), OwnerULID: st.Lane, Branch: st.Branch}
				byKey[st.Key()] = l
				keys = append(keys, st.Key())
			}
			if kind == stackref.TipRef {
				l.TipSHA = sha
			} else {
				l.HasManifest = true
			}
		}
		sort.Strings(keys)
		lanes := make([]gitserver.Lane, 0, len(keys))
		for _, k := range keys {
			lanes = append(lanes, *byKey[k])
		}
		return lanes, nil
	})
}
