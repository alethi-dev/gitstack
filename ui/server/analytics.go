package server

import (
	"context"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/analytics"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

// page wraps an HTML handler so pageHead can render the PostHog meta tags +
// script and so templates can gate signed-in-only chrome. It always stamps
// views.WithSignedIn (so the feedback entry points only render for authenticated
// visitors), stamps views.AdminNav for site admins (the top bar's Admin
// entry, from the cached health roll-up), views.WithNav (the console top
// bar's viewer data), views.WithPageURL (the canonical and share tags),
// views.WithPageImage (a public repo's card on its pages, else the
// console card; withPageCard) and views.WithShareCampaign (the utm_* tags og:url keeps), views.WithLoginNext
// (the page Sign in returns to), and additionally stamps views.AnalyticsInfo (key,
// manifest-resolved script URL, current user, route pattern) when analytics
// is enabled.
func (s *Server) page(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, _, signedIn := s.currentUser(r)
		ctx := s.withAdminNav(views.WithSignedIn(r.Context(), signedIn), u, r.URL.Path)
		ctx = views.WithNav(ctx, s.navInfo(ctx, u))
		ctx = views.WithLoginNext(ctx, r.URL.RequestURI())
		if base, err := s.trustedBaseURL(r); err == nil {
			ctx = views.WithPageURL(ctx, views.PageURL{Origin: base, Path: r.URL.EscapedPath()})
		}
		ctx = s.withPageCard(ctx, r)
		ctx = views.WithShareCampaign(ctx, analytics.UTMQuery(r.URL.Query()))
		if s.opts.Analytics.Enabled() {
			info := views.AnalyticsInfo{
				Key:   s.opts.Analytics.Key(),
				Src:   s.widgetSrc("analytics"),
				Route: routePattern(r),
			}
			if signedIn {
				info.UserULID = u.ULID
				info.UserHandle = u.Handle
			} else {
				info.Country = analytics.VisitorCountry(r)
			}
			ctx = views.WithAnalytics(ctx, info)
		}
		next(w, r.WithContext(ctx))
	}
}

// withAdminNav stamps the session nav's Admin entry for a site admin and
// returns ctx unchanged for anyone else, so non-admin pages render exactly as
// they would without the admin surface.
func (s *Server) withAdminNav(ctx context.Context, u *users.User, path string) context.Context {
	if u == nil || !u.IsAdmin {
		return ctx
	}
	return views.WithAdminNav(ctx, adminNavInfo(s.adminHealth.Get(ctx), path))
}

// routePattern is the chi route pattern r matched (/{ns}/{repo}/reviews/{id}),
// or "" outside a chi router. It names the page in browser analytics without
// the raw path's ids and tokens; htmx responses carry it in X-GS-Route
// (internal/server/httpapi/route_header.go).
func routePattern(r *http.Request) string {
	if rctx := chi.RouteContext(r.Context()); rctx != nil {
		return rctx.RoutePattern()
	}
	return ""
}
