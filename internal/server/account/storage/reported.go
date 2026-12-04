package storage

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
)

// REPORTED SIZES (#303). The git side measures a repo after every operation
// that changes its size, with RepoBytes, and reports it; the app keeps the
// latest report per repo (account/reposizes). A Counter given those reports
// reads a repo's size from its report instead of walking it, so a push
// admission costs two indexed queries rather than a walk of every repo in
// the namespace.
//
// The numbers do not change: a report is the walk, taken when the repo last
// changed. A repo with no report (one that predates the reports until the
// startup backfill reaches it) and any failure to read the reports fall
// back to asking the git side to measure it, cached as before, so a missing
// or unreadable report never moves a number or a quota decision.

// Reported is the git side's latest reported size per repo.
type Reported interface {
	// RepoSize is ns/name's reported size; ok is false when it has none.
	RepoSize(ctx context.Context, ns, name string) (bytes int64, ok bool, err error)
	// NamespaceSizes maps every reported repo in ns to its size.
	NamespaceSizes(ctx context.Context, ns string) (map[string]int64, error)
}

// RepoBytesAt is ns/name's size: its reported size when it has one, else
// the cached measurement (RepoBytes).
func (c Counter) RepoBytesAt(ctx context.Context, ns, name string) int64 {
	if c.Reported != nil && c.Measure != nil {
		n, found, err := c.Reported.RepoSize(ctx, ns, name)
		switch {
		case err != nil:
			log.WarnContext(ctx, "reported repo size unreadable; measuring on disk", "repo", ns+"/"+name, "err", err)
		case found:
			return n
		}
	}
	return c.RepoBytes(ctx, ns, name)
}

// reportedNamespace is ns's pool consumption summed from the reports, when
// every repo registered in ns has one. ok is false otherwise (a repo not yet
// reported, or a registry or report read that failed), and NamespaceBytes
// then measures as it always has, using the reports it can.
func (c Counter) reportedNamespace(ctx context.Context, ns string) (total int64, ok bool) {
	if c.Reported == nil || c.Repos == nil || c.Measure == nil {
		return 0, false
	}
	sizes, err := c.Reported.NamespaceSizes(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "reported repo sizes unreadable; measuring on disk", "ns", ns, "err", err)
		return 0, false
	}
	rows, err := c.Repos.ListByNamespace(ctx, ns)
	if err != nil {
		return 0, false
	}
	for i := range rows {
		n, found := sizes[rows[i].Name]
		if !found {
			return 0, false
		}
		total += n
	}
	return total, true
}
