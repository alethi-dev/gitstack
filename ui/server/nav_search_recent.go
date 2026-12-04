package server

import (
	"context"
	"net/url"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The Recent group an empty search box shows: the repos and reviews the
// viewer opened lately. The browser keeps the list (shell.js records each
// repo and review page it shows) and sends it as ?recent=, newest first,
// each entry "ns/name" or "ns/name/R12". The server only renders it: every
// entry passes the same read check as any search result, so a list that
// names a repo the viewer can no longer read (or never could) shows
// nothing for it.

// navSearchRecentMax caps the Recent rows.
const navSearchRecentMax = 6

// navSearchRecentScan caps how many entries of ?recent= are read, and
// navSearchRecentParamMax its length, so a crafted list cannot make one
// request check many repos.
const (
	navSearchRecentScan     = 12
	navSearchRecentParamMax = 2048
)

// navSearchRecent renders the rows for raw, a ?recent= list.
func (s *Server) navSearchRecent(ctx context.Context, viewer *users.User, raw string) []views.NavSearchRecent {
	if raw == "" || len(raw) > navSearchRecentParamMax {
		return nil
	}
	entries := strings.Split(raw, ",")
	entries = entries[:min(len(entries), navSearchRecentScan)]
	readable := map[string]*registry.Repo{}
	seen := map[string]bool{}
	var out []views.NavSearchRecent
	for _, e := range entries {
		if len(out) == navSearchRecentMax {
			break
		}
		parts := strings.Split(e, "/")
		if seen[e] || len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && !reviewid.Valid(parts[2])) {
			continue
		}
		seen[e] = true
		ns, name := parts[0], parts[1]
		full := ns + "/" + name
		rec, checked := readable[full]
		if !checked {
			if err := gsrepo.Validate(ns, name); err == nil {
				if r, ok := s.opts.Repos.Get(ctx, ns, name); ok && authz.CanRead(viewer, r) {
					rec = r
				}
			}
			readable[full] = rec
		}
		if rec == nil {
			continue
		}
		if len(parts) == 2 {
			out = append(out, views.NavSearchRecent{
				Repo:    rec.QualifiedName(),
				URL:     navRepoURL(rec.Namespace, rec.Name),
				Private: rec.Visibility == registry.VisibilityPrivate,
			})
			continue
		}
		if row, ok := s.navSearchRecentReview(ctx, rec, parts[2]); ok {
			out = append(out, row)
		}
	}
	return out
}

// navSearchRecentReview is the row for review id in rec, from the review
// index the search keeps; ok is false when rec has no such review.
func (s *Server) navSearchRecentReview(ctx context.Context, rec *registry.Repo, id string) (views.NavSearchRecent, bool) {
	idx, err := s.loadNavReviewIndex(ctx, rec.RepoID(), "")
	if err != nil {
		log.WarnContext(ctx, "nav search recent review", "repo", rec.QualifiedName(), "err", err)
		return views.NavSearchRecent{}, false
	}
	for _, e := range idx {
		if e.ReviewID == id {
			return views.NavSearchRecent{
				Repo:     rec.QualifiedName(),
				ReviewID: id,
				Title:    e.Title,
				Status:   navSearchStatusLabel[e.Status],
				URL:      navRepoURL(rec.Namespace, rec.Name) + "/reviews/" + url.PathEscape(id),
			}, true
		}
	}
	return views.NavSearchRecent{}, false
}
