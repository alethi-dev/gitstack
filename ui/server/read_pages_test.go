package server_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/ui/htmltest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/views"
)

// readPage is one request against the diffs fixture and the facts its
// answer must carry.
type readPage struct {
	name, path string
	header     map[string]string
	status     int    // 0 means 200
	location   string // the redirect's target
	diff       *shownDiff
	text       map[string]string // selector of one element to its whole text
	has, none  []string          // selectors
}

// shownDiff is the diff a page hands its diff viewer.
type shownDiff struct {
	patchset int
	base     string // the selected compare base
	against  string // the commit that base resolved to, "" to leave it unchecked
	oldSide  string // the commit old-side comments attach to, "" when they can't
	tip      string
	files    []string // status and path, "renamed old -> new" for a rename
}

// pageDiff reads the diff viewer's props off a page. The rail's file list,
// where a page has one, must list the same files.
func pageDiff(t *testing.T, doc htmltest.Node) shownDiff {
	t.Helper()
	var props views.DiffViewerProps
	if err := json.Unmarshal([]byte(doc.One(`script#props-dv-1`).Text()), &props); err != nil {
		t.Fatalf("diff viewer props: %v", err)
	}
	if props.PatchsetNum > 0 && props.DiffVersion != uiserver.DiffRenderVersion() {
		t.Errorf("diff version = %q; want the server's %q", props.DiffVersion, uiserver.DiffRenderVersion())
	}
	d := shownDiff{patchset: props.PatchsetNum, base: props.Base, against: props.BaseSha, oldSide: props.OldSideBase, tip: props.TipSha}
	var paths []string
	for _, f := range props.Files {
		paths = append(paths, f.Path)
		if f.OldPath != nil {
			d.files = append(d.files, f.Status+" "+*f.OldPath+" -> "+f.Path)
		} else {
			d.files = append(d.files, f.Status+" "+f.Path)
		}
	}
	if doc.Has(`[data-testid="file-list"]`) {
		var rail []string
		for _, li := range doc.All(`[data-testid="file-list"] li`) {
			rail = append(rail, li.Attr("data-path"))
		}
		if !slices.Equal(rail, paths) {
			t.Errorf("rail lists %q; the diff viewer shows %q", rail, paths)
		}
	}
	return d
}

// TestReadPages checks what the review, stack, commit and History pages and
// the navbar's search fragments show for one repo whose reviews and commits
// cover the unusual shapes: a second patchset over a moved base, a PR-synced
// review, renames and binary files, root and merge commits, and commits in
// no review. How each value is computed is pinned by the characterize_*.json
// goldens; this is that it reaches the page.
func TestReadPages(t *testing.T) {
	t.Parallel()
	e := newReadsEnv(t, "acme")
	c := e.fx.Commits
	const repo = "/acme/diffs"
	q := func(kv ...string) string {
		v := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			v.Set(kv[i], kv[i+1])
		}
		return "?" + v.Encode()
	}
	commit := func(name string) string { return repo + "/commit/" + c[name] }
	link := func(href string) string { return `a[href="` + href + `"]` }
	historyTab := func(n int) string { return fmt.Sprintf(`nav[aria-label="History"] a:nth-child(%d)`, n) }
	notFound := []string{`section[aria-label="Page not found"]`}

	r1Files := []string{
		"modified café.txt", "added data.bin", "deleted gone.txt", "modified logo.png", "modified main.go",
		"added my notes.txt", "renamed draft.txt -> naïve.txt", "renamed old_name.txt -> new_name.txt",
	}
	// R1 at its second and latest patchset, with or without it in the URL.
	r1Diff := &shownDiff{patchset: 2, base: "branch", oldSide: c["m1"], tip: c["a2"], files: r1Files}
	r1Text := map[string]string{
		`title`:                                  "greeter: farewell · acme/diffs · gitstack",
		`h1`:                                     "R1 greeter: farewell",
		`#rv-rail-files > summary`:               "Files 8 · vs main",
		`[data-testid="review-diff-summary"]`:    "8 files +7 ~4 -1",
		`[data-testid="review-ribbon-position"]`: "1 of 2",
		`[data-testid="review-base-note"]`:       "Diffing against main at " + c["m1"][:7] + ".",
		`[data-action="land"]`:                   "Land",
		`script#props-lp-1`:                      `{"reviewId":"R1","repo":"acme/diffs","currentPatchset":2,"base":"branch","existingPatchsets":[1,2]}`,
		`script#props-rs-1`:                      `{"reviewId":"R1","repo":"acme/diffs","patchset":2,"branch":"feat","initialApproved":false}`,
	}
	r1Has := []string{
		`#rv-rail-stack a[aria-current="page"][data-review-id="R1"]`,
		`#rv-rail-stack a[href="/acme/diffs/reviews/R2"][data-review-id="R2"]`,
		`#rv-rail-stack [data-testid="review-stack-uncovered"][href="/acme/diffs/branches/feat/uncovered"]`,
		`[data-testid="review-patch-trigger"][aria-label="Showing patch 2 of 2"]`,
		`[data-testid="review-base-menu"] [data-base-key="branch"][aria-current="true"]`,
		`[data-testid="review-base-menu"] [data-base-key="patchset:1"]`,
		`script#props-ap-1:contains('"can_land":true'):contains('"initialAggregate":{"review_id":"R1"')`,
	}
	r1None := []string{`[data-testid="review-newer-notice"]`, `[data-testid="review-latest-link"]`}

	pages := []readPage{
		{name: "review", path: repo + "/reviews/R1/2", diff: r1Diff, text: r1Text, has: r1Has, none: r1None},
		{name: "review at its latest patchset", path: repo + "/reviews/R1", diff: r1Diff, text: r1Text, has: r1Has, none: r1None},
		{
			name: "review against its first patchset", path: repo + "/reviews/R1/2" + q("base", "patchset:1"),
			diff: &shownDiff{patchset: 2, base: "patchset:1", tip: c["a2"], files: []string{"modified main.go"}},
			text: map[string]string{
				`#rv-rail-files > summary`:            "Files 1 · vs patch 1",
				`[data-testid="review-diff-summary"]`: "1 file ~1",
				`[data-testid="review-base-note"]`:    "Diffing against patch 1 of R1, with changes from lower reviews left out.",
			},
			has: []string{
				`[data-testid="review-base-trigger"][aria-label="Compared to patch 1"]`,
				`[data-testid="review-base-menu"] [data-base-key="patchset:1"][aria-current="true"]`,
			},
		},
		{
			name: "review at an old patchset", path: repo + "/reviews/R1/1",
			diff: &shownDiff{patchset: 1, base: "branch", oldSide: c["m0"], tip: c["a1"], files: r1Files},
			text: map[string]string{
				`[data-testid="review-newer-patchset"]`: "Go to patch 2",
				`[data-testid="review-description"]`:    "The body explains the change over two lines.",
				`[data-testid="review-base-note"]`:      "Diffing against main at " + c["m0"][:7] + ".",
			},
			has: []string{
				`[data-testid="review-patch-trigger"][aria-label="Showing patch 1 of 2"]`,
				`[data-testid="review-latest-link"][href="/acme/diffs/reviews/R1"]`,
			},
			none: []string{`[data-base-key="patchset:1"]`},
		},
		{
			name: "upper review against its parent", path: repo + "/reviews/R2/1",
			diff: &shownDiff{patchset: 1, base: "parent", oldSide: c["a2"], tip: c["b1"], files: []string{"modified big.txt", "modified main.go"}},
			text: map[string]string{
				`#rv-rail-files > summary`:               "Files 2 · vs R1",
				`[data-testid="review-ribbon-position"]`: "2 of 2",
				`[data-testid="review-base-note"]`:       "Diffing against parent review R1 at patch 2 (" + c["a2"][:7] + ").",
				`[data-action="land"]`:                   "Land 2 reviews",
			},
			has: []string{
				`[data-testid="review-base-menu"] [data-base-key="parent"][aria-current="true"]`,
				`[data-testid="review-base-menu"] [data-base-key="branch"]`,
			},
		},
		{
			// main moved after the PR branched: the diff starts at the merge base.
			name: "PR-synced review", path: repo + "/reviews/R3/1",
			diff: &shownDiff{patchset: 1, base: "branch", oldSide: c["m0"], tip: c["p1"], files: []string{"added pr.txt"}},
			text: map[string]string{
				`[data-testid="review-base-note"]`: "Diffing against main at " + c["m0"][:7] + ".",
				`[data-action="merge-pr"]`:         "Merge PR",
			},
			has:  []string{`script#props-ap-1:contains('"can_land":false'):contains('"is_pr_synced":true')`},
			none: []string{`[data-action="land"]`, `[data-testid="review-stack-draft"]`},
		},
		{
			// main's change conflicts with patchset 1, which so can't be
			// replayed onto the new base: the diff is against its tip.
			name: "review against a patchset that does not replay", path: repo + "/reviews/R6/2" + q("base", "patchset:1"),
			diff: &shownDiff{patchset: 2, base: "patchset:1", against: c["x1"], tip: c["x2"], files: []string{"modified README.md"}},
			text: map[string]string{`#rv-rail-files > summary`: "Files 1 · vs patch 1"},
		},
		{name: "review against an unknown base", path: repo + "/reviews/R1/2" + q("base", "nope"), status: http.StatusBadRequest, text: map[string]string{`body`: "unknown review base"}},
		{
			name: "stack overview", path: repo + "/branches/feat",
			text: map[string]string{
				`[data-testid="stack-overview-meta"]`:                         "O olive May 20 feat into main 9 files +10979 ~5 -1",
				`[data-testid="stack-description"]`:                           "Greeter farewell, then fill big.",
				`[data-testid="stack-description"] strong`:                    "fill",
				`[data-testid="stack-description-form"] textarea`:             "Greeter farewell, then **fill** big.",
				`[data-testid="stack-overview-row"][data-review-id="R1"] .t`:  "greeter: farewell",
				`[data-testid="stack-overview-row"][data-review-id="R2"] .t`:  "big: fill",
				`[data-testid="stack-overview-row"][data-review-id="R2"] .sz`: "+10972 ~1",
				`[data-testid="stack-overview-uncovered"]`:                    "Uncovered 1 commit huge: add / " + c["u1"][:7],
				`[data-testid="stack-overview-next"]`:                         "Start with R1",
			},
			has: []string{
				`[data-testid="stack-overview-row"][data-draft] [data-review-chip="R1"][data-state="ready"]`,
				`main[data-stacks-events="/api/v1/repos/acme/diffs/events?branch=feat"]`,
			},
		},
		{
			name: "uncovered commits", path: repo + "/branches/feat/uncovered",
			diff: &shownDiff{base: "parent", tip: c["u1"], files: []string{"added huge.txt", "added notes.txt"}},
			text: map[string]string{`[data-testid="review-diff-summary"]`: "2 files +39590"},
			has:  []string{`#uncovered-review-title[value="huge: add"]`},
		},
		{name: "uncovered commits of a covered branch", path: repo + "/branches/pr/uncovered", status: http.StatusNotFound, has: notFound},

		{
			// The commit page diffs R1's first patchset the way the review does.
			name: "commit", path: commit("a1"),
			diff: &shownDiff{base: "parent", tip: c["a1"], files: r1Files},
			text: map[string]string{`h1`: "greeter: farewell, rename and tidy", `h1 + pre`: "The body explains the change over two lines."},
			has:  []string{link(commit("m0")), `section:contains("8 files +7 -1")`},
			none: []string{`[data-testid="commit-nav"]`},
		},
		{
			name: "root commit", path: commit("m0"),
			diff: &shownDiff{base: "parent", tip: c["m0"], files: []string{
				"added README.md", "added big.txt", "added café.txt", "added draft.txt",
				"added gone.txt", "added logo.png", "added main.go", "added old_name.txt",
			}},
			text: map[string]string{`h1`: "initial"},
			has:  []string{link(commit("m1")) + `[data-testid="commit-newer"]`},
			none: []string{`section:contains("parent")`},
		},
		{
			// A merge shows what it brought to its first parent.
			name: "merge commit", path: commit("g1"),
			diff: &shownDiff{base: "parent", tip: c["g1"], files: []string{"added pr.txt"}},
			text: map[string]string{`h1`: "merge pr"},
			has:  []string{link(commit("m1"))},
			none: []string{link(commit("p1"))},
		},
		{name: "unknown commit", path: repo + "/commit/bogus", status: http.StatusNotFound, has: notFound},

		{
			name: "history commits", path: repo + "/history/commits",
			text: map[string]string{
				historyTab(1): "Reviews 0 landed",
				historyTab(2): "Commits 2",
				`[data-testid="history-commit-row"][data-sha="` + c["m1"] + `"] a[title="readme: say more"]`: "readme: say more",
				`[data-testid="history-commit-row"][data-sha="` + c["m0"] + `"] a[title="initial"]`:          "initial",
				`[data-history-day-summary]`: "2 commits",
			},
			// The activity strip ends on the server clock's day.
			has: []string{`[data-history-bar][title="Oct 2 · 0 commits"]:last-of-type`},
		},
		{
			// Of feat's five commits, the three that touched main.go.
			name: "history commits of a branch's file", path: repo + "/history/commits" + q("branch", "feat", "path", "main.go"),
			text: map[string]string{
				`[data-history-branch] > summary`: "feat",
				historyTab(1):                     "Reviews 0 landed",
				historyTab(2):                     "Commits 5",
				`[data-history-day-summary]`:      "3 commits",
			},
			has: []string{
				`[data-testid="history-commit-row"][data-sha="` + c["b1"] + `"]`,
				`[data-testid="history-commit-row"][data-sha="` + c["a2"] + `"]`,
				`[data-testid="history-commit-row"][data-sha="` + c["m0"] + `"]`,
				`a[data-testid="history-path-chip"][href="/acme/diffs/history/commits?branch=feat"]`,
			},
			none: []string{`[data-testid="history-commit-row"][data-sha="` + c["u1"] + `"]`},
		},
		{name: "history commits of an unknown branch", path: repo + "/history/commits" + q("branch", "nope"), status: http.StatusNotFound, has: notFound},
		{
			// R1's first patchset is no longer on feat: nothing to list, but
			// the box still offers the commit.
			name: "history search for a commit off the branch", path: repo + "/history/commits" + q("branch", "feat", "q", c["a1"][:7]),
			header: map[string]string{"HX-Request": "true", "HX-Target": "history-results"},
			has: []string{
				`[data-testid="history-empty"]`,
				`#history-jump[hx-swap-oob] a[data-history-jump-open][href="` + commit("a1") + `"]`,
			},
			none: []string{`[data-testid="history-commit-row"]`},
		},
		{
			name: "history jump to a commit off the branch", path: repo + "/history/commits" + q("branch", "feat", "q", c["a1"][:7], "jump", "1"),
			status: http.StatusSeeOther, location: commit("a1"),
		},
		{
			name: "history reviews of a branch with none landed", path: repo + "/history" + q("branch", "feat"),
			text: map[string]string{
				`[data-testid="history-empty"]`: "No reviews have landed on this branch yet.",
				historyTab(1):                   "Reviews 0 landed",
				historyTab(2):                   "Commits 5",
			},
		},
		{
			name: "history path suggestions on a branch", path: repo + "/history/paths" + q("branch", "feat", "pq", "ma"),
			text: map[string]string{`[data-history-path-item]`: "main.go"},
			has:  []string{link(repo + "/history?branch=feat&path=main.go")},
		},
		{
			name: "last change to a branch's file", path: repo + "/-/last-change" + q("rev", "feat", "path", "main.go", "branch", "feat"),
			has: []string{
				link(commit("b1")) + `[title="big: fill"]`,
				link(repo+"/history/commits?branch=feat&path=main.go") + `[data-testid="cb-history-link"]`,
			},
		},
		{
			name: "last change at a commit", path: repo + "/-/last-change" + q("rev", c["u1"]),
			has: []string{
				link(commit("u1")) + `[title="huge: add"]`,
				link(repo+"/history/commits") + `[data-testid="cb-history-link"]`,
			},
		},

		{name: "missing repo", path: "/acme/nope", status: http.StatusNotFound, has: notFound},
		{name: "stacks of a missing repo", path: "/acme/nope/stacks", status: http.StatusNotFound, has: notFound},

		{
			// Seven lines each side of the match, not the whole file.
			name: "code preview", path: "/-/nav/code/preview" + q("repo", "acme/diffs", "rev", "main", "path", "main.go", "line", "31", "q", "total"),
			text: map[string]string{
				`[data-preview-func]`:                          "in helper",
				`[data-preview-code] > div:first-child`:        "24 func (g *Greeter) Count() int {",
				`[data-preview-code] > [data-preview-current]`: "31 total += i",
				`[data-preview-code] > div:last-child`:         "38 return total + helper(4)",
			},
		},
		{
			name: "code preview of a binary file", path: "/-/nav/code/preview" + q("repo", "acme/diffs", "rev", "main", "path", "logo.png", "line", "1"),
			text: map[string]string{`[data-preview-note]`: "Binary file."},
			none: []string{`[data-preview-code]`},
		},
		{
			// R1 matches by title, R2 by the stack's description.
			name: "search", path: "/-/nav/search" + q("repo", "acme/diffs", "rev", "main", "q", "greet"),
			text: map[string]string{
				link(repo+"/reviews/R2") + ` [data-search-snippet]`: "Greeter farewell, then **fill** big.",
			},
			has:  []string{link(repo + "/reviews/R1"), `[data-search-group="symbols"]`, `[data-search-group="code"]`},
			none: []string{link(repo+"/reviews/R1") + ` [data-search-snippet]`},
		},
		{
			name: "search for a commit in no landed review", path: "/-/nav/search" + q("repo", "acme/diffs", "q", c["a1"][:7]),
			text: map[string]string{`[data-search-item="commit"] [data-search-sha]`: c["a1"][:8]},
			has:  []string{link(commit("a1")) + `[data-search-item="commit"]`},
			none: []string{`[data-search-item="review"]`},
		},
		{
			name: "search that finds nothing", path: "/-/nav/search" + q("repo", "acme/diffs", "q", "go to feat"),
			text: map[string]string{`[data-search-empty]`: `Nothing matching "go to feat"`},
			none: []string{`[data-search-item]`},
		},
	}
	for _, p := range pages {
		t.Run(p.name, func(t *testing.T) {
			status, h, body := e.get(t, p.path, p.header)
			if want := max(p.status, http.StatusOK); status != want {
				t.Fatalf("GET %s = %d; want %d\n%s", p.path, status, want, body)
			}
			if got := h.Get("Location"); got != p.location {
				t.Errorf("Location = %q; want %q", got, p.location)
			}
			doc := htmltest.Parse(t, body)
			if p.diff != nil {
				got, want := pageDiff(t, doc), *p.diff
				if !slices.Equal(got.files, want.files) {
					t.Errorf("files = %q; want %q", got.files, want.files)
				}
				if want.against != "" && got.against != want.against {
					t.Errorf("diff is against %q; want %q", got.against, want.against)
				}
				if got.patchset != want.patchset || got.base != want.base || got.oldSide != want.oldSide || got.tip != want.tip {
					t.Errorf("diff viewer shows %+v; want %+v", got, want)
				}
			}
			for sel, want := range p.text {
				doc.AssertText(sel, want)
			}
			doc.Assert(p.has...)
			doc.AssertNone(p.none...)
		})
	}
}
