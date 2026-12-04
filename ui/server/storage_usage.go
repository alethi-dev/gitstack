package server

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/ui/views"
)

// namespaceStorageUsage is the storage pool figure the settings pages render
// for ns (#229), or the zero value (Known false, renders nothing) when there
// is no number worth showing.
//
// The zero value covers both ways that happens, and they are treated the same
// deliberately:
//
//   - No seam wired. A deployment without the storage counter has no figure.
//   - The measurement failed. httpapi.Server.NamespaceStorage returns an
//     error rather than a partial total, because a page that says "0 B of
//     2.0 GiB" while the volume is full sends the user to delete nothing.
//
// The failure is logged, not surfaced: the settings page has no useful
// action to offer for a directory read that did not complete, and an error
// banner over a storage row would read as a billing problem.
func (s *Server) namespaceStorageUsage(ctx context.Context, ns string) views.StorageUsage {
	if s.opts.NamespaceStorage == nil {
		return views.StorageUsage{}
	}
	usage, err := s.opts.NamespaceStorage(ctx, ns)
	if err != nil {
		log.ErrorContext(ctx, "namespace storage usage", "ns", ns, "err", err)
		return views.StorageUsage{}
	}
	return usage
}

// namespaceCountUsage is the repo/member/seat count figures the settings pages
// render for ns (#241), or the zero value (every row Known false, so every row
// renders nothing) when no seam is wired.
//
// There is no error to handle here, unlike the storage seam above: the counts
// are three independent reads, so httpapi.Server.NamespaceCounts logs a failed
// one at the point it happens and returns that row unknown, leaving the other
// two intact. A single error return would have forced one failed read to blank
// all three.
func (s *Server) namespaceCountUsage(ctx context.Context, ns string) views.NamespaceCounts {
	if s.opts.NamespaceCounts == nil {
		return views.NamespaceCounts{}
	}
	return s.opts.NamespaceCounts(ctx, ns)
}
