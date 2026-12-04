package designkit

import (
	"context"
	"io"

	"github.com/a-h/templ"

	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/views"
)

// The pages the console cards are cut from. They belong to the demo
// (internal/server/demoseed): the demo user's dashboard and demo/acme-pay,
// whose add-auth stack (R22-R24) has a resolved thread on R23 and an open
// one on R24, viewed by its owner; the issue comes from the test's fixture
// GitHub projection.
const (
	// pageNamespace is the dashboard's Repositories view, which a bare
	// /demo opens; pageNamespaceReviews names its Reviews view.
	pageNamespace        = "/demo"
	pageNamespaceReviews = "/demo?view=reviews"
	pageRepo             = "/demo/acme-pay"
	pageStacks           = "/demo/acme-pay/stacks"
	pageReview           = "/demo/acme-pay/reviews/R24"
	pageBlob             = "/demo/acme-pay/blob/add-auth/auth/login.go"
	pageIssue            = "/demo/acme-pay/issues/12"
	pageRepoSet          = "/demo/acme-pay/settings"
	pageSettings         = "/settings"
	pageDocs             = "/docs/getting-started"
	pageChangelog        = "/changelog"
	// pageHome is the homepage; / sends a signed-in viewer to their own
	// namespace, /marketing shows it to everyone.
	pageHome = "/marketing"
)

// IssueNumber is the fixture issue pageIssue renders; the test's GitHub
// projection serves it.
const IssueNumber = 12

// demoChrome is the demo repo's tour launcher, which no other repo shows.
var demoChrome = []string{"[data-demo-tour-launch]"}

// Cards is the kit, in pane order.
var Cards = []Card{
	// Foundations: the tokens, read from ui/styles.
	{
		Group: "Foundations", Name: "Console colors",
		Doc:      "The console palette (--color-*), dark and light. Compose with var(--color-console-*); the theme flips them, so never hard-code a hex.",
		Source:   "ui/styles/theme.css @theme, light and dark overrides in ui/styles/base.css",
		Generate: consoleColors, Sheets: []string{"app.css"},
	},
	{
		Group: "Foundations", Name: "Site colors",
		Doc:      "The public site's tokens (--mk-*), dark and light: aliases of the console palette, so site pages look like the app in both themes. Site rules read them; new markup can use the console tokens directly.",
		Source:   "ui/styles/site.css :root and [data-theme=light]",
		Generate: siteColors, Sheets: []string{"app.css", "site.css"},
	},
	{
		Group: "Foundations", Name: "Typography",
		Doc:      "The three self-hosted faces with their weights, and the text sizes the console uses most.",
		Source:   "@font-face rules in ui/styles/base.css and site.css; sizes counted from ui/views and ui/components",
		Generate: typography, Sheets: []string{"app.css", "site.css"},
	},
	{
		Group: "Foundations", Name: "Spacing and radius",
		Doc:      "Layout measures (top bar height, container widths, the console breakpoint), button shadows, and the corner radii in use.",
		Source:   "ui/styles/theme.css @theme; radii counted from ui/views and ui/components",
		Generate: spacing, Sheets: []string{"app.css"},
	},

	// Brand.
	{
		Group: "Brand", Name: "Logo mark",
		Doc:       "The GitStack mark: three review plates stacked on a landed base. Inline SVG; size it with width and height on .stack-logo.",
		Source:    "ui/views/layout.templ StackLogo",
		Component: views.StackLogo, BodyClass: "page-console", Sheets: []string{"app.css"},
		FrameClass: "dk-logo",
	},
	{
		Group: "Brand", Name: "Site wordmark",
		Doc:    "The site's brand lockup, the console's: mark and lowercase gitstack in Plex Sans semibold.",
		Source: "ui/views/site_chrome.templ SiteNav (.site-brand)",
		Page:   pageDocs, Select: ".site-brand",
	},
	{
		Group: "Brand", Name: "Console wordmark",
		Doc:    "The console's brand lockup at the left of the top bar.",
		Source: "ui/views/navbar.templ consoleTopBar",
		Page:   pageRepo, Select: "header[data-console-topbar] > div > a",
	},

	// Console.
	{
		Group: "Console", Name: "Top bar",
		Doc:    "The 48px console top bar: brand, namespace and repo switchers, search, queue, help and account menus.",
		Source: "ui/views/navbar.templ consoleTopBar",
		Page:   pageRepo, Select: "header[data-console-topbar]", Drop: demoChrome,
		Width: 1280,
	},
	{
		Group: "Console", Name: "Account menu",
		Doc:    "A top-bar menu open: a <details> popover panel with section rows, dividers and the theme and palette controls.",
		Source: "ui/views/navbar_menus.templ navAccountMenu",
		Page:   pageRepo, Select: "header[data-console-topbar]", Drop: demoChrome,
		Open:  []string{"details.group\\/navacct"},
		Width: 1280, MinHeight: 640,
	},
	{
		Group: "Console", Name: "Buttons",
		Doc:       "Every console button variant (.gs-btn plus one modifier), at both sizes. One primary per surface; danger only for the final destructive confirm.",
		Source:    "ui/styles/buttons.css",
		Component: buttons, BodyClass: "page-console", Sheets: []string{"app.css"},
	},
	{
		Group: "Console", Name: "Status pills",
		Doc:       "The small status pill in each tone: violet landed, blue links and the current item, red abandoned or failing, green open issues or success, amber pending, neutral everything else. Square 2px corners, uppercase mono.",
		Source:    "ui/components/statuspill.templ StatusPill",
		Component: statusPills, BodyClass: "page-console", Sheets: []string{"app.css"},
	},
	{
		Group: "Console", Name: "Empty state",
		Doc:       "The dashed console empty-state box for a list with nothing in it.",
		Source:    "ui/components/emptystate.templ EmptyState",
		Component: emptyState, BodyClass: "page-console", Sheets: []string{"app.css"},
		Width: 640,
	},
	{
		Group: "Console", Name: "Stack status chip",
		Doc:    "A stack's top-review chip: its hue is the CI state, its fill the approval state.",
		Source: "ui/views/stacks.templ stacksRow",
		Page:   pageStacks, Select: "[data-testid=repo-stack-status]",
	},
	{
		Group: "Console", Name: "Stacks list",
		Doc:    "The repo's stacks table: one row per stack (all states by default, or one tab's) with its top-review chip, title, author, review count, LGTMs, open threads, status and last update.",
		Source: "ui/views/stacks.templ stacksRegion",
		Page:   pageStacks, Select: "[data-testid=stacks-list]",
		Width: 1180,
	},
	{
		Group: "Console", Name: "Repo stacks panel",
		Doc:    "The repo home's Open stacks card in the right column.",
		Source: "ui/views/repo.templ (repo-stacks section)",
		Page:   pageRepo, Select: "[data-testid=repo-stacks]",
		Width: 380,
	},
	{
		Group: "Console", Name: "Repo list",
		Doc:    "The dashboard's repository table: one row per repo with its open stacks as status chips and the last push, under the scope tabs and the pager.",
		Source: "ui/views/dashboard.templ dashboardReposRegion",
		Page:   pageNamespace, Select: "#dashboard-repos",
		Width: 820,
	},
	{
		Group: "Console", Name: "Review list",
		Doc:    "The dashboard's Reviews view: one row per stack with its repo, the top review's status chip and title over where it stands, the age and its one action, under the filter chips and the pager.",
		Source: "ui/views/dashboard_reviews.templ DashboardReviews",
		Page:   pageNamespaceReviews, Select: "#dashboard-reviews",
		Width: 900,
	},
	{
		Group: "Console", Name: "Review header",
		Doc:    "The review page header: the stack ribbon, the status chip beside the title, the meta row with author and size, and the review's description.",
		Source: "ui/views/review.templ Review (c__rv-header)",
		Page:   pageReview, Select: "header.c__rv-header", Within: "section.c__rv-main",
		Width: 900,
	},
	{
		Group: "Console", Name: "Review rail",
		Doc:    "The review page's left rail: the stack as a connected line, the file list, and the comment index.",
		Source: "ui/views/review.templ Review (c__rv-rail)",
		Page:   pageReview, Select: "details.c__rv-rail",
		Width: 300,
	},
	{
		Group: "Console", Name: "File list",
		Doc:    "A review's per-file summary: status letter, basename first, then the folder, line deltas and comment count.",
		Source: "ui/components/filelist.templ FileList",
		Page:   pageReview, Select: "ol.file-list", Within: "details.c__rv-rail",
		Width: 300,
	},
	{
		Group: "Console", Name: "Review bar",
		Doc:    "The bar pinned under the review: patchset and diff-base compare control, signals, open threads, and the actions.",
		Source: "ui/views/review_bar.templ reviewBar",
		Page:   pageReview, Select: "footer.c__rv-bar",
		Width: 1180,
	},
	{
		Group: "Console", Name: "Review bar popover",
		Doc:    "The review bar's diff-base popover open; bar popovers open upward.",
		Source: "ui/views/review_bar.templ reviewCompareControl",
		Page:   pageReview, Select: "footer.c__rv-bar", Open: []string{"#rv-pop-base"},
		Width: 1180, PadTop: 320,
	},
	{
		Group: "Console", Name: "Code view",
		Doc:    "A highlighted source file in the code browser, with line numbers. Highlighting happens on the server; the token colors are rules in app.css.",
		Source: "ui/views/blob.templ BlobPage (server-side highlighting)",
		Page:   pageBlob, Select: "[data-blob-source]",
		Width: 900,
	},
	{
		Group: "Console", Name: "Comment thread",
		Doc:    "An issue's conversation: its text and each comment as cards on a chain, the composer last, beside a rail with its state, tinted labels and where it lives.",
		Source: "ui/views/issue.templ IssueDetail",
		Page:   pageIssue, Select: "main > div",
		Width: 900,
	},
	{
		Group: "Console", Name: "Settings rail",
		Doc:    "The settings page's section rail: one entry per section with a status line and tone dot.",
		Source: "ui/views/settings_nav.templ",
		Page:   pageSettings, Select: "main nav",
	},
	{
		Group: "Console", Name: "Settings rows",
		Doc:    "A settings section: rows of label and help text with a control on the right (button, switch, segmented control).",
		Source: "ui/views/settings_account.templ settingsAccountSection",
		Page:   pageSettings, Select: "section#account",
		Width: 920,
	},
	{
		Group: "Console", Name: "Form inputs",
		Doc:    "An inline form: text input, select and primary button on a raised panel.",
		Source: "ui/views/repo_settings.templ repoAccessSection",
		Page:   pageRepoSet, Select: "section#access",
		Width: 920,
	},
	{
		Group: "Console", Name: "Switch rows",
		Doc:    "Policy toggles: switch rows with help text and a save button.",
		Source: "ui/views/repo_settings_policy.templ repoPolicyForm",
		Page:   pageRepoSet, Select: "section#policy",
		Width: 920,
	},
	{
		Group: "Console", Name: "Danger zone",
		Doc:    "The destructive section: red heading, tinted row, filled danger button.",
		Source: "ui/views/repo_settings.templ repoDangerSection",
		Page:   pageRepoSet, Select: "section#danger",
		Width: 920,
	},

	// Site.
	{
		Group: "Site", Name: "Site nav",
		Doc:    "The site's one top bar, the same on every site page: brand, Docs (a split control with its menu), Blog, Pricing, the search trigger, Focus on reader pages, the theme toggle, and Sign in as a secondary button. The active section is a chip.",
		Source: "ui/views/site_chrome.templ SiteNav",
		Page:   pageDocs, Select: ".site-nav",
		Width: 1280,
	},
	{
		Group: "Site", Name: "Homepage hero",
		Doc:    "The homepage's hero: the headline with its two key words colored, the subtitle, the sign-up actions, and the isometric stack figure, which animates on first paint.",
		Source: "ui/views/site_home.templ homeHeadline",
		Page:   pageHome, Select: ".hs-hero", Within: ".hm-page",
		Width: 1280,
	},
	{
		Group: "Site", Name: "Homepage section",
		Doc:    "A homepage section on its stage: the headline, lede and aside on one dotted card with the figures they describe (here Edit mid-stack, its terminal and stack rail under the copy). The kind of stage varies from section to section: cards, full-bleed bands, a window bar.",
		Source: "ui/views/site_home.templ homeStage",
		Page:   pageHome, Select: "#midstack .hm-stage", Within: ".hm-page",
		Width: 1280,
	},
	{
		Group: "Site", Name: "Pricing comparison",
		Doc:    "The plan comparison under the Start free button: a <details> whose summary is the raised Compare features card, then the table with every plan's limits and price, Pro tinted.",
		Source: "ui/views/site_home.templ homePricing",
		Page:   pageHome, Select: "details.hm-cmp", Within: ".hm-page", Open: []string{"details.hm-cmp"},
		Width: 1120,
	},
	{
		Group: "Site", Name: "Footer",
		Doc:       "The site footer, a bg-1 band held to the page's width: the brand and one row of links, then a rule and the legal line with the legal pages.",
		Source:    "ui/views/site_chrome.templ SiteFooter",
		Component: views.SiteFooter, BodyClass: "site-page", Sheets: []string{"app.css", "site.css"},
		Width: 1280,
	},
	{
		Group: "Site", Name: "Docs reading frame",
		Doc:    "A docs page in the reader frame the docs, blog and changelog share: crumb header with page actions, then app panels in three columns (Docs card, article card, On this page and Next). Prose is .site-prose.",
		Source: "ui/views/site_reader.templ siteReaderFrame, ui/views/site_docs.templ DocsPage",
		Page:   pageDocs, Select: ".rd-wrap",
		Width: 1440,
	},
	{
		Group: "Site", Name: "Callout",
		Doc:    "A docs callout (tip, warn, error or the blue default), from > [!TIP]-style markdown.",
		Source: "internal/server/render/markdown/site.go, ui/styles/site-docs.css",
		Page:   pageDocs, Select: ".site-callout", Within: ".site-prose",
		Width: 840,
	},
	{
		Group: "Site", Name: "Code block",
		Doc:    "A fenced code block in site prose, highlighted on the server, with its copy button.",
		Source: "internal/server/render/markdown/site.go",
		Page:   pageDocs, Select: ".site-code", Within: ".site-prose",
		Width: 840,
	},
	{
		Group: "Site", Name: "Table",
		Doc:    "A markdown table in site prose, in its scrolling wrapper.",
		Source: "internal/server/render/markdown/site.go",
		Page:   pageDocs, Select: ".site-table", Within: ".site-prose",
		Width: 840,
	},
	{
		Group: "Site", Name: "Changelog day",
		Doc:    "One /changelog day card: mono date, the gs release it shipped, its count, then each entry (surface chips, title, body).",
		Source: "ui/views/site_changelog.templ changelogDay",
		Page:   pageChangelog, Select: "section.rd-day",
		Width: 900,
	},
}

// buttons shows every .gs-btn modifier at both sizes. Buttons are a class
// API (ui/styles/buttons.css), not a templ component, so this is the one
// console card that writes its own markup: plain buttons carrying the
// classes, the way every template uses them.
func buttons() templ.Component {
	return templ.Raw(`<div style="display:grid;gap:14px">` + buttonRow("") + buttonRow(" gs-btn-sm") + `</div>`)
}

func buttonRow(size string) string {
	row := `<div style="display:flex;flex-wrap:wrap;gap:10px;align-items:center">`
	for _, v := range [][2]string{
		{"gs-btn-primary", "Create review"},
		{"gs-btn-land", "Land"},
		{"gs-btn-secondary", "Cancel"},
		{"gs-btn-secondary-danger", "Abandon"},
		{"gs-btn-danger", "Delete repository"},
		{"gs-btn-ghost", "Collapse all"},
	} {
		row += `<button type="button" class="gs-btn ` + v[0] + size + `">` + v[1] + `</button>`
	}
	return row + `<button type="button" class="gs-btn gs-btn-primary` + size + `" disabled>Disabled</button></div>`
}

// statusPills renders StatusPill once per tone, labeled the way the app
// uses each tone.
func statusPills() templ.Component {
	pills := []templ.Component{}
	for _, p := range []struct {
		tone  components.StatusTone
		label string
	}{
		{components.ToneNeutral, "open"},
		{components.ToneLanded, "landed"},
		{components.ToneDel, "abandoned"},
		{components.ToneAdd, "passing"},
		{components.ToneAmber, "uncovered"},
	} {
		pills = append(pills, components.StatusPill(p.tone, p.label))
	}
	return row(pills...)
}

func emptyState() templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		ctx = templ.WithChildren(ctx, templ.Raw("No reviews yet. Run <code>gs review create</code> on a branch to open one."))
		return components.EmptyState("").Render(ctx, w)
	})
}

// row lays components out in a wrapping row.
func row(cs ...templ.Component) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		if _, err := io.WriteString(w, `<div style="display:flex;flex-wrap:wrap;gap:12px;align-items:center">`); err != nil {
			return err
		}
		for _, c := range cs {
			if err := c.Render(ctx, w); err != nil {
				return err
			}
		}
		_, err := io.WriteString(w, `</div>`)
		return err
	})
}
