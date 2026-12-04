package views

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// renderShell renders a console shell with an empty page under info (the
// top bar's per-request viewer data) and returns the parsed document.
func renderShell(t *testing.T, ctx context.Context, info *NavInfo, d ConsoleShellData) htmltest.Node {
	t.Helper()
	ctx = theme.WithTheme(ctx, theme.Dark)
	if info != nil {
		ctx = WithNav(ctx, *info)
	}
	var buf bytes.Buffer
	if err := ConsoleShell(d).Render(ctx, &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return htmltest.Parse(t, buf.String())
}

// renderTopBar renders a console shell and returns just its top bar.
func renderTopBar(t *testing.T, info *NavInfo, d ConsoleShellData) htmltest.Node {
	t.Helper()
	return renderShell(t, context.Background(), info, d).One("header[data-console-topbar]")
}

func signedInNav() *NavInfo {
	return &NavInfo{
		Viewer:         &NavViewer{Handle: "alice", Plan: "Pro"},
		NamespaceIsOrg: func(ns string) bool { return ns == "acme" },
	}
}

// hasClass reports whether n's class list carries token. Tests use it only
// for the few classes that encode an accessibility contract, never for
// looks.
func hasClass(n htmltest.Node, token string) bool {
	return slices.Contains(strings.Fields(n.Attr("class")), token)
}

// A repo page shows namespace / repo and nothing deeper: the review or
// commit title is page content, not bar content.
func TestTopBarRepoPageShowsNamespaceAndRepoSwitchers(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "R1 title", CSRF: "tok", Namespace: "acme", Repo: "widgets"})
	bar.Assert(
		`nav[aria-label="Location"]`,
		// Each name is a plain link; a separate chevron opens its menu.
		`a[href="/acme"][data-nav-namespace="acme"]`,
		`details[data-nav-menu="namespace"] > summary[aria-label="Switch namespace"]`,
		`[data-nav-menu="namespace"] [hx-get="/-/nav/namespaces?current=acme"][hx-trigger="toggle once from:closest details"]`,
		`a[href="/acme/widgets"][data-nav-repo="widgets"]`,
		`details[data-nav-menu="repo"] > summary[aria-label="Switch repository"]`,
		`[data-nav-menu="repo"] [hx-get="/-/nav/repos?current=widgets&ns=acme"][hx-trigger="toggle once from:closest details"]`,
		// An org namespace draws the org avatar.
		`a[data-nav-namespace="acme"] [data-nav-avatar="org"]`,
	)
	bar.AssertNone(`script`)
	if strings.Contains(bar.Text(), "R1 title") {
		t.Errorf("the page title leaked into the top bar: %q", bar.Text())
	}
}

// The menus stay in their own <details> so the name links never open them.
func TestTopBarSwitcherMenusExcludeNameLinks(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: "widgets"})
	bar.Assert(`[data-nav-switcher="namespace"] [data-nav-namespace]`, `[data-nav-switcher="repo"] [data-nav-repo]`)
	bar.AssertNone(
		`[data-nav-menu="namespace"] [data-nav-namespace]`,
		`[data-nav-menu="repo"] [data-nav-repo]`,
	)
}

// A page outside any repo (the dashboard, settings) offers the viewer's
// namespace and a "Repositories" picker.
func TestTopBarGlobalPageDefaultsToViewerNamespace(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "Settings", CSRF: "tok"})
	bar.Assert(
		`a[href="/alice"][data-nav-namespace="alice"]`,
		`summary[aria-label="Switch namespace"]`,
		// The personal namespace draws the person avatar.
		`a[data-nav-namespace="alice"] [data-nav-avatar="person"]`,
		`[data-nav-menu="repo"] [hx-get="/-/nav/repos?ns=alice"]`,
	)
	bar.AssertText(`summary[aria-label="Pick a repository"]`, "Repositories")
}

// The search is a trigger button plus a hidden input and results panel; on
// a repo page the panel defaults to This repo and sends the repo along.
func TestTopBarSearchOnRepoPage(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: "widgets"})
	bar.Assert(
		`[data-global-search]`,
		`button[data-global-search-trigger][aria-label="Search repos, reviews, and files"][aria-keyshortcuts="Meta+K Control+K"][aria-controls="global-search-popup"]`,
		`#global-search-popup[hidden][data-global-search-popup]`,
		`input[role="combobox"][hx-get="/-/nav/search"][hx-trigger="input changed delay:150ms, search-refresh delay:50ms"][hx-target="#global-search-results"][hx-include="#global-search-params"][hx-sync="this:replace"]`,
		`#global-search-params input[name="kind"][value="all"]`,
		`#global-search-params input[name="scope"][value="all"]`,
		`#global-search-params input[name="repo"][value="acme/widgets"]`,
		`button[data-search-kind="all"][aria-pressed="true"][tabindex="-1"]`,
		`button[data-search-kind="reviews"][aria-pressed="false"]`,
		`button[data-search-kind="repos"][aria-pressed="false"]`,
		`button[data-search-kind="files"][aria-pressed="false"]`,
		`[role="radiogroup"][aria-label="Search scope"]`,
		`button[role="radio"][data-search-scope="repo"][aria-checked="false"][tabindex="-1"]`,
		`button[role="radio"][data-search-scope="all"][aria-checked="true"][tabindex="-1"]`,
		`#global-search-results[role="listbox"]`,
		`[data-search-hint]`,
		`[data-search-keyhints] [data-nav-shortcut-alt="Ctrl"]`,
	)
	for sel, want := range map[string]string{
		`[data-search-kind="all"]`:     "All",
		`[data-search-kind="reviews"]`: "Reviews",
		`[data-search-kind="repos"]`:   "Repos",
		`[data-search-kind="files"]`:   "Files",
		`[data-search-scope="repo"]`:   "This repo",
		`[data-search-scope="all"]`:    "Everywhere",
	} {
		bar.AssertText(sel, want)
	}
	hints := bar.One(`[data-search-keyhints]`).Text()
	// The glyphs no IBM Plex face carries are drawn, never left to a
	// fallback font.
	if strings.ContainsAny(hints, "⌘↵⇧") {
		t.Errorf("key hints %q draw ⌘ ↵ ⇧ as text", hints)
	}
	for _, want := range []string{"next", "type"} {
		if !strings.Contains(hints, want) {
			t.Errorf("key hints %q missing %q", hints, want)
		}
	}
	// The scope switch is pointer-only: no key hint for it.
	if strings.Contains(hints, "scope") {
		t.Errorf("key hints %q offer a scope key", hints)
	}
	bar.AssertNone(`script`)
	if strings.ContainsRune(bar.HTML(), '—') {
		t.Error("the top bar carries an em dash")
	}
}

// The trigger carries the long label, a short "Search" for a compact bar,
// and its shortcut hint; CSS picks which show at a given width.
func TestTopBarSearchTriggerLabels(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: "widgets"})
	trigger := bar.One(`[data-global-search-trigger]`)
	if !strings.Contains(trigger.Text(), "Search repos, reviews, and files") {
		t.Errorf("trigger text = %q; want the long label", trigger.Text())
	}
	trigger.AssertText(`[data-nav-search-short]`, "Search")
	trigger.AssertText(`[data-nav-shortcut-hint]`, "⌘K")
}

// Off a repo page the search starts (and stays) Everywhere: no scope
// toggle, no repo field.
func TestTopBarSearchOffRepoPage(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	bar.Assert(`[data-global-search-trigger]`, `input[name="scope"][value="all"]`)
	bar.AssertNone(`input[name="repo"]`, `[data-search-scope]`, `[aria-label="Search scope"]`)
}

// A signed-out visitor gets no search: every result is scoped to what the
// viewer can read, and the endpoint refuses anonymous requests.
func TestTopBarSignedOutHasNoSearch(t *testing.T) {
	bar := renderTopBar(t, nil, ConsoleShellData{Title: "x", Namespace: "acme", Repo: "widgets"})
	bar.AssertNone(`[data-global-search]`, `[hx-get="/-/nav/search"]`)
}

// The account menu replaces the old flat session links.
func TestTopBarAccountMenu(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	menu := bar.One(`details[data-nav-menu="account"]`)
	menu.Assert(
		`summary[aria-label="Account menu for alice"]`,
		`a[href="/dashboard"]`,
		`a[href="/settings"][hx-boost="false"]`,
		`a[href="/settings#billing"][hx-boost="false"]`,
		`a[href="/settings#devices"][hx-boost="false"]`,
		`[role="radiogroup"] [data-theme-set="dark"][aria-checked="true"]`,
		`[role="radiogroup"] [data-theme-set="light"][aria-checked="false"]`,
		`[role="radiogroup"] [data-palette-set="default"][aria-checked="true"]`,
		`[role="radiogroup"] [data-palette-set="vivid"][aria-checked="false"]`,
		`a[href="/docs/getting-started"][hx-boost="false"]`,
		`[hx-get="/_feedback/panel"]`,
		`a[href="/_feedback/board"]`,
		`form[method="post"][action="/logout"][hx-boost="false"] [data-nav-sign-out]`,
	)
	if !strings.Contains(menu.Text(), "Personal namespace · Pro") {
		t.Errorf("account menu text %q does not name the plan", menu.Text())
	}
	bar.Assert(`[data-nav-menu="help"]`)
	bar.AssertNone(`a[href="/login"]`, `script`, `[data-admin-nav]`, `[data-admin-menu-dot]`)
}

// A site admin gets the Admin entry ahead of the other viewer controls, an
// Admin row in the account menu, and, while something needs a look, a dot
// on the avatar that its label spells out.
func TestTopBarAdminEntry(t *testing.T) {
	ctx := WithAdminNav(context.Background(), AdminNav{
		State:   "warn",
		Label:   "Admin, 1 thing needs a look",
		Summary: "1 thing needs a look",
		Ratio:   "7/8 ok",
	})
	doc := renderShell(t, ctx, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	bar := doc.One("header[data-console-topbar]")
	bar.Assert(
		`[data-admin-nav]`,
		`[data-admin-nav-dot="warn"]`,
		`[data-admin-popover]`,
		`[data-admin-menu-dot="warn"]`,
		`summary[aria-label="Account menu for alice, admin: 1 thing needs a look"]`,
	)
	for _, want := range []string{"Open admin", "1 thing needs a look, 7/8 ok"} {
		if !strings.Contains(bar.Text(), want) {
			t.Errorf("top bar text missing %q", want)
		}
	}
	if n := bar.Count(`[data-admin-nav-link]`); n != 2 {
		t.Errorf("admin links = %d; want 2 (bar entry and account menu row)", n)
	}
	// Document order: the admin entry comes before the queue.
	order := bar.All(`[data-admin-nav], [data-nav-menu="queue"]`)
	if len(order) < 2 {
		t.Fatalf("admin entry or queue missing")
	}
	if _, isAdmin := order[0].LookupAttr("data-admin-nav"); !isAdmin {
		t.Error("admin entry does not come before the queue")
	}
	doc.Assert(`script[src^="/static/admin-nav.js"]`)
}

// The palette switch marks the palette the request carries, independent of
// the theme.
func TestTopBarPaletteSwitchMarksVivid(t *testing.T) {
	ctx := theme.WithPalette(context.Background(), theme.Vivid)
	menu := renderShell(t, ctx, signedInNav(), ConsoleShellData{Title: "x"}).One(`details[data-nav-menu="account"]`)
	menu.Assert(
		`[role="radiogroup"] [data-palette-set="vivid"][aria-checked="true"]`,
		`[role="radiogroup"] [data-palette-set="default"][aria-checked="false"]`,
		`[role="radiogroup"] [data-theme-set="dark"][aria-checked="true"]`,
	)
}

// A signed-out visitor gets plain location links, a help menu that carries
// the theme switch, and Sign in; no account menu, no feedback row.
func TestTopBarSignedOut(t *testing.T) {
	bar := renderTopBar(t, nil, ConsoleShellData{Title: "x", Namespace: "acme", Repo: "widgets"})
	bar.Assert(
		`a[href="/acme"][data-nav-namespace="acme"]`,
		`a[href="/acme/widgets"][data-nav-repo="widgets"]`,
		`[data-nav-menu="help"] [data-theme-set="light"]`,
		`[data-nav-menu="help"] [data-palette-set="vivid"]`,
		`a[href="/login"][hx-boost="false"][data-nav-sign-in]`,
		`a[data-nav-brand][href="/"][hx-boost="false"]`,
	)
	bar.AssertNone(
		`[data-nav-menu="account"]`,
		`[data-nav-menu="namespace"]`,
		`[data-nav-menu="repo"]`,
		`[hx-get="/_feedback/panel"]`,
		`form[action="/logout"]`,
	)
}

// A signed-out visitor on a page outside any namespace gets no location.
func TestTopBarSignedOutGlobalPageHasNoLocation(t *testing.T) {
	bar := renderTopBar(t, nil, ConsoleShellData{Title: "x"})
	bar.AssertNone(`[aria-label="Location"]`)
}

// A long repo name renders in full; CSS truncates it.
func TestTopBarLocationKeepsLongNames(t *testing.T) {
	long := strings.Repeat("very-long-repository-name-", 6)
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: long})
	bar.AssertText(`[data-nav-switcher="repo"] a[data-nav-repo]`, long)
}

// The queue button renders a known count directly and otherwise defers the
// badge to its fragment; the popover body always loads on open.
func TestTopBarQueueButton(t *testing.T) {
	unknown := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	queue := unknown.One(`details[data-nav-menu="queue"]`)
	if got := queue.One("summary").Text(); got != "Queue" {
		t.Errorf("queue summary text = %q; want Queue", got)
	}
	queue.Assert(
		`span#nav-queue-count[hidden][hx-get="/-/nav/queue/count"][hx-trigger="load"][hx-swap="outerHTML"]`,
		`[hx-get="/-/nav/queue"][hx-trigger="nav-open"][data-nav-refresh]`,
	)

	known := signedInNav()
	known.QueueCount, known.QueueKnown = 5, true
	bar := renderTopBar(t, known, ConsoleShellData{Title: "x", CSRF: "tok"})
	bar.Assert(`[data-nav-queue-count="5"]:not([hidden])`)
	if got := bar.One(`[data-nav-queue-count="5"]`).Text(); !strings.HasSuffix(got, "5 waiting on you") {
		t.Errorf("queue badge text = %q; want the count and its spoken label", got)
	}
	bar.AssertNone(`[hx-get="/-/nav/queue/count"]`)

	known.QueueCount = 0
	zero := renderTopBar(t, known, ConsoleShellData{Title: "x", CSRF: "tok"})
	zero.Assert(`[data-nav-queue-count="0"][hidden]`)

	signedOut := renderTopBar(t, nil, ConsoleShellData{Title: "x"})
	signedOut.AssertNone(`[data-nav-menu="queue"]`, `#nav-queue-count`)
}

// On narrow screens two labels leave the screen but must stay in the
// accessibility tree: the namespace chip's name (the chip keeps only its
// avatar, which is aria-hidden) and the Queue label (the button keeps its
// icon). Hiding either with display:none would leave a control with no
// accessible name, so these two class checks are an accessibility contract,
// not styling.
func TestTopBarNarrowScreenKeepsAccessibleNames(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme", Repo: "widgets"})
	var name htmltest.Node
	for _, span := range bar.All(`a[data-nav-namespace="acme"] > span`) {
		if span.Text() == "acme" && !span.Has("*") {
			name = span
		}
	}
	if !hasClass(name, "max-console:sr-only") {
		t.Errorf("namespace name should go sr-only on narrow screens, class=%q", name.Attr("class"))
	}
	label := bar.One(`[data-nav-menu="queue"] > summary > span:first-of-type`)
	if label.Text() != "Queue" || !hasClass(label, "max-xl:sr-only") {
		t.Errorf("Queue label should go sr-only below xl: %q class=%q", label.Text(), label.Attr("class"))
	}
}

// A synced GitHub avatar draws over the initial on the avatar button, the
// account menu header, and the namespace chip; without one the initial
// stands alone.
func TestTopBarAvatarsUseSyncedImages(t *testing.T) {
	const aliceImg = `img[src="https://avatars.githubusercontent.com/u/1"][data-remove-on-error]`
	const acmeImg = `img[src="https://avatars.githubusercontent.com/u/2"]`
	info := signedInNav()
	info.Viewer.AvatarURL = "https://avatars.githubusercontent.com/u/1"
	info.NamespaceAvatarURL = func(ns string) string {
		return map[string]string{
			"alice": "https://avatars.githubusercontent.com/u/1",
			"acme":  "https://avatars.githubusercontent.com/u/2",
		}[ns]
	}

	// Their own namespace: the chip and both account avatars use the image.
	bar := renderTopBar(t, info, ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "alice"})
	if n := bar.Count(aliceImg); n != 3 {
		t.Errorf("alice's avatar image appears %d times; want 3 (chip, button, menu header)", n)
	}

	// An org's namespace uses the org's image.
	bar = renderTopBar(t, info, ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "acme"})
	bar.Assert(`a[data-nav-namespace="acme"] ` + acmeImg)

	// No synced image: initials only.
	bar = renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok", Namespace: "alice"})
	bar.AssertNone(`img`)
}

// A key label splits into its drawn glyphs and the text between them.
func TestNavKeySegs(t *testing.T) {
	for key, want := range map[string][]string{
		"tab":  {"tab"},
		"⇧tab": {"⇧", "tab"},
		"⌘↵":   {"⌘", "↵"},
		"↑↓":   {"↑↓"},
		"a⌘b":  {"a", "⌘", "b"},
	} {
		if got := navKeySegs(key); !slices.Equal(got, want) {
			t.Errorf("navKeySegs(%q) = %q; want %q", key, got, want)
		}
	}
}
