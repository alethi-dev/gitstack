package local

import (
	"context"
	"strings"
	"sync"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
)

// reviewSizeCacheMaxEntries bounds reviewSizeCache. An entry is three
// ints under a key of a path, a branch name and a few ids, so this holds
// every review of a large repo in a few MiB, where the 256-entry diff
// caches would turn over on one long list.
const reviewSizeCacheMaxEntries = 1 << 14

// reviewSizeParallelism caps the git processes one ReviewSizes runs at
// once for the reviews it has no size for.
const reviewSizeParallelism = 4

// reviewSize is a reviewSizeCache entry: the size, or !ok for a diff git
// could not size (commits the repo does not have), which a list polled
// over and over would otherwise ask git about on every read.
type reviewSize struct {
	st gitserver.DiffStat
	ok bool
}

// reviewSizeCache holds the size of a review's latest patchset by
// reviewSizeKey, for ReviewSizes.
var reviewSizeCache = newSizedFIFOCache(reviewSizeCacheMaxEntries, func(v reviewSize) reviewSize { return v })

// reviewSizeKey names the diff patchsetOwnBase resolves for ps: its
// inputs, so that finding the entry needs no git. The one input it leaves
// out is the base branch's tip, which a bottom review recorded with no
// base reaches through a merge-base; that merge-base stays put as the
// base branch moves on, so the entry stays right.
func reviewSizeKey(bare string, rev *store.Review, ps store.Patchset) string {
	return strings.Join([]string{bare, rev.Origin, rev.BaseBranch, rev.LandedBaseSHA, ps.BaseSHA, ps.TipSHA}, "\x00")
}

// ReviewSizes implements gitserver.Diffs. A review it has no size for
// costs a merge-base when its patchset records no base, and one
// `git diff --numstat` unless the review page already listed that diff's
// files (fileListCache). A diff git fails to size stays unsized until the
// entry is evicted or the server restarts; a cancelled read caches
// nothing.
func (s *Server) ReviewSizes(ctx context.Context, repo gitserver.RepoID, revs []*store.Review) (map[string]gitserver.DiffStat, error) {
	ctx, endSpan := tracing.Start(ctx, "gitserver.ReviewSizes", attribute.String("repo", repo.String()), attribute.Int("reviews", len(revs)))
	defer endSpan()
	return readBare(ctx, s, repo, func(bare string) (map[string]gitserver.DiffStat, error) {
		out := make(map[string]gitserver.DiffStat, len(revs))
		var mu sync.Mutex
		g, gctx := errgroup.WithContext(ctx)
		g.SetLimit(reviewSizeParallelism)
		misses := 0
		for _, rev := range revs {
			ps, ok := pickPatchset(rev.Patchsets, 0)
			if !ok {
				continue
			}
			key := reviewSizeKey(bare, rev, ps)
			if v, hit := reviewSizeCache.get(key); hit {
				if v.ok {
					// A size read for an earlier miss may be writing.
					mu.Lock()
					out[rev.ReviewID] = v.st
					mu.Unlock()
				}
				continue
			}
			misses++
			g.Go(func() error {
				st, err := patchsetSize(gctx, bare, rev, ps)
				if err != nil {
					if gctx.Err() != nil {
						return gctx.Err()
					}
					log.WarnContext(gctx, "review sizes: latest patchset's diff size unknown", "review", rev.ReviewID, "err", err)
					reviewSizeCache.put(key, reviewSize{})
					return nil
				}
				reviewSizeCache.put(key, reviewSize{st: st, ok: true})
				mu.Lock()
				out[rev.ReviewID] = st
				mu.Unlock()
				return nil
			})
		}
		trace.SpanFromContext(ctx).SetAttributes(attribute.Int("misses", misses))
		if err := g.Wait(); err != nil {
			return nil, err
		}
		return out, nil
	})
}

// patchsetSize sizes ps's own diff as PatchsetDiff does (cachedDiffStat),
// counting from the review page's file list of that diff when it is
// cached and from numstat alone, the half of that list that holds the
// counts, when it is not. It caches no file list: a long list read would
// push the review pages' lists out of fileListCache.
func patchsetSize(ctx context.Context, bare string, rev *store.Review, ps store.Patchset) (gitserver.DiffStat, error) {
	base, err := patchsetOwnBase(ctx, bare, rev.Origin, rev.BaseBranch, rev.LandedBaseSHA, ps)
	if err != nil {
		return gitserver.DiffStat{}, err
	}
	if files, ok := fileListCache.get(diffPairKey(bare, base, ps.TipSHA)); ok {
		return statOfFiles(files), nil
	}
	out, err := gitBytes(ctx, bare, numstatArgs(base, ps.TipSHA)...)
	if err != nil {
		return gitserver.DiffStat{}, err
	}
	rows, err := gitcmd.ParseNumstatZ(out)
	if err != nil {
		return gitserver.DiffStat{}, err
	}
	var st gitserver.DiffStat
	for _, r := range rows {
		st.Files++
		st.Added += r.Added
		st.Removed += r.Removed
	}
	return st, nil
}
