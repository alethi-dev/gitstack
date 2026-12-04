package views_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/components"
	"github.com/alethi-dev/gitstack/ui/htmltest"
	"github.com/alethi-dev/gitstack/ui/views"
)

// widgetProps decodes the JSON props a WidgetMount ships for island id.
func widgetProps(t *testing.T, doc htmltest.Node, id string) map[string]any {
	t.Helper()
	var props map[string]any
	if err := json.Unmarshal([]byte(doc.One(`script#props-`+id).Text()), &props); err != nil {
		t.Fatalf("props-%s: %v", id, err)
	}
	return props
}

// assertTextHas fails for each want missing from n's text.
func assertTextHas(t *testing.T, n htmltest.Node, wants ...string) {
	t.Helper()
	text := n.Text()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("text missing %q in %q", want, text)
		}
	}
}

// attrs returns attribute name of every node, in order.
func attrs(nodes []htmltest.Node, name string) []string {
	var out []string
	for _, n := range nodes {
		out = append(out, n.Attr(name))
	}
	return out
}

func TestReviewPageRendersWidgetMountAndFileList(t *testing.T) {
	data := views.ReviewPageData{
		Repo:         "joel/gitstack",
		ReviewID:     "R5",
		PatchsetNum:  3,
		Title:        "Add file list",
		Status:       "open",
		BranchName:   "feat/foo",
		BaseBranch:   "main",
		BaseLabel:    "R4",
		BaseDetail:   "parent review",
		BaseKey:      "parent",
		AuthorHandle: "joel",
		CSRFToken:    "tok",
		FileRows: []components.FileListRow{
			{Path: "a.go", Status: "M", AddedLines: 12, RemovedLines: 4, CommentCount: 2},
			{Path: "b.go", Status: "A", AddedLines: 30, RemovedLines: 0},
		},
		BaseOptions: []views.ReviewBaseOption{
			{Key: "branch", Label: "main", Detail: "base branch"},
			{Key: "parent", Label: "R4", Detail: "parent review", IsSelected: true, IsDefault: true},
		},
		ActionPanelSrc: "/static/dist/action-panel-abc.js",
		ActionPanelProps: views.ActionPanelProps{
			ReviewID:     "R5",
			Capabilities: aggregate.Capabilities{CanLand: true},
		},
		CanAbandon:     true,
		BootstrapSrc:   "/static/dist/bootstrap-xyz.js",
		ModulePreloads: []string{"/static/dist/bootstrap-xyz.js", "/static/dist/chunks/shared-q.js"},
	}

	doc := renderReviewPage(t, data)
	doc.Assert(
		`[data-widget="action-panel"][data-widget-id="ap-1"][data-widget-src="/static/dist/action-panel-abc.js"]`,
		// The pre-hydration placeholder shows the primary action, disabled.
		`[data-widget="action-panel"] [aria-label="Review actions loading"] button[data-action="land"][disabled]`,
		`[data-testid="file-list"] [data-path="a.go"]`,
		`[data-testid="file-list"] [data-path="b.go"]`,
		`details[role="navigation"][aria-label="Review navigation"][open]`,
		`[data-testid="review-bar"]`,
		`[data-tour="demo-base"]`,
		`[data-tour="demo-actions"]`,
		`button[data-testid="review-base-trigger"][aria-controls="rv-pop-base"]`,
		`#rv-pop-base a[data-base-key="parent"][aria-current="true"]`,
		`script[type="module"][src="/static/dist/bootstrap-xyz.js"]`,
	)
	doc.AssertText(`button[data-action="land"]`, "Land")
	if got := widgetProps(t, doc, "ap-1")["reviewId"]; got != "R5" {
		t.Errorf("action panel props reviewId = %v; want R5", got)
	}
	assertTextHas(t, doc.One(`[data-path="a.go"]`), "+12", "-4")
	assertTextHas(t, doc.One(`[data-path="b.go"]`), "+30")
	assertTextHas(t, doc.One(`[data-testid="review-header"]`), "R5", "Add file list", "joel")
	if got := doc.One(`details[aria-label="Review navigation"] > summary`).Text(); !strings.HasPrefix(got, "Navigate") {
		t.Errorf("rail summary = %q; want it to open with Navigate", got)
	}
	assertTextHas(t, doc.One(`[data-testid="review-base-trigger"]`), "R4")
	assertTextHas(t, doc.One(`#rv-pop-base`),
		"Parent review R4",
		"Just this review's changes. Default.",
		"Everything on the branch up to this review",
	)
	if got := attrs(doc.All(`link[rel="modulepreload"]`), "href"); !slices.Equal(got, data.ModulePreloads) {
		t.Errorf("modulepreloads = %v; want %v", got, data.ModulePreloads)
	}
	if got := doc.Count(`[data-widget="action-panel"]`); got != 1 {
		t.Errorf("want exactly one action-panel mount; got %d", got)
	}
}

// TestReviewPageHeaderMeta pins the header's stack link, the Browse files
// button beside the title, and the meta row: the author and when the viewed
// patchset was pushed.
func TestReviewPageHeaderMeta(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:         "joel/gitstack",
		Namespace:    "joel",
		Name:         "gitstack",
		ReviewID:     "R5",
		PatchsetNum:  4,
		PatchsetAge:  "2h ago",
		Status:       "open",
		BranchName:   "stackbar",
		AuthorHandle: "grindlemire",
	})
	header := doc.One(`[data-testid="review-header"]`)
	header.AssertText(`a[href="/joel/gitstack/branches/stackbar"]`, "stackbar")
	header.AssertText(`a[href="/joel/gitstack/tree/stackbar/"][data-testid="review-browse-files"]`, "Browse files")
	meta := header.One(`.c__rv-head > [data-testid="review-meta"]`)
	meta.AssertText(`[data-testid="review-author"]`, "grindlemire")
	meta.AssertText(`[data-testid="review-age"]`, "2h")
	meta.AssertText(`.c__rv-av`, "G")
}

// TestReviewPageBrowseRevOnClosedReview pins browse files to the commit the
// handler picks once the review is closed: its branch is usually deleted,
// so a branch link would 404.
func TestReviewPageBrowseRevOnClosedReview(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:        "joel/gitstack",
		Namespace:   "joel",
		Name:        "gitstack",
		ReviewID:    "R5",
		PatchsetNum: 1,
		Status:      "landed",
		BranchName:  "stackbar",
		BrowseRev:   "3fff9bf4fbb0fc1078a31a811b7e7c6c6fb6d5e2",
	})
	header := doc.One(`[data-testid="review-header"]`)
	header.AssertText(`a[href="/joel/gitstack/tree/3fff9bf4fbb0fc1078a31a811b7e7c6c6fb6d5e2/"][data-testid="review-browse-files"]`, "Browse files")
}

// TestReviewPageRendersStackDescription pins the stack-level description
// (issue #104) at the top of the rail's Stack section, above the reviews,
// its heading line when it has one, and its absence when unset. The
// more/less toggle only renders when the handler asks to clamp.
func TestReviewPageRendersStackDescription(t *testing.T) {
	data := views.ReviewPageData{
		Repo:                     "joel/gitstack",
		ReviewID:                 "R5",
		PatchsetNum:              1,
		Status:                   "open",
		BranchName:               "feat/foo",
		StackSize:                4,
		StackRows:                []views.OpenReviewRow{{ReviewID: "R5", Status: "open"}},
		StackDescriptionHeadHTML: "<p>Auth</p>",
		StackDescriptionHTML:     "<p>Auth <strong>end to end</strong></p>",
	}
	doc := renderReviewPage(t, data)
	doc.AssertNone(`[data-testid="review-header"] [data-testid="review-stack-description"]`)
	desc := doc.One(`#rv-rail-stack > [data-testid="review-stack-description"]:first-of-type`)
	// The description sits above the review list.
	doc.Assert(`#rv-rail-stack > [data-testid="review-stack-description"] + nav.c__rv-stack`)
	desc.AssertText(`.c__rv-sdesc-head`, "Auth")
	// The handler already sanitized the HTML, so it renders as markup.
	desc.AssertText(`.c__rv-desc-body p > strong`, "end to end")
	// The CSS-only more toggle is a checkbox wired to its label by id.
	doc.AssertNone(`#rv-sdesc-more`, `label[for="rv-sdesc-more"]`)

	data.StackDescriptionClamp = true
	data.StackDescriptionHeadHTML = ""
	desc = renderReviewPage(t, data).One(`[data-testid="review-stack-description"]`)
	desc.Assert(`input[type="checkbox"]#rv-sdesc-more[hx-preserve]`, `label[for="rv-sdesc-more"]`)
	desc.AssertNone(`.c__rv-sdesc-head`)

	data.StackDescriptionHTML = ""
	renderReviewPage(t, data).AssertNone(`[data-testid="review-stack-description"]`)
}

// TestReviewPageRendersRailMaximizeControl pins the rail maximize button
// (issue #132) into the Navigate row, beside the rail's own collapse control
// (as a sibling of that row's <summary>, never inside it), keeps the Stack
// section header down to just "Stack", and confirms the button is gated by
// HideDetails the same way as the rest of the review-only chrome.
func TestReviewPageRendersRailMaximizeControl(t *testing.T) {
	data := views.ReviewPageData{
		Repo:        "joel/gitstack",
		ReviewID:    "R5",
		PatchsetNum: 1,
		Status:      "open",
		BranchName:  "feat/foo",
	}
	doc := renderReviewPage(t, data)
	rail := doc.One(`details[aria-label="Review navigation"]`)
	rail.Assert(
		// The review-layout island wires the button by exactly this class +
		// data-action pair (ui/widgets/review-layout/index.ts), so the class
		// is a behavior hook here, not styling.
		`.c__rv-rail-maximize[data-action="rail-maximize"]`,
		`summary + button[data-testid="review-rail-maximize"][aria-pressed="false"][title="Maximize the rail (M)"]`,
		`[data-testid="review-rail-maximize"] [data-icon="expand"]:not([hidden])`,
		`[data-testid="review-rail-maximize"] [data-icon="collapse"][hidden]`,
	)
	rail.AssertNone(`summary [data-testid="review-rail-maximize"]`)
	rail.AssertText(`[data-rail-section="stack"] > summary`, "Stack")

	// HideDetails (uncovered / pending-push views) suppresses the control
	// along with the rest of the review-only chrome.
	data.HideDetails = true
	renderReviewPage(t, data).AssertNone(`[data-testid="review-rail-maximize"]`)
}

func TestReviewPageRendersDiffViewerMount(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo: "joel/gitstack", ReviewID: "R5", PatchsetNum: 3,
		Title: "t", Status: "open", BranchName: "feat", BaseBranch: "main",
		BaseLabel: "main", BaseKey: "branch", AuthorHandle: "joel", CSRFToken: "tok",
		DiffViewerSrc: "/static/dist/diff-viewer-abc.js",
		DiffViewerProps: views.DiffViewerProps{
			ReviewID:    "R5",
			PatchsetNum: 3,
			Base:        "branch",
			Files:       []views.DiffViewerFile{{Path: "a.go"}},
			Comments:    []aggregate.Comment{},
		},
	})
	doc.Assert(`[data-widget="diff-viewer"][data-widget-id="dv-1"][data-widget-src="/static/dist/diff-viewer-abc.js"]`)
	props := widgetProps(t, doc, "dv-1")
	if props["patchsetNum"] != float64(3) || props["base"] != "branch" {
		t.Errorf("diff viewer props = %v; want patchsetNum 3, base branch", props)
	}
	if got := doc.Count(`[data-widget="diff-viewer"]`); got != 1 {
		t.Errorf("want exactly one diff-viewer mount; got %d", got)
	}
}

func TestReviewPageNavigationUsesBoostableURLs(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:         "joel/gitstack",
		Namespace:    "joel",
		Name:         "gitstack",
		ReviewID:     "R1",
		PatchsetNum:  5,
		Title:        "t",
		Status:       "open",
		BranchName:   "feat",
		BaseBranch:   "main",
		BaseLabel:    "patch 2",
		BaseKey:      "patchset:2",
		AuthorHandle: "joel",
		CSRFToken:    "tok",
		BaseOptions: []views.ReviewBaseOption{
			{Key: "parent", Label: "parent"},
			{Key: "patchset:2", Label: "patch 2", IsSelected: true},
		},
		StackRows: []views.OpenReviewRow{
			{
				ReviewID: "R1", Status: "open", Title: "bottom", LatestPatchset: 5,
				DiffSummary:     views.ReviewLineSummary{Added: 4, Modified: 2, Removed: 1, Files: 2},
				CodeDiffSummary: views.ReviewLineSummary{Added: 4, Modified: 2, Removed: 1, Files: 2},
			},
			{
				ReviewID: "R2", Status: "open", Title: "top", LatestPatchset: 1,
				DiffSummary:     views.ReviewLineSummary{Added: 90, Modified: 1, Removed: 0, Files: 2},
				CodeDiffSummary: views.ReviewLineSummary{Added: 1, Modified: 1, Removed: 0, Files: 1},
				NoiseFiles:      []views.ReviewNoiseFile{{Path: "package.json", Kind: "dependency manifest", Lines: 89}},
			},
		},
		Patchsets: []views.ReviewPatchsetRow{
			{Num: 1, IsCurrent: false},
			{Num: 5, IsCurrent: true},
		},
	})
	doc.Assert(
		// The top bar's location: namespace and repo only, never the review
		// title. Rendered without a viewer, both are plain boosted links.
		`nav[aria-label="Location"] a[href="/joel"][data-nav-namespace="joel"]`,
		`nav[aria-label="Location"] a[href="/joel/gitstack"][data-nav-repo="gitstack"]`,
		`body[hx-boost="true"]`,
		`nav[aria-label="Stack reviews"] a[data-review-id="R2"][href="/joel/gitstack/reviews/R2"]`,
		`#rv-pop-patch a[href="/joel/gitstack/reviews/R1/1"]`,
		`a[data-review-id="R1"] [title="2 files · +4 ~2 -1"]`,
		`a[data-review-id="R2"] [title="2 files · +1 ~1 · plus 89 lines in a dependency file"]`,
		`#rv-pop-base a[data-base-key="parent"][href="/joel/gitstack/reviews/R1/5?base=parent"]`,
		`#rv-pop-base a[data-base-key="patchset:2"][href="/joel/gitstack/reviews/R1/5?base=patchset%3A2"]`,
	)
}

func TestReviewPagePatchsetMetaHidesInternalKind(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:         "joel/gitstack",
		Namespace:    "joel",
		Name:         "gitstack",
		ReviewID:     "R1",
		PatchsetNum:  2,
		Title:        "t",
		Status:       "open",
		BranchName:   "feat",
		BaseBranch:   "main",
		BaseLabel:    "main",
		BaseKey:      "branch",
		AuthorHandle: "joel",
		CSRFToken:    "tok",
		Patchsets: []views.ReviewPatchsetRow{
			{Num: 1, Kind: "initial", CommitCount: 1},
			{Num: 2, Kind: "force_push", CommitCount: 2, IsCurrent: true},
		},
	})
	html := doc.HTML()
	for _, s := range []string{"force_push", "fast_forward", "initial ·", "rebase ·"} {
		if strings.Contains(html, s) {
			t.Errorf("patchset metadata should not expose internal kind %q", s)
		}
	}
	assertTextHas(t, doc.One(`#rv-pop-patch a[aria-current="page"]`), "2 commits")
}

// The patch popover lists every patchset newest first, the viewed one
// marked, each with its commit count, age, and short sha.
func TestReviewPagePatchMenuListsNewestFirst(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:        "joel/gitstack",
		Namespace:   "joel",
		Name:        "gitstack",
		ReviewID:    "R1",
		PatchsetNum: 2,
		Title:       "t",
		Status:      "open",
		BranchName:  "feat",
		BaseBranch:  "main",
		BaseLabel:   "main",
		BaseKey:     "branch",
		Patchsets: []views.ReviewPatchsetRow{
			{Num: 1, CommitCount: 1, TipSHA: "1111111aaaa"},
			{Num: 2, CommitCount: 2, TipSHA: "2222222bbbb", IsCurrent: true, Age: "1d ago"},
			{Num: 3, CommitCount: 3, TipSHA: "3333333cccc", Age: "2h ago"},
		},
	})
	menu := doc.One(`#rv-pop-patch[role="menu"]`)
	want := []string{"/joel/gitstack/reviews/R1/3", "/joel/gitstack/reviews/R1/2", "/joel/gitstack/reviews/R1/1"}
	if got := attrs(menu.All(`a[role="menuitem"]`), "href"); !slices.Equal(got, want) {
		t.Fatalf("patch menu order = %v; want %v", got, want)
	}
	trigger := doc.One(`[data-testid="review-patch-trigger"][aria-label="Showing patch 2 of 3"]`)
	assertTextHas(t, trigger, "Patch 2 of 3", "P2")
	assertTextHas(t, menu.One(`a[href="/joel/gitstack/reviews/R1/2"][aria-current="page"]`), "2 commits · 1d ago")
	assertTextHas(t, menu.One(`a[href="/joel/gitstack/reviews/R1/3"]`), "3333333")
}

// The newest patch links to the bare review URL, which follows later pushes;
// a page pinned to an older patch gets a Latest link to that bare URL, in the
// bar and in the header.
func TestReviewPagePinnedOlderPatchLinksToLatest(t *testing.T) {
	data := views.ReviewPageData{
		Repo:              "joel/gitstack",
		Namespace:         "joel",
		Name:              "gitstack",
		ReviewID:          "R1",
		PatchsetNum:       2,
		LatestPatchsetNum: 3,
		Pinned:            true,
		Title:             "t",
		Status:            "open",
		BranchName:        "feat",
		BaseBranch:        "main",
		BaseLabel:         "main",
		BaseKey:           "parent",
		Patchsets: []views.ReviewPatchsetRow{
			{Num: 1},
			{Num: 2, IsCurrent: true},
			{Num: 3, Age: "2m ago"},
		},
	}
	doc := renderReviewPage(t, data)
	want := []string{"/joel/gitstack/reviews/R1", "/joel/gitstack/reviews/R1/2", "/joel/gitstack/reviews/R1/1"}
	if got := attrs(doc.One(`#rv-pop-patch`).All(`a[role="menuitem"]`), "href"); !slices.Equal(got, want) {
		t.Fatalf("patch menu links = %v; want %v", got, want)
	}
	doc.Assert(`a[data-testid="review-latest-link"][href="/joel/gitstack/reviews/R1"]`)
	// The notice list says a newer patch exists, and goes to it.
	notice := doc.One(`#rv-header [data-testid="review-notices"] [data-testid="review-newer-notice"]`)
	assertTextHas(t, notice, "You are on patch 2. Patch 3 was pushed 2m ago")
	notice.AssertText(`a[data-testid="review-newer-patchset"][href="/joel/gitstack/reviews/R1"]`, "Go to patch 3")

	// The bare URL, or a pin on the newest patch, has nothing to catch up to.
	for _, pinned := range []bool{false, true} {
		latest := data
		latest.PatchsetNum, latest.Pinned = 3, pinned
		latest.Patchsets = []views.ReviewPatchsetRow{{Num: 1}, {Num: 2}, {Num: 3, IsCurrent: true}}
		doc := renderReviewPage(t, latest)
		doc.AssertNone(`[data-testid="review-latest-link"]`)
		doc.AssertNone(`[data-testid="review-newer-patchset"]`)
	}
}

func TestReviewPageOmitsUntitledPlaceholderForUnnamedReview(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:         "joel/gitstack",
		Namespace:    "joel",
		Name:         "gitstack",
		ReviewID:     "R1",
		PatchsetNum:  1,
		Status:       "open",
		BranchName:   "feat",
		BaseBranch:   "main",
		BaseLabel:    "main",
		BaseKey:      "branch",
		AuthorHandle: "joel",
		CSRFToken:    "tok",
		StackRows: []views.OpenReviewRow{
			{ReviewID: "R1", Status: "open", LatestPatchset: 1},
		},
	})
	doc.AssertText(`[data-testid="review-header"] h1`, "R1")
	text := doc.Text()
	for _, s := range []string{"(untitled)", "(unnamed)", "(unamed)"} {
		if strings.Contains(text, s) {
			t.Errorf("unnamed review should not render placeholder %q", s)
		}
	}
}

func TestReviewPagePreservesConsoleShellDuringBoostedSwap(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:         "joel/gitstack",
		Namespace:    "joel",
		Name:         "gitstack",
		ReviewID:     "R1",
		PatchsetNum:  1,
		Title:        "t",
		Status:       "open",
		BranchName:   "feat",
		BaseBranch:   "main",
		BaseLabel:    "main",
		BaseKey:      "branch",
		AuthorHandle: "joel",
		CSRFToken:    "tok",
	})
	// The JS logic (htmx:beforeCleanupElement, applyBodyClassPreservingHtmxState,
	// gs-console-transition) lives in /static/shell.js, which keys off the
	// body's page classes, so those classes are page identity hooks here.
	doc.Assert(`script[src^="/static/shell.js"]`, `body.page-console.page-review`)
}

func TestReviewPageRendersPendingPushState(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		NoPatchsets:     true,
		HideComments:    true,
		HideDetails:     true,
		Repo:            "joel/gitstack",
		Namespace:       "joel",
		Name:            "gitstack",
		ReviewID:        "R5",
		Title:           "Add file list",
		Status:          "open",
		BranchName:      "feat/foo",
		BaseBranch:      "main",
		AuthorHandle:    "joel",
		CSRFToken:       "tok",
		PositionInStack: 1,
		StackSize:       1,
		PublishCommand:  "gs push",
	})
	// The review-signals island reads is-pending-publish off the pane
	// (ReviewSignals.tsx) to leave it alone, so the class is its contract.
	doc.Assert(`.c__rv-main.is-pending-publish [data-testid="review-pending-push"]`)
	pending := doc.One(`[data-testid="review-pending-push"]`)
	assertTextHas(t, pending, "No patchsets yet", "Run gs push")
	pending.AssertText(`code`, "gs push")
	doc.One(`[data-testid="review-header"]`).AssertNone(`[data-testid="review-diff-summary"]`)
	assertTextHas(t, doc.One(`details[aria-label="Review navigation"]`), "Files appear after the first patchset is pushed.")
	doc.AssertNone(`[data-widget="diff-viewer"]`, `[data-widget="action-panel"]`)
}

func TestReviewPageRendersUncoveredStackSegment(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:            "joel/gitstack",
		Namespace:       "joel",
		Name:            "gitstack",
		ReviewID:        "R2",
		PatchsetNum:     1,
		Title:           "top review",
		Status:          "open",
		BranchName:      "feature",
		BaseBranch:      "main",
		BaseLabel:       "R1",
		BaseKey:         "parent",
		AuthorHandle:    "joel",
		CSRFToken:       "tok",
		PositionInStack: 2,
		StackSize:       2,
		StackRows: []views.OpenReviewRow{
			{ReviewID: "R1", Title: "bottom review", Status: "open", PositionInStack: 1, StackSize: 2},
			{ReviewID: "R2", Title: "top review", Status: "open", PositionInStack: 2, StackSize: 2},
		},
		Uncovered: views.UncoveredCommitSegment{
			CommitCount:   1,
			ShortSHA:      "abc1234",
			LatestSubject: "uncovered sandbox tip",
		},
	})
	doc.AssertText(
		`nav[aria-label="Stack reviews"] a[data-testid="review-stack-uncovered"][href="/joel/gitstack/branches/feature/uncovered"]`,
		"Uncovered 1 commit uncovered sandbox tip / abc1234",
	)
	// The uncovered segment must not link to a fake review.
	doc.AssertNone(`a[href*="/reviews/Uncovered"]`)
}

func TestReviewPageUncoveredModeHidesReviewOnlyPanels(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		IsUncovered:     true,
		HideComments:    true,
		HideDetails:     true,
		Repo:            "joel/gitstack",
		Namespace:       "joel",
		Name:            "gitstack",
		ReviewID:        "uncovered",
		PatchsetNum:     0,
		Title:           "Uncovered commits",
		Status:          "uncovered",
		BranchName:      "feature",
		BaseLabel:       "R2",
		CSRFToken:       "tok",
		CommitCount:     1,
		CanCreateReview: true,
		StackRows: []views.OpenReviewRow{
			{ReviewID: "R2", Title: "top review", Status: "open", PositionInStack: 2, StackSize: 2},
		},
		Uncovered: views.UncoveredCommitSegment{
			BranchName:    "feature",
			CommitCount:   1,
			ShortSHA:      "abc1234",
			LatestSubject: "uncovered sandbox tip",
		},
		DiffViewerSrc: "/static/dist/diff-viewer-abc.js",
		DiffViewerProps: views.DiffViewerProps{
			ReviewID:         "uncovered",
			PatchsetNum:      0,
			Repo:             "joel/gitstack",
			Files:            []views.DiffViewerFile{},
			Comments:         []aggregate.Comment{},
			CommentsDisabled: true,
			DiffUrl:          "/api/v1/repos/joel/gitstack/branches/feature/uncovered/diff",
		},
	})
	header := doc.One(`[data-testid="review-header"]`)
	header.AssertText(`[data-testid="review-chip"]`, "1 commit")
	header.AssertText(`h1`, "Uncovered commits")
	form := header.One(`form[hx-post="/joel/gitstack/branches/feature/uncovered/reviews"]`)
	form.Assert(`input[name="title"][value="uncovered sandbox tip"]`)
	form.AssertText(`button[type="submit"]`, "Create review")
	props := widgetProps(t, doc, "dv-1")
	if props["commentsDisabled"] != true || props["diffUrl"] != "/api/v1/repos/joel/gitstack/branches/feature/uncovered/diff" {
		t.Errorf("diff viewer props = %v; want comments disabled and the uncovered diff URL", props)
	}
	// Review-only panels and chrome stay out of the diff-only view.
	doc.AssertNone(
		`nav[aria-label="Comment threads"]`,
		`[data-rail-section="comments"]`,
		`[data-widget="action-panel"]`,
		`[data-testid="review-rail-maximize"]`,
		`[data-widget="review-layout"]`,
		`[role="separator"][data-edge="rail"]`,
	)
	if strings.Contains(doc.Text(), "Review comments") {
		t.Error("uncovered view offers review comments")
	}
}

// TestReviewPageStackRailRows pins the connected stack list: a base node on
// top, one row per review with id, status, the LGTM marker for approved
// reviews, and the all-lines size on one line (zero parts omitted), with the
// title below.
func TestReviewPageStackRailRows(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:        "joel/gitstack",
		Namespace:   "joel",
		Name:        "gitstack",
		ReviewID:    "R2",
		PatchsetNum: 1,
		Status:      "open",
		BranchName:  "feature",
		BaseBranch:  "main",
		BaseLabel:   "R1",
		StackRows: []views.OpenReviewRow{
			{
				ReviewID: "R1", Title: "bottom review", Status: "open", Approved: true,
				DiffSummary:     views.ReviewLineSummary{Added: 214, Modified: 12, Removed: 31, Files: 3},
				CodeDiffSummary: views.ReviewLineSummary{Added: 200, Modified: 12, Removed: 31, Files: 2},
				NoiseFiles:      []views.ReviewNoiseFile{{Path: "ui/views/x_templ.go", Kind: "generated", Lines: 14}},
			},
			{
				ReviewID: "R2", Title: "top review", Status: "open",
				DiffSummary:     views.ReviewLineSummary{Added: 96, Files: 1},
				CodeDiffSummary: views.ReviewLineSummary{Added: 96, Files: 1},
			},
		},
		FileRows: []components.FileListRow{{Path: "a.go", Status: "M"}},
	})
	stack := doc.One(`nav[aria-label="Stack reviews"]`)
	stack.AssertText(`[data-testid="review-stack-base"]`, "main base")

	r1 := stack.One(`a[data-review-id="R1"]`)
	r1.AssertText(`[data-testid="review-stack-lgtm"]`, "LGTM")
	// The row shows its code lines; the tooltip reads like the page's size
	// line.
	r1.AssertText(`[title="3 files · +200 ~12 -31 · plus 14 lines in a generated file"]`, "+200 ~12 -31")
	assertTextHas(t, r1, "R1", "open", "bottom review")

	r2 := stack.One(`a[data-review-id="R2"][href="/joel/gitstack/reviews/R2"][aria-current="page"]`)
	r2.AssertText(`[title]`, "+96")
	assertTextHas(t, r2, "top review")

	doc.AssertText(`[data-rail-section="files"] > summary`, "Files 1 · vs R1")
	if got := doc.Count(`[data-testid="review-stack-lgtm"]`); got != 1 {
		t.Errorf("want one LGTM marker (approved R1 only); got %d", got)
	}
}

// TestReviewPageCommentsRail pins the Comments section: an open/resolved
// header, one row per thread on this review with location, author, and a
// one-line snippet, resolved rows marked, and sibling threads collapsed under
// "Elsewhere in the stack" as one compact line each.
func TestReviewPageCommentsRail(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:                  "joel/gitstack",
		ReviewID:              "R2",
		PatchsetNum:           1,
		Status:                "open",
		BranchName:            "feature",
		ThreadCount:           3,
		UnresolvedThreadCount: 2,
		CommentLinks: []views.ReviewCommentLink{
			{Label: "Review", Author: "priya", Snippet: "Looks good overall.", Href: "#comment-a"},
			{Label: "repo.templ:142", Path: "ui/views/repo.templ", Author: "dana", Snippet: "Should these agree?", Href: "#comment-b"},
			{Label: "repo_home.go:33", Author: "dana", Snippet: "Is this an N+1?", Href: "#comment-c", Status: "resolved"},
		},
		CommentGroups: []views.ReviewCommentGroup{
			{ReviewID: "R1", Href: "/joel/gitstack/reviews/R1", Links: []views.ReviewCommentLink{
				{Label: "lgtm.go:88", Href: "/joel/gitstack/reviews/R1#comment-d", Status: "resolved", ReviewID: "R1"},
			}},
			{ReviewID: "R2", IsCurrent: true},
		},
	})
	doc.AssertText(`[data-rail-section="comments"] > summary`, "Comments 2 open · 1 resolved")
	threads := doc.One(`nav[aria-label="Comment threads"]`)
	threads.AssertText(`a[href="#comment-b"][title="ui/views/repo.templ"]`, "repo.templ:142 dana Should these agree?")
	threads.AssertText(`a[href="#comment-c"]`, "repo_home.go:33 dana · resolved Is this an N+1?")
	assertTextHas(t, threads, "Elsewhere in the stack")
	threads.AssertText(`a[href="/joel/gitstack/reviews/R1#comment-d"]`, "R1 · lgtm.go:88 resolved")
}

// The base popover groups compare bases in plain language: the default
// first, then earlier patches of this review newest first, with the base
// note at the foot.
func TestReviewPageBasePopoverGroupsOptions(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:        "joel/gitstack",
		Namespace:   "joel",
		Name:        "gitstack",
		ReviewID:    "R5",
		PatchsetNum: 3,
		Status:      "open",
		BranchName:  "feat",
		BaseBranch:  "main",
		BaseLabel:   "R4",
		BaseDetail:  "parent review",
		BaseKey:     "parent",
		BaseSHA:     "a4c91e0ffffffff",
		BaseOptions: []views.ReviewBaseOption{
			{Key: "branch", Label: "main", Detail: "base branch"},
			{Key: "parent", Label: "R4", Detail: "parent review", IsSelected: true, IsDefault: true},
			{Key: "patchset:1", Label: "patch 1", Detail: "same review"},
			{Key: "patchset:2", Label: "patch 2", Detail: "same review"},
		},
		Patchsets: []views.ReviewPatchsetRow{
			{Num: 1, Age: "3d ago"}, {Num: 2, Age: "1d ago"}, {Num: 3, IsCurrent: true},
		},
		StackRows: []views.OpenReviewRow{{ReviewID: "R4", LatestPatchset: 3}},
	})
	pop := doc.One(`#rv-pop-base[role="menu"]`)
	// Read the popover top to bottom: each option by its base key, every
	// other row by its text.
	var got []string
	for _, row := range pop.All(`#rv-pop-base > *`) {
		if key := row.Attr("data-base-key"); key != "" {
			got = append(got, key)
		} else if text := row.Text(); text != "" {
			got = append(got, text)
		}
	}
	want := []string{
		"Compare patch 3 against",
		"parent",
		"branch",
		"Earlier patches of R5",
		"patchset:2",
		"patchset:1",
		"Diffing against parent review R4 at patch 3 (a4c91e0).",
	}
	if !slices.Equal(got, want) {
		t.Errorf("base popover rows = %q; want %q", got, want)
	}
	assertTextHas(t, pop.One(`[data-base-key="patchset:2"]`), "What changed since patch 2")
	assertTextHas(t, pop.One(`[data-base-key="patchset:1"]`), "What changed since the first push")
	assertTextHas(t, doc.One(`[data-testid="review-base-trigger"]`), "vs parent", "R4")
}

// Before the action-panel island mounts, the bar holds the status button's
// shape (its three tiles) and the primary action, disabled. Approvals and
// checks live only in the island's status button: the old LGTM chip and
// checks pill are gone.
func TestReviewPageBarStatusPlaceholder(t *testing.T) {
	data := views.ReviewPageData{
		Repo:        "joel/gitstack",
		ReviewID:    "R5",
		PatchsetNum: 4,
		Status:      "open",
		BranchName:  "feat",
	}
	data.ActionPanelProps.Capabilities.CanLGTM = true
	doc := renderReviewPage(t, data)
	doc.Assert(
		`[data-widget="action-panel"] .rv-st[disabled] .rv-tiles .rv-tile.is-idle svg.rv-i`,
		`[data-widget="action-panel"] .rv-primary[data-action="lgtm"][disabled]`,
	)
	doc.AssertNone(`[data-testid="signals-lgtm-chip"]`)
	doc.AssertNone(`[data-testid="review-checks-trigger"]`)
	doc.AssertNone(`#rv-checks-slot`)
	if n := len(doc.All(`.rv-st .rv-tile`)); n != 3 {
		t.Errorf("placeholder tiles = %d, want 3", n)
	}
}

// TestReviewPageSizeLine pins the review's size line: it sits in the header
// under the title (not the diff toolbar), leads with the code lines with zero
// parts left out, and states the lines left out of that count in words, as
// extra to it ("plus"), with the files listed in a CSS hover tip.
func TestReviewPageSizeLine(t *testing.T) {
	doc := renderReviewPage(t, views.ReviewPageData{
		Repo:            "joel/gitstack",
		Namespace:       "joel",
		Name:            "gitstack",
		ReviewID:        "R5",
		PatchsetNum:     1,
		Title:           "Size line",
		Status:          "open",
		BranchName:      "feat",
		DiffSummary:     views.ReviewLineSummary{Added: 43, Modified: 21, Files: 3},
		CodeDiffSummary: views.ReviewLineSummary{Added: 43, Files: 1},
		NoiseFiles: []views.ReviewNoiseFile{
			{Path: "ui/views/a_templ.go", Kind: "generated", Lines: 12},
			{Path: "ui/views/b_templ.go", Kind: "generated", Lines: 9},
		},
		FileRows: []components.FileListRow{
			{Path: "a.go", Status: "A", AddedLines: 43},
			{Path: "ui/views/a_templ.go", Status: "M", ModifiedLines: 12, DiscountedForSummary: true},
			{Path: "ui/views/b_templ.go", Status: "M", ModifiedLines: 9, DiscountedForSummary: true},
		},
	})
	line := doc.One(`[data-testid="review-header"] [data-testid="review-diff-summary"]`)
	line.AssertText(`[title="Lines of code: 43 added"]`, "+43")
	line.AssertText(`button[data-testid="review-noise"][aria-describedby="rv-noise-tip"]`, "plus 21 lines in generated files")
	line.AssertText(`#rv-noise-tip[role="tooltip"][data-testid="review-noise-tip"]`,
		"Not in the code count ui/views/a_templ.go generated 12 lines ui/views/b_templ.go generated 9 lines")
	line.AssertNone(`.c__rv-blocks`)
	if text := line.Text(); !strings.HasPrefix(text, "3 files +43 plus 21 lines in generated files") {
		t.Errorf("size line = %q", text)
	}
	if strings.Contains(line.Text(), "~") {
		t.Errorf("zero parts and the second bare count should be gone from the size line")
	}
}

// The pane's has-lgtm class means "meets the approval policy": under
// min_lgtms = 2 one LGTM reads as not approved. has-lgtm is the state class
// the review-signals island keeps live on the pane, so it is the contract
// asserted here.
func TestReviewPageApprovalFollowsPolicyNotCount(t *testing.T) {
	data := views.ReviewPageData{
		Repo: "joel/gitstack", ReviewID: "R5", PatchsetNum: 1, Status: "open", BranchName: "feat",
		ActiveLGTMs: []views.ReviewLGTMRow{{Reviewer: views.ReviewIdentityRow{Handle: "dana", ULID: "U-DANA"}, GrantedAtPatchset: 1}},
		Approved:    false,
	}
	doc := renderReviewPage(t, data)
	doc.AssertNone(`.has-lgtm`)

	data.Approved = true
	renderReviewPage(t, data).Assert(`.c__rv-main.has-lgtm [data-testid="review-header"]`)
}
