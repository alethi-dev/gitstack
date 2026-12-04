package views

import (
	"strings"
	"testing"
)

// Unread changelog entries put a dot on the help icon, spelled out in the
// summary's text, and an "N new" pill on the menu's first row.
func TestTopBarHelpMenuWhatsNewUnread(t *testing.T) {
	info := signedInNav()
	info.Viewer.ChangelogUnread = 2
	bar := renderTopBar(t, info, ConsoleShellData{Title: "x", CSRF: "tok"})
	help := bar.One(`[data-nav-menu="help"]`)
	help.Assert(
		`summary #nav-changelog-dot[data-changelog-dot="2"]`,
		`button[data-whats-new-open][data-nav-item] #nav-changelog-count[data-changelog-count="2"]`,
		// The panel loads into the same popover, hidden until the row asks.
		`[data-nav-help-popover] > [data-whats-new-slot][hidden][hx-get="/-/nav/whats-new"][hx-trigger="whats-new-open"]`,
	)
	if got := strings.ReplaceAll(help.One("summary").Text(), " ,", ","); got != "Help and docs, 2 new updates" {
		t.Errorf("help summary text = %q; want the unread count spelled out", got)
	}
	// What's new leads the menu, ahead of Docs.
	rows := help.All(`[data-nav-item]`)
	if len(rows) == 0 {
		t.Fatal("help menu has no rows")
	}
	if _, ok := rows[0].LookupAttr("data-whats-new-open"); !ok {
		t.Errorf("first help row is not What's new: %q", rows[0].Text())
	}
	if got := bar.One(`#nav-changelog-count`).Text(); got != "2 new" {
		t.Errorf("count pill = %q; want \"2 new\"", got)
	}
}

// Nothing unread: the dot and the pill keep their ids (the seen response
// targets them) but render hidden and empty.
func TestTopBarHelpMenuWhatsNewAllRead(t *testing.T) {
	bar := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	bar.Assert(`#nav-changelog-dot[hidden]`, `#nav-changelog-count[hidden]`, `[data-whats-new-open]`)
	bar.AssertNone(`[data-changelog-dot]`, `[data-changelog-count]`)
	if got := bar.One(`[data-nav-menu="help"] summary`).Text(); strings.TrimSpace(got) != "Help and docs" {
		t.Errorf("help summary text = %q; want just the label", got)
	}
}

// The account menu carries What's new too, for narrow screens where the help
// menu is hidden: a row that marks everything read on its way to /changelog,
// with its own "N new" pill, and an avatar dot shown below the breakpoint.
func TestTopBarAccountMenuWhatsNew(t *testing.T) {
	info := signedInNav()
	info.Viewer.ChangelogUnread = 3
	bar := renderTopBar(t, info, ConsoleShellData{Title: "x", CSRF: "tok"})
	acct := bar.One(`[data-nav-menu="account"]`)
	acct.Assert(
		`summary #nav-changelog-dot-account[data-changelog-dot-account="3"]`,
		`a[data-nav-account-whats-new][href="/changelog"][hx-post="/-/changelog/seen?then=changelog"] #nav-changelog-count-account[data-changelog-count="3"]`,
	)
	if cls, _ := acct.One(`#nav-changelog-dot-account`).LookupAttr("class"); !strings.Contains(cls, "console:hidden") {
		t.Errorf("avatar dot class = %q; want it hidden at the console breakpoint and up", cls)
	}

	read := renderTopBar(t, signedInNav(), ConsoleShellData{Title: "x", CSRF: "tok"})
	read.Assert(`#nav-changelog-dot-account[hidden]`, `#nav-changelog-count-account[hidden]`, `[data-nav-account-whats-new]`)
}

// A signed-out visitor has no changelog state: no dot, no row.
func TestTopBarHelpMenuWhatsNewSignedOut(t *testing.T) {
	bar := renderTopBar(t, nil, ConsoleShellData{Title: "x"})
	bar.AssertNone(`#nav-changelog-dot`, `[data-whats-new-open]`)
}
