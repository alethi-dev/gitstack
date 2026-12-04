package views

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/a-h/templ"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/snaptest"
	"github.com/alethi-dev/gitstack/ui/theme"
)

// withChildren nests templ components from Go test code the way templ's
// generated `@Parent() { child }` call sites do.
func withChildren(parent templ.Component, children ...templ.Component) templ.Component {
	return templ.ComponentFunc(func(ctx context.Context, w io.Writer) error {
		return parent.Render(templ.WithChildren(ctx, templ.Join(children...)), w)
	})
}

// renderConsoleShellFixture renders a representative console page (shell,
// ConsoleMain frame, banner + kicker + nav pill) under the given theme,
// without the top bar. The fixture is shared by the per-theme snapshot tests
// so the only difference between the goldens is the theme-derived markup
// (data-theme).
func renderConsoleShellFixture(t *testing.T, themeValue string) []byte {
	t.Helper()

	banner := withChildren(
		ConsoleBanner(),
		withChildren(ConsoleBannerKicker(), templ.Raw("Commits")),
		ConsoleNavPill("/acme/widgets", "Repo"),
	)
	page := withChildren(ConsoleMain("max-w-console-md"), banner)

	d := ConsoleShellData{
		Title:     "Console shell snapshot",
		CSRF:      "",
		BodyClass: "page-console page-snapshot",
		Namespace: "acme",
		Repo:      "widgets",
	}
	ctx := theme.WithTheme(context.Background(), themeValue)
	var buf bytes.Buffer
	if err := withChildren(ConsoleShell(d), page).Render(ctx, &buf); err != nil {
		t.Fatalf("render console shell: %v", err)
	}
	// The top bar has its own tests (navbar_test.go); leaving it out keeps a
	// navbar change from rewriting the shell's goldens.
	doc := htmltest.Parse(t, buf.String())
	doc.One("header[data-console-topbar]")
	return []byte(doc.Remove("header[data-console-topbar]").HTML())
}

func TestConsoleShellSnapshotDark(t *testing.T) {
	snaptest.AssertSnapshot(t, renderConsoleShellFixture(t, theme.Dark), "console_shell_dark.html")
}

func TestConsoleShellSnapshotLight(t *testing.T) {
	snaptest.AssertSnapshot(t, renderConsoleShellFixture(t, theme.Light), "console_shell_light.html")
}

// The palette is stamped on <html> only when vivid, so default pages keep
// the markup (and goldens) they had before the palette existed. The console
// layout stamps it.
func TestLayoutsStampVividPalette(t *testing.T) {
	render := func(t *testing.T, c templ.Component, palette string) htmltest.Node {
		t.Helper()
		ctx := theme.WithPalette(theme.WithTheme(context.Background(), theme.Light), palette)
		var buf bytes.Buffer
		if err := c.Render(ctx, &buf); err != nil {
			t.Fatalf("render: %v", err)
		}
		return htmltest.Parse(t, buf.String())
	}
	for name, c := range map[string]templ.Component{
		"console": ConsoleLayout("x", "", "page-console"),
	} {
		t.Run(name, func(t *testing.T) {
			render(t, c, theme.Vivid).Assert(`html[data-theme="light"][data-palette="vivid"]`)
			render(t, c, theme.Default).AssertNone(`html[data-palette]`)
		})
	}
}

// TestConsoleShellFixedVariant covers the review-page shape: no location,
// viewport-pinned shell, and an extra header slot.
func TestConsoleShellFixedVariant(t *testing.T) {
	d := ConsoleShellData{
		Title:       "Fixed shell",
		BodyClass:   "page-console page-review",
		Fixed:       true,
		HeaderExtra: templ.Raw(`<div data-header-extra></div>`),
	}
	ctx := theme.WithTheme(context.Background(), theme.Dark)
	var buf bytes.Buffer
	if err := ConsoleShell(d).Render(ctx, &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	doc := htmltest.Parse(t, buf.String())
	doc.Assert(
		`[data-console-shell="fixed"] > header[data-console-topbar]`,
		`header[data-console-topbar] [data-header-extra]`,
	)
	// No namespace, so no location (and no divider inside it).
	doc.AssertNone(`nav[aria-label="Location"]`)

	d.Fixed = false
	buf.Reset()
	if err := ConsoleShell(d).Render(ctx, &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	htmltest.Parse(t, buf.String()).Assert(`[data-console-shell="scroll"]`)
}

// The read-only / grace banner (#187) golden snapshots below pin their
// rendered markup independent of any page chrome (the pages themselves are
// pinned by the repo/repos snapshot-less content tests). Run with -update to
// (re)generate testdata/snapshots/{readonly,grace}_banner_*.html; review the
// diff before accepting a change.

// readOnlyBannerFixture is a STORAGE freeze, the limit type that is
// invisible from the repo and member lists a user can already see, so the
// golden files pin the case the banner copy exists for.
func readOnlyBannerFixture() ReadOnlyBannerData {
	return ReadOnlyBannerData{
		Namespace:     "acme",
		ExportCommand: "git clone --mirror https://gitstack.example.com/acme/<repo>.git",
		RepoNames:     []string{"site", "docs"},
		LimitClause:   "over its plan storage quota",
		LimitDetail:   "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
	}
}

// renderReadOnlyBanner renders the banner without a theme: its colors come
// from CSS tokens, so the markup is the same in every theme and one golden
// file covers them all.
func renderReadOnlyBanner(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := ReadOnlyBanner(readOnlyBannerFixture()).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return bytes.TrimSpace(buf.Bytes())
}

func TestReadOnlyBannerSnapshot(t *testing.T) {
	snaptest.AssertSnapshot(t, renderReadOnlyBanner(t), "readonly_banner.html")
}

func graceBannerFixture() GraceBannerData {
	return GraceBannerData{GraceEnds: "July 31, 2026", PaymentURL: "/settings/billing"}
}

// renderGraceBanner renders the banner without a theme, like
// renderReadOnlyBanner: the markup does not vary by theme.
func renderGraceBanner(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := GraceBanner(graceBannerFixture()).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	return bytes.TrimSpace(buf.Bytes())
}

func TestGraceBannerSnapshot(t *testing.T) {
	snaptest.AssertSnapshot(t, renderGraceBanner(t), "grace_banner.html")
}

// TestReadOnlyBannerNamespacePlaceholder pins the namespace-page shape: a
// "<repo>" placeholder in the export command plus the already-loaded repo
// names, both HTML-escaped as plain text (never markup).
func TestReadOnlyBannerNamespacePlaceholder(t *testing.T) {
	html := string(renderReadOnlyBanner(t))
	for _, want := range []string{
		"This namespace is over its plan storage quota, so repos are read only. Export repos you want to keep, delete repos to get under the limit, or email us to raise it.",
		"Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
		`href="mailto:dev@alethi.dev"`,
		"acme/&lt;repo&gt;.git",
		"Repos: site, docs",
		`href="/acme"`,
		"Open a repo and use Danger zone to delete it.",
		"READ ONLY",
		`id="export-command"`,
		`data-copy-from="#export-command"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in read-only banner\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestReadOnlyBannerConcreteCommand pins the repo-page shape: no placeholder,
// no repo-name hint line (RepoNames empty).
func TestReadOnlyBannerConcreteCommand(t *testing.T) {
	d := ReadOnlyBannerData{
		Namespace:     "acme",
		ExportCommand: "git clone --mirror https://gitstack.example.com/acme/site.git",
		LimitClause:   "over its plan repository limit",
		LimitDetail:   "Repositories: 7 of 5 (2 over)",
	}
	var buf bytes.Buffer
	if err := ReadOnlyBanner(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	if !strings.Contains(html, "acme/site.git") {
		t.Errorf("missing concrete export command\n--- HTML ---\n%s", html)
	}
	if strings.Contains(html, "&lt;repo&gt;") {
		t.Errorf("repo page's command should never carry the namespace-page placeholder\n--- HTML ---\n%s", html)
	}
	if strings.Contains(html, "data-readonly-repo-list") {
		t.Errorf("repo-name hint should be absent when RepoNames is empty\n--- HTML ---\n%s", html)
	}
}

// TestReadOnlyBannerNamesTheLimit is the #229 guarantee: the banner says
// WHICH quota froze the namespace and by how much, for each of the three
// limits, instead of the old fixed "over its plan limits" copy. The expected
// strings are the literal output of billing.ReadOnlyReason.Clause()/Detail()
// -- ui/server quotes those methods verbatim, so a wording change there and
// only there updates every surface at once.
//
// The last case is the nil-reason fallback (a freeze whose limit could not
// be identified): the generic sentence still reads, and no empty detail line
// is emitted.
func TestReadOnlyBannerNamesTheLimit(t *testing.T) {
	cases := []struct {
		name       string
		clause     string
		detail     string
		wantCopy   string
		wantDetail string
	}{
		{
			name:       "storage",
			clause:     "over its plan storage quota",
			detail:     "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
			wantCopy:   "This namespace is over its plan storage quota, so repos are read only.",
			wantDetail: "Storage used: 3.0 GiB of 2.0 GiB (1.0 GiB over)",
		},
		{
			name:       "repos",
			clause:     "over its plan repository limit",
			detail:     "Repositories: 7 of 5 (2 over)",
			wantCopy:   "This namespace is over its plan repository limit, so repos are read only.",
			wantDetail: "Repositories: 7 of 5 (2 over)",
		},
		{
			name:       "members",
			clause:     "over its plan member limit",
			detail:     "Members: 5 of 3 (2 over)",
			wantCopy:   "This namespace is over its plan member limit, so repos are read only.",
			wantDetail: "Members: 5 of 3 (2 over)",
		},
		// The copy assertion here is deliberately the pre-change generic sentence:
		// this case exists for the assertion BELOW it, that an empty detail emits
		// no paragraph at all. It is the only case in the table with an empty
		// detail, so it is the only one that can catch an unconditional line.
		{
			name:     "unidentified limit keeps the generic sentence and emits no blank detail line",
			clause:   "over its plan limits",
			detail:   "",
			wantCopy: "This namespace is over its plan limits, so repos are read only.",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := ReadOnlyBannerData{
				Namespace:     "acme",
				ExportCommand: "git clone --mirror https://gitstack.example.com/acme/site.git",
				LimitClause:   tc.clause,
				LimitDetail:   tc.detail,
			}
			var buf bytes.Buffer
			if err := ReadOnlyBanner(d).Render(context.Background(), &buf); err != nil {
				t.Fatalf("render: %v", err)
			}
			html := buf.String()
			if !strings.Contains(html, tc.wantCopy) {
				t.Errorf("banner does not name the limit: want %q\n--- HTML ---\n%s", tc.wantCopy, html)
			}
			if tc.wantDetail == "" {
				if strings.Contains(html, "data-readonly-detail") {
					t.Errorf("no detail available, so no detail line should render\n--- HTML ---\n%s", html)
				}
				return
			}
			if !strings.Contains(html, tc.wantDetail) {
				t.Errorf("banner does not quantify the overage: want %q\n--- HTML ---\n%s", tc.wantDetail, html)
			}
			if !strings.Contains(html, "data-readonly-detail") {
				t.Errorf("detail line missing its probe attribute\n--- HTML ---\n%s", html)
			}
		})
	}
}

// TestTrialBannerRendersSentenceAndLinks pins the ended-trial banner: the
// sentence quoted as given, and its two ways out.
func TestTrialBannerRendersSentenceAndLinks(t *testing.T) {
	d := TrialBannerData{
		Sentence:    "The 14-day trial of private repos in acme ended on November 25, 2026, so this repo is read-only.",
		BuyURL:      "/buy?ns=acme&reason=private_trial",
		SettingsURL: "/acme/web/settings",
	}
	var buf bytes.Buffer
	if err := TrialBanner(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		"The 14-day trial of private repos in acme ended on November 25, 2026, so this repo is read-only.",
		`href="/buy?ns=acme&amp;reason=private_trial"`,
		`href="/acme/web/settings"`,
		"Buy a plan",
		"Make public",
		"READ ONLY",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in trial banner\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestTrialWarningBannerRendersSentenceAndBuy pins the trial-ending banner.
func TestTrialWarningBannerRendersSentenceAndBuy(t *testing.T) {
	d := TrialWarningBannerData{
		Sentence: "The trial of private repos in acme ends on November 25, 2026, in 3 days.",
		BuyURL:   "/buy?ns=acme&reason=private_trial",
	}
	var buf bytes.Buffer
	if err := TrialWarningBanner(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		"The trial of private repos in acme ends on November 25, 2026, in 3 days.",
		`href="/buy?ns=acme&amp;reason=private_trial"`,
		"Buy a plan",
		"TRIAL",
		"<svg",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in trial warning banner\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestGraceBannerRendersDateAndLink pins the grace banner's date interpolation
// and update-payment link independent of the snapshot goldens above.
func TestGraceBannerRendersDateAndLink(t *testing.T) {
	d := GraceBannerData{GraceEnds: "August 1, 2026", PaymentURL: "/acme/-/settings"}
	var buf bytes.Buffer
	if err := GraceBanner(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	for _, want := range []string{
		"We could not charge your payment method. Your Pro plan stays active until August 1, 2026. Update payment to keep it.",
		`href="/acme/-/settings"`,
		"PAYMENT",
		"data-grace-update-payment",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in grace banner\n--- HTML ---\n%s", want, html)
		}
	}
}

// TestGraceBannerOmitsLinkWhenPaymentURLEmpty pins the no-reachable-billing-
// page case (a site admin viewing someone else's personal namespace, #187
// review follow-up): the informational copy still renders, but the "Update
// payment" link/button is entirely absent rather than pointing at a URL
// that would 404.
func TestGraceBannerOmitsLinkWhenPaymentURLEmpty(t *testing.T) {
	d := GraceBannerData{GraceEnds: "August 1, 2026", PaymentURL: ""}
	var buf bytes.Buffer
	if err := GraceBanner(d).Render(context.Background(), &buf); err != nil {
		t.Fatalf("render: %v", err)
	}
	html := buf.String()
	if !strings.Contains(html, "We could not charge your payment method. Your Pro plan stays active until August 1, 2026. Update payment to keep it.") {
		t.Errorf("informational copy should still render\n--- HTML ---\n%s", html)
	}
	if strings.Contains(html, "data-grace-update-payment") || strings.Contains(html, "<a ") {
		t.Errorf("no link/button should render when PaymentURL is empty\n--- HTML ---\n%s", html)
	}
}
