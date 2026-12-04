package views

import "context"

// NavViewer is the signed-in viewer as the console top bar shows them: the
// avatar initial, the account menu header, and the default namespace on
// pages that belong to no namespace (settings, admin, buy, feedback). Every
// field is cheap to fill: ui/server's page wrapper already resolved the
// user, and Plan and GSVersion are one indexed read each.
type NavViewer struct {
	Handle string
	// Plan is the personal namespace's plan label ("Free", "Pro",
	// "Enterprise"); "" when no plan reader is wired.
	Plan string
	// AvatarURL is the viewer's synced GitHub avatar; "" draws the initial.
	AvatarURL string
	// GSVersion is the gs version the viewer's most recently seen device
	// reported, for the copied debug info; "" when none has.
	GSVersion string
	// ChangelogUnread counts the changelog entries dated after the viewer
	// last opened What's new: the help icon's dot and the What's new row's
	// pill (whats_new.templ).
	ChangelogUnread int
	// ChangelogCard is the launch card's entry, or nil when no card is due
	// (whats_new.templ). Only pages that opt in draw it.
	ChangelogCard *ChangelogCard
}

// NavInfo is the per-request data the console top bar reads from ctx rather
// than from each page's ConsoleShellData: who is looking, and how to tell an
// org namespace from a personal one. ui/server's page wrapper stamps it on
// every full-page render (see WithNav).
type NavInfo struct {
	// Viewer is nil for a signed-out visitor.
	Viewer *NavViewer
	// NamespaceIsOrg reports whether a namespace handle names an org (its
	// avatar renders square) rather than a user (round). Nil treats every
	// namespace as personal.
	NamespaceIsOrg func(ns string) bool
	// NamespaceAvatarURL is a namespace's avatar image (a user's synced
	// GitHub avatar, or an org's); "" draws the initial. Nil draws initials
	// everywhere.
	NamespaceAvatarURL func(ns string) string
	// RepoIconURL is a repo's icon (RepoIconURL), "" for the repo glyph.
	// Nil draws the glyph everywhere.
	RepoIconURL func(ns, repo string) string
	// RepoArchive reports whether a repo is archived and whether the
	// viewer may unarchive it, for the archived banner every page of the
	// repo shows. Nil shows none.
	RepoArchive func(ns, repo string) (archived, canUnarchive bool)
	// QueueCount is the viewer's queue size when it is already known for
	// this request (a fresh cached evaluation, or the dashboard's own);
	// QueueKnown false makes the bar fetch the count after the page loads.
	QueueCount int
	QueueKnown bool
}

type navCtxKey struct{}

// WithNav returns a ctx carrying info for the console top bar.
func WithNav(ctx context.Context, info NavInfo) context.Context {
	return context.WithValue(ctx, navCtxKey{}, info)
}

// WithNavQueueCount returns a ctx whose NavInfo reports n as the known queue
// size. The dashboard uses it after evaluating the queue itself, so its bar
// needs no second fetch.
func WithNavQueueCount(ctx context.Context, n int) context.Context {
	info := navFrom(ctx)
	info.QueueCount, info.QueueKnown = n, true
	return WithNav(ctx, info)
}

// navFrom returns the NavInfo stamped on ctx; the zero value (signed out)
// when none was.
func navFrom(ctx context.Context) NavInfo {
	info, _ := ctx.Value(navCtxKey{}).(NavInfo)
	return info
}

// NavInfoForTest exposes navFrom for tests in other packages.
func NavInfoForTest(ctx context.Context) NavInfo {
	return navFrom(ctx)
}

// navNamespace is the namespace the bar's switcher shows: the page's own, or
// the signed-in viewer's personal namespace on a page that belongs to none.
// "" (no switcher) for a signed-out visitor on such a page.
func navNamespace(ctx context.Context, d ConsoleShellData) string {
	if d.Namespace != "" {
		return d.Namespace
	}
	if v := navFrom(ctx).Viewer; v != nil {
		return v.Handle
	}
	return ""
}

// navNamespaceIsOrg reports whether ns renders as an org in the bar.
func navNamespaceIsOrg(ctx context.Context, ns string) bool {
	info := navFrom(ctx)
	if info.Viewer != nil && ns == info.Viewer.Handle {
		return false
	}
	return info.NamespaceIsOrg != nil && info.NamespaceIsOrg(ns)
}

// PlanTierLabel maps a stored plan tier to its user-facing label, for
// ui/server code that labels a plan outside a template.
func PlanTierLabel(tier string) string {
	return planTierLabel(tier)
}
