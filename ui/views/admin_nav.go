package views

import "context"

// AdminNav is the site-admin entry in the top bar: the cached overall health
// state behind its status dot, plus what the hover/focus popover and the
// account menu's Admin row show. ui/server's page wrapper stamps it on
// the request context only for site admins (WithAdminNav), so a non-admin's
// page never carries the link, the dot, the popover, or the shortcut script.
type AdminNav struct {
	// State is the overall health state: "ok" | "warn" | "fail".
	State string
	// Label is the link's accessible name, e.g. "Admin, 1 thing needs a
	// look", so the dot's meaning never rests on color.
	Label string
	// Summary is the overall line ("All systems normal", "1 thing needs a
	// look") and Ratio the healthy count ("7/8 ok").
	Summary string
	Ratio   string
	// Attention is the first "needs a look" sentence and AttentionURL where
	// it links (the check's destination, else the overview). Empty when
	// every check is OK.
	Attention    string
	AttentionURL string
	// Mini stats for the popover; "-" when the report is unavailable.
	// Cache is the repo caches' share of their budget.
	Uptime   string
	Cache    string
	Active1d string
	// Current marks the link aria-current while an /admin page is open.
	Current bool
}

type adminNavCtxKey struct{}

// WithAdminNav returns a ctx carrying the admin nav entry. Stamped by
// ui/server's page wrapper for site admins only, the same no-threading
// approach as WithSignedIn.
func WithAdminNav(ctx context.Context, nav AdminNav) context.Context {
	return context.WithValue(ctx, adminNavCtxKey{}, nav)
}

// adminNavFrom reports the admin nav entry, and false for everyone who is
// not a site admin (or a direct template render in a test).
func adminNavFrom(ctx context.Context) (AdminNav, bool) {
	nav, ok := ctx.Value(adminNavCtxKey{}).(AdminNav)
	return nav, ok
}

// navAccountLabel is the avatar button's accessible name. For an admin with
// something needing a look it appends the status the avatar's dot shows;
// everyone else gets the plain label.
func navAccountLabel(ctx context.Context, handle string) string {
	label := "Account menu for " + handle
	if navAccountAdminDotShown(ctx) {
		nav, _ := adminNavFrom(ctx)
		return label + ", admin: " + nav.Summary
	}
	return label
}

// navAccountAdminDotShown reports whether the avatar carries the admin dot:
// the viewer is a site admin and the admin state is not OK.
func navAccountAdminDotShown(ctx context.Context) bool {
	nav, ok := adminNavFrom(ctx)
	return ok && nav.State != "ok"
}
