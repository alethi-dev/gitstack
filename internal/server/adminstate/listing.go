package adminstate

import (
	"context"
	"fmt"
	"sort"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The admin console's users and repos tables show more per row than the
// UserSummary / RepoSummary listings the JSON API and gsadmin serve. These
// readers add those columns without changing that shared output.

// NamespaceFacts is what the admin tables know about one namespace: its
// billing tier, how many repos live in it, and whether it is an org.
type NamespaceFacts struct {
	// Tier is the stored plan tier ("free" when the namespace has no plan
	// row), the same answer plans.TierFor gives.
	Tier  string
	Repos int
	Org   bool
}

// ListNamespaceFacts returns namespace -> facts for every namespace that
// has a plan row, a repo, or an org record. Three whole-table reads, never
// one query per namespace, so it is cheap enough to run per page load.
// Namespaces absent from the map are free, empty, and not orgs.
func ListNamespaceFacts(ctx context.Context, q *db.Queries) (map[string]NamespaceFacts, error) {
	out := map[string]NamespaceFacts{}
	get := func(ns string) NamespaceFacts {
		if f, ok := out[ns]; ok {
			return f
		}
		return NamespaceFacts{Tier: string(plans.TierFree)}
	}
	planRows, err := q.ListAccountPlans(ctx)
	if err != nil {
		return nil, fmt.Errorf("list account plans: %w", err)
	}
	for _, p := range planRows {
		f := get(p.Namespace)
		if p.Tier != "" {
			f.Tier = p.Tier
		}
		out[p.Namespace] = f
	}
	repoRows, err := q.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	for _, r := range repoRows {
		f := get(r.Namespace)
		f.Repos++
		out[r.Namespace] = f
	}
	orgs, err := q.ListOrgNamespaces(ctx)
	if err != nil {
		return nil, fmt.Errorf("list org namespaces: %w", err)
	}
	for _, o := range orgs {
		f := get(o.Handle)
		f.Org = true
		out[o.Handle] = f
	}
	return out, nil
}

// RepoListing is one row of the admin repos table: the shared summary plus
// the mirror timing, the on-disk size, and the open-review counts.
type RepoListing struct {
	RepoSummary
	MirrorEnabled bool
	LastMirrorAt  string
	LastMirrorErr string

	DiskBytes int64
	// OpenReviews / NeedsRebase count open reviews and the open ones
	// flagged needs-rebase. ReviewsKnown is false when the review scan
	// failed; both counts are zero then and the table shows a dash.
	OpenReviews  int
	NeedsRebase  int
	ReviewsKnown bool
}

// listingWorkers bounds how many repos ListRepoListings measures at once:
// enough to overlap the git subprocesses and directory walks, few enough
// that a cold listing cannot crowd out the git traffic it is reporting on.
const listingWorkers = 4

// ListRepoListings returns every repo as a RepoListing, ordered by ns/name
// like ListRepos. It is EXPENSIVE: per repo it scans the review metas (two
// git execs), and measures the bare
// directory through diskBytes (a walk, unless diskBytes caches). Callers
// that serve it per request must cache the result; the admin console holds
// it behind a short TTL.
//
// diskBytes is injected so the server can pass its storage counter (the
// same cached measurement the plan caps read). A failed review scan
// degrades that row to ReviewsKnown=false rather than failing the listing.
func ListRepoListings(ctx context.Context, q *db.Queries, repos Repos, diskBytes func(ns, name string) int64) ([]RepoListing, error) {
	rows, err := q.ListRepos(ctx)
	if err != nil {
		return nil, fmt.Errorf("list repos: %w", err)
	}
	handles, err := handleMap(ctx, q)
	if err != nil {
		return nil, err
	}
	counts, err := grantCounts(ctx, q)
	if err != nil {
		return nil, err
	}
	mirrors, err := mirrorHealthByRepo(ctx, q, rows)
	if err != nil {
		return nil, err
	}
	out := make([]RepoListing, len(rows))
	var g errgroup.Group
	g.SetLimit(listingWorkers)
	for i, r := range rows {
		g.Go(func() error {
			k := key(r.Namespace, r.Name)
			out[i] = repoListing(ctx, r, counts[k], mirrors[k], repos, handles, diskBytes)
			return nil
		})
	}
	_ = g.Wait()
	sort.Slice(out, func(i, j int) bool {
		return key(out[i].Namespace, out[i].Name) < key(out[j].Namespace, out[j].Name)
	})
	return out, nil
}

// repoListing measures one repo for ListRepoListings.
func repoListing(ctx context.Context, r db.Repo, collaborators int, mirror mirrorHealth, repos Repos, handles map[string]string, diskBytes func(ns, name string) int64) RepoListing {
	l := RepoListing{
		RepoSummary:   summarizeRepo(r, collaborators, handles, mirror),
		MirrorEnabled: r.GHMirrorEnabled,
		LastMirrorAt:  mirror.At,
		LastMirrorErr: mirror.Err,
	}
	if err := repo.Validate(r.Namespace, r.Name); err != nil {
		return l
	}
	l.DiskBytes = diskBytes(r.Namespace, r.Name)
	reviews, err := repos.ListReviews(ctx, RepoID(r), store.Filter{Repo: key(r.Namespace, r.Name), Status: store.StatusOpen})
	if err != nil {
		return l
	}
	l.ReviewsKnown = true
	for _, rev := range reviews {
		l.OpenReviews++
		if rev.NeedsRebase {
			l.NeedsRebase++
		}
	}
	return l
}
