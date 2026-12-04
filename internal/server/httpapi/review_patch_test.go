package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/diffmap"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// patchPages reads every page of a review's patch, following next_cursor.
func patchPages(t *testing.T, base string, q url.Values) []reviewPatchResponse {
	t.Helper()
	var pages []reviewPatchResponse
	for {
		var page reviewPatchResponse
		res := getJSON(t, base+"?"+q.Encode(), &page)
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s?%s = %d", base, q.Encode(), res.StatusCode)
		}
		pages = append(pages, page)
		if !page.More {
			if page.NextCursor != "" {
				t.Fatalf("last page has a cursor %q", page.NextCursor)
			}
			return pages
		}
		if len(pages) > 50 {
			t.Fatal("paging does not end")
		}
		q.Set("cursor", page.NextCursor)
	}
}

func joinedPatch(pages []reviewPatchResponse) string {
	var b strings.Builder
	for _, p := range pages {
		for _, f := range p.Files {
			b.WriteString(f.Patch)
		}
	}
	return b.String()
}

func pagePaths(pages []reviewPatchResponse) []string {
	var out []string
	for _, p := range pages {
		for _, f := range p.Files {
			out = append(out, f.Path)
		}
	}
	return out
}

// TestReviewPatchMatchesReviewDiff: the patch is what gs review diff
// prints (git diff base tip, base the patchset's own) and starts where the
// review page's default compare base does, for a bottom review, a
// mid-stack one, a bottom review recorded with no base, and a PR.
func TestReviewPatchMatchesReviewDiff(t *testing.T) {
	t.Parallel()
	ts, srv, fx := reviewContentFixture(t)
	c := fx.Commits
	git := gitIn(t, fx.Bare)
	repo := srv.repoID(context.Background(), "tester", "diffs")
	api := ts.URL + "/api/v1/repos/tester/diffs/reviews/"
	for _, tc := range []struct {
		review   string
		patchset int
		base     string
	}{
		{"R1", 2, c["m1"]}, // bottom, recorded base
		{"R1", 1, c["m0"]}, // an earlier patchset, on its own base
		{"R2", 1, c["a2"]}, // mid-stack: the review below's tip
		{"R4", 1, c["m1"]}, // bottom with no recorded base: merge-base with main
		{"R3", 1, c["m0"]}, // a PR: where it branched from the recorded base
		{"R7", 1, c["m1"]}, // two commits
	} {
		t.Run(tc.review, func(t *testing.T) {
			q := url.Values{"patchset": {strconv.Itoa(tc.patchset)}}
			pages := patchPages(t, api+tc.review+"/patch", q)
			first := pages[0]
			if first.BaseSHA != tc.base || first.Patchset != tc.patchset {
				t.Fatalf("base %s patchset %d; want %s, %d", first.BaseSHA, first.Patchset, tc.base, tc.patchset)
			}
			want := git("diff", "--no-color", first.BaseSHA, first.TipSHA)
			got := joinedPatch(pages)
			omitted := false
			for _, p := range pages {
				for _, f := range p.Files {
					omitted = omitted || f.PatchOmitted
				}
			}
			if !omitted && got != want {
				t.Errorf("patch differs from git diff %s %s\n--- got\n%s\n--- want\n%s", first.BaseSHA[:7], first.TipSHA[:7], got, want)
			}
			// The review page's default compare base, when this is the
			// patchset it shows by default.
			latest := tc.review != "R1" || tc.patchset == 2
			if latest {
				refs, _, _, err := uiserver.ResolveReviewDiffTarget(t.Context(), srv.diffs, repo, tc.review, tc.patchset, "")
				if err != nil {
					t.Fatal(err)
				}
				if refs.BaseSHA != first.BaseSHA || refs.TipSHA != first.TipSHA {
					t.Errorf("review page diffs %s..%s; the patch %s..%s", refs.BaseSHA[:7], refs.TipSHA[:7], first.BaseSHA[:7], first.TipSHA[:7])
				}
			}
		})
	}
}

// TestReviewPatchPaging: a review's files over several pages, by count and
// by size, with no file lost or listed twice.
func TestReviewPatchPaging(t *testing.T) {
	ts, _, _ := reviewContentFixture(t)
	url1 := ts.URL + "/api/v1/repos/tester/diffs/reviews/R1/patch"
	whole := patchPages(t, url1, url.Values{})
	if len(whole) != 1 || whole[0].TotalFiles < 5 || len(whole[0].Files) != whole[0].TotalFiles {
		t.Fatalf("one page = %+v", whole)
	}
	all := pagePaths(whole)

	byCount := patchPages(t, url1, url.Values{"limit": {"2"}})
	if len(byCount) != (len(all)+1)/2 {
		t.Errorf("%d pages of 2 for %d files", len(byCount), len(all))
	}
	if got := pagePaths(byCount); !slices.Equal(got, all) {
		t.Errorf("paged by 2 = %v; want %v", got, all)
	}
	if joinedPatch(byCount) != joinedPatch(whole) {
		t.Error("paged patches differ from the single page")
	}
	for _, p := range byCount {
		if p.TotalFiles != len(all) {
			t.Errorf("total_files = %d; want %d", p.TotalFiles, len(all))
		}
	}

	// By size: a page holds what fits, and the file that does not starts
	// the next page.
	defer func(n int64) { reviewPatchPageBytes = n }(reviewPatchPageBytes)
	reviewPatchPageBytes = 300
	bySize := patchPages(t, url1, url.Values{})
	if len(bySize) < 3 {
		t.Errorf("%d pages under a 300-byte budget; want several", len(bySize))
	}
	if got := pagePaths(bySize); !slices.Equal(got, all) {
		t.Errorf("paged by size = %v; want %v", got, all)
	}
	if joinedPatch(bySize) != joinedPatch(whole) {
		t.Error("size-paged patches differ from the single page")
	}
	for _, p := range bySize {
		if p.Truncated {
			t.Errorf("a size-paged page is marked truncated: %+v", p)
		}
	}
}

// TestReviewPatchOmitsOversizedFile: a file whose patch is over the
// per-file cap is listed with patch_omitted and no patch.
func TestReviewPatchOmitsOversizedFile(t *testing.T) {
	t.Parallel()
	ts, _, _ := reviewContentFixture(t)
	var page reviewPatchResponse
	getJSON(t, ts.URL+"/api/v1/repos/tester/diffs/reviews/R2/patch", &page)
	if !page.Truncated || page.More {
		t.Fatalf("page = truncated %v more %v; want truncated, no more", page.Truncated, page.More)
	}
	seen := map[string]compareFile{}
	for _, f := range page.Files {
		seen[f.Path] = f
	}
	if big := seen["big.txt"]; !big.PatchOmitted || big.Patch != "" || big.Added == 0 {
		t.Errorf("big.txt = %+v; want listed with its counts, patch omitted", big)
	}
	if m := seen["main.go"]; m.PatchOmitted || !strings.Contains(m.Patch, "+\t\"eleven\": 11,") {
		t.Errorf("main.go = %+v; want its patch", m)
	}
}

func TestReviewPatchETagAndErrors(t *testing.T) {
	t.Parallel()
	ts, _, _ := reviewContentFixture(t)
	api := ts.URL + "/api/v1/repos/tester/diffs/reviews/"
	res := authedGet(t, api+"R1/patch?limit=2")
	var page reviewPatchResponse
	_ = json.NewDecoder(res.Body).Decode(&page)
	res.Body.Close()
	etag := res.Header.Get("ETag")
	if res.StatusCode != http.StatusOK || etag == "" || page.NextCursor == "" {
		t.Fatalf("status %d etag %q cursor %q", res.StatusCode, etag, page.NextCursor)
	}
	again := authedGetWithETag(t, api+"R1/patch?limit=2", etag)
	again.Body.Close()
	if again.StatusCode != http.StatusNotModified {
		t.Errorf("matching If-None-Match = %d; want 304", again.StatusCode)
	}
	next := authedGetWithETag(t, api+"R1/patch?limit=2&cursor="+url.QueryEscape(page.NextCursor), etag)
	next.Body.Close()
	if next.StatusCode != http.StatusOK || next.Header.Get("ETag") == etag {
		t.Errorf("the next page = %d with ETag %q; want 200 and its own ETag", next.StatusCode, next.Header.Get("ETag"))
	}
	// Patchsets with the same base and tip (a rebase that kept both) are
	// still told apart.
	if reviewPatchETag("R1", 1, page.BaseSHA, page.TipSHA, 0, 100) == reviewPatchETag("R1", 3, page.BaseSHA, page.TipSHA, 0, 100) {
		t.Error("two patchsets of one diff share an ETag")
	}
	// A refused page carries no ETag.
	out := authedGet(t, api+"R1/patch?cursor=999."+patchDiffTag(page.BaseSHA, page.TipSHA))
	out.Body.Close()
	if out.StatusCode != http.StatusBadRequest || out.Header.Get("ETag") != "" {
		t.Errorf("out-of-range cursor = %d with ETag %q; want 400 and none", out.StatusCode, out.Header.Get("ETag"))
	}

	for _, tc := range []struct {
		path   string
		status int
		code   string
	}{
		{"R99/patch", http.StatusNotFound, "unknown_review_id"},
		{"R1/patch?patchset=9", http.StatusNotFound, "unknown_patchset"},
		{"R1/patch?patchset=-1", http.StatusBadRequest, "bad_request"},
		{"R1/patch?limit=0", http.StatusBadRequest, "bad_request"},
		{"R1/patch?cursor=nope", http.StatusBadRequest, "invalid_cursor"},
		{"R1/patch?cursor=01." + strings.Repeat("0", 12), http.StatusBadRequest, "invalid_cursor"},
		{"R1/patch?cursor=999." + patchDiffTag(page.BaseSHA, page.TipSHA), http.StatusBadRequest, "invalid_cursor"},
		// A cursor from patchset 2's diff, read against patchset 1.
		{"R1/patch?patchset=1&cursor=" + url.QueryEscape(page.NextCursor), http.StatusConflict, "cursor_stale"},
	} {
		res := authedGet(t, api+tc.path)
		var env struct {
			Error struct{ Code string } `json:"error"`
		}
		_ = json.NewDecoder(res.Body).Decode(&env)
		res.Body.Close()
		if res.StatusCode != tc.status || env.Error.Code != tc.code {
			t.Errorf("%s = %d %q; want %d %q", tc.path, res.StatusCode, env.Error.Code, tc.status, tc.code)
		}
	}
}

// TestReviewDetailDiffSize: GET /reviews/{id} sizes the latest
// patchset's diff as the patch endpoint lists it.
func TestReviewDetailDiffSize(t *testing.T) {
	t.Parallel()
	ts, _, _ := reviewContentFixture(t)
	api := ts.URL + "/api/v1/repos/tester/diffs/reviews/"
	for _, id := range []string{"R1", "R2", "R4", "R7"} {
		var detail struct {
			ReviewID     string `json:"review_id"`
			Additions    *int   `json:"additions"`
			Deletions    *int   `json:"deletions"`
			ChangedFiles *int   `json:"changed_files"`
		}
		getJSON(t, api+id, &detail)
		var page reviewPatchResponse
		getJSON(t, api+id+"/patch", &page)
		added, removed := 0, 0
		for _, f := range page.Files {
			added += f.Added
			removed += f.Removed
		}
		if detail.ReviewID != id || detail.Additions == nil || detail.Deletions == nil || detail.ChangedFiles == nil ||
			*detail.Additions != added || *detail.Deletions != removed || *detail.ChangedFiles != page.TotalFiles || page.More {
			t.Errorf("%s detail = %+v; want +%d -%d over %d files", id, detail, added, removed, page.TotalFiles)
		}
	}
}

// unusualNames are R1's files whose names git C-quotes in its plain
// output or that a rename gives a non-ASCII name: each is listed by its
// real path, with its own patch, wherever a file list is read.
var unusualNames = []struct{ path, oldPath, status, line string }{
	{"café.txt", "", "M", "+café\n"},
	{"my notes.txt", "", "A", "+notes\n"},
	{"naïve.txt", "draft.txt", "R", "+eta\n"},
}

func checkUnusualFiles(t *testing.T, where string, files []compareFile) {
	t.Helper()
	byPath := map[string]compareFile{}
	for _, f := range files {
		byPath[f.Path] = f
	}
	for _, want := range unusualNames {
		f, ok := byPath[want.path]
		if !ok {
			t.Errorf("%s: %q not listed; files %v", where, want.path, slices.Collect(maps.Keys(byPath)))
			continue
		}
		if f.Status != want.status || f.OldPath != want.oldPath || f.Added != 1 {
			t.Errorf("%s: %q = %s from %q, +%d; want %s from %q, +1", where, want.path, f.Status, f.OldPath, f.Added, want.status, want.oldPath)
		}
		if !strings.Contains(f.Patch, want.line) {
			t.Errorf("%s: %q patch %q; want it to add %q", where, want.path, f.Patch, want.line)
		}
	}
}

// TestUnusualFileNames: /compare and /patch, paged a file at a time, list
// a non-ASCII name, a name with a space and a rename to a non-ASCII name
// by their real paths with their patches, /compare?path= finds each, and
// a line comment on each places on the file it was left on.
func TestUnusualFileNames(t *testing.T) {
	t.Parallel()
	ts, _, fx := reviewContentFixture(t)
	c := fx.Commits
	api := ts.URL + "/api/v1/repos/tester/diffs"

	var cmp compareResponse
	if res := getJSON(t, api+"/compare/"+c["m1"]+"..."+c["a2"], &cmp); res.StatusCode != http.StatusOK {
		t.Fatalf("compare = %d", res.StatusCode)
	}
	checkUnusualFiles(t, "compare", cmp.Files)
	for _, want := range unusualNames {
		var one compareResponse
		q := url.Values{"path": {want.path}}
		if res := getJSON(t, api+"/compare/"+c["m1"]+"..."+c["a2"]+"?"+q.Encode(), &one); res.StatusCode != http.StatusOK || len(one.Files) != 1 {
			t.Fatalf("compare ?path=%s = %d, %d files", want.path, res.StatusCode, len(one.Files))
		}
		checkUnusualFiles(t, "compare ?path="+want.path, append(one.Files, cmp.Files...))
	}

	pages := patchPages(t, api+"/reviews/R1/patch", url.Values{"limit": {"1"}})
	var files []compareFile
	for _, p := range pages {
		files = append(files, p.Files...)
	}
	if len(pages) != len(files) || len(files) != pages[0].TotalFiles {
		t.Fatalf("%d pages of one file for %d files, total_files %d", len(pages), len(files), pages[0].TotalFiles)
	}
	checkUnusualFiles(t, "patch", files)

	for _, want := range unusualNames {
		body := "on " + want.path
		op, _ := json.Marshal(map[string]any{"ops": []any{map[string]any{
			"op": "comment_created", "body": body,
			"anchor": map[string]any{"kind": "line", "commit_sha": c["a2"], "file": want.path, "start_line": 1, "end_line": 1},
		}}})
		res := authedPost(t, api+"/reviews/R1/submit", string(op))
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("comment on %q = %d: %s", want.path, res.StatusCode, raw)
		}
		var agg aggregate.Aggregate
		if err := json.Unmarshal(raw, &agg); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, cm := range agg.Comments {
			if cm.Body != body {
				continue
			}
			found = true
			if cm.Anchor.File != want.path || cm.Display == nil || cm.Display.Status != diffmap.StatusActive || cm.Display.File != want.path || cm.Display.StartLine != 1 {
				t.Errorf("comment on %q: anchor %+v display %+v; want active on %q:1", want.path, cm.Anchor, cm.Display, want.path)
			}
		}
		if !found {
			t.Errorf("comment on %q is not in the review", want.path)
		}
	}
}
