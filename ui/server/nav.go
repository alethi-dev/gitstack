package server

import (
	"context"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/namespace"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The console top bar: the per-request data every full page carries (who is
// looking, and which namespaces are orgs). Everything here must stay cheap,
// since it runs on every page render; the bar's dropdown and popover bodies
// load lazily from their own fragment endpoints.

// navInfo builds the top bar's per-request data for viewer (nil when signed
// out). It costs one indexed plan read for a signed-in viewer plus a cache
// lookup for the queue badge (see nav_queue.go); the org lookup behind
// NamespaceIsOrg only runs if the bar renders a namespace that is neither
// the viewer's own nor one of their orgs.
func (s *Server) navInfo(ctx context.Context, viewer *users.User) views.NavInfo {
	info := views.NavInfo{NamespaceIsOrg: func(ns string) bool {
		if viewer != nil {
			if _, member := viewer.OrgMemberships[ns]; member {
				return true
			}
		}
		if s.opts.OrgNamespaces == nil {
			return false
		}
		_, isOrg := s.opts.OrgNamespaces.ByHandle(ctx, ns)
		return isOrg
	}}
	info.NamespaceAvatarURL = s.navNamespaceAvatars(ctx, viewer)
	info.RepoIconURL = s.navRepoIcon(ctx)
	info.RepoArchive = s.navRepoArchive(ctx, viewer)
	if viewer == nil {
		return info
	}
	info.Viewer = &views.NavViewer{
		Handle:    viewer.Handle,
		Plan:      s.navPlanLabel(ctx, viewer.Handle),
		AvatarURL: viewer.GitHubAvatarURL,
		GSVersion: s.opts.Devices.LatestClientVersion(ctx, viewer.ULID),
		// In-memory entries against the seen time already on the viewer:
		// no extra read.
		ChangelogUnread: changelog.UnreadCount(s.opts.Changelog, changelogSeenAt(viewer, s.opts.ChangelogNow())),
		ChangelogCard:   changelogCard(s.opts.Changelog, viewer, s.opts.ChangelogNow()),
	}
	info.QueueCount, info.QueueKnown = s.cachedQueueCount(viewer)
	return info
}

// navNamespaceAvatars returns the bar's namespace avatar lookup: the
// viewer's own synced GitHub avatar for their namespace, otherwise the
// owner's (a user's GitHub avatar or an org's). The bar draws at most a
// couple of namespaces, and each is resolved at most once per request.
func (s *Server) navNamespaceAvatars(ctx context.Context, viewer *users.User) func(ns string) string {
	seen := map[string]string{}
	return func(ns string) string {
		if viewer != nil && ns == viewer.Handle {
			return viewer.GitHubAvatarURL
		}
		if avatar, ok := seen[ns]; ok {
			return avatar
		}
		var avatar string
		if s.opts.Users != nil && s.opts.OrgNamespaces != nil {
			if owner, ok := namespace.Resolve(ctx, s.opts.Users, s.opts.OrgNamespaces, ns); ok {
				avatar = owner.AvatarURL
			}
		}
		seen[ns] = avatar
		return avatar
	}
}

// navRepoIcon returns the bar's repo icon lookup. The bar names the
// page's own repo, which the page already read (the registry keeps it for
// the request), and the icon route checks access again on its own.
func (s *Server) navRepoIcon(ctx context.Context) func(ns, repo string) string {
	return func(ns, repo string) string {
		if s.opts.Repos == nil {
			return ""
		}
		rec, ok := s.opts.Repos.Get(ctx, ns, repo)
		if !ok {
			return ""
		}
		return views.RepoIconURL(rec.Namespace, rec.Name, rec.IconVersion)
	}
}

// navRepoArchive returns the archived banner's lookup: whether the page's
// repo is archived, and whether viewer may unarchive it (the repo's
// admins). The page already read the repo, which the registry keeps for
// the request.
func (s *Server) navRepoArchive(ctx context.Context, viewer *users.User) func(ns, repo string) (bool, bool) {
	return func(ns, repo string) (bool, bool) {
		if s.opts.Repos == nil {
			return false, false
		}
		rec, ok := s.opts.Repos.Get(ctx, ns, repo)
		if !ok || !rec.Archived() {
			return false, false
		}
		return true, authz.CanAdmin(viewer, rec)
	}
}

// navPlanLabel is ns's plan as the bar labels it, or "" when no plan reader
// is wired or the read fails (the bar then leaves the plan out).
func (s *Server) navPlanLabel(ctx context.Context, ns string) string {
	if s.opts.Plans == nil {
		return ""
	}
	tier, err := s.opts.Plans.Tier(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "nav plan tier", "ns", ns, "err", err)
		return ""
	}
	return views.PlanTierLabel(string(tier))
}
