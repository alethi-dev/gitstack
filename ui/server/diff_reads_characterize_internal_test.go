package server

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/server/internal/fixtures"
)

// These tests pin what the diff, commit, history and search reads of the
// web UI compute from fixture repos (review compare bases including a
// replayed patchset base, file lists, highlighted file diffs, context
// expansion, commit pages, uncovered segments, branch-delta previews,
// history lists and lookups), and how many git processes they cost, so
// moving those reads behind the gitserver boundary changes neither.
// Regenerate the golden files with -update only for an intended change.

// diffsServer builds the diffs fixture as ns/diffs with its people and
// registry record. Each test passes its own ns, so caches keyed by repo
// start cold.
func diffsServer(t *testing.T, ns string) (*Server, reviewfixture.DiffsRepo, aggregate.Deps) {
	t.Helper()
	root := repocachetest.Root(t)
	fx := reviewfixture.BuildDiffs(t, root, ns)
	db := dbtest.Open(t)
	us := users.NewSQLiteStore(db)
	for ulid, handle := range map[string]string{
		reviewfixture.Owner:    reviewfixture.OwnerHandle,
		reviewfixture.Writer:   reviewfixture.WriterHandle,
		reviewfixture.Reviewer: reviewfixture.ReviewerHandle,
	} {
		if err := us.Add(context.Background(), users.User{ULID: ulid, Handle: handle, DisplayName: strings.ToUpper(handle), CreatedAt: "2026-05-01T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	rps := registry.NewSQLiteStore(db)
	if err := rps.Create(context.Background(), fx.Rec); err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{RepoRoot: root, Users: us, Repos: rps}}
	return s, fx, aggregate.Deps{Repos: rps, Users: us, RepoRoot: root}
}

// reviewAgg loads a review's aggregate the way the review page does.
func reviewAgg(t *testing.T, deps aggregate.Deps, fx reviewfixture.DiffsRepo, id string, ps int) *aggregate.Aggregate {
	t.Helper()
	psQ := ""
	if ps > 0 {
		psQ = strconv.Itoa(ps)
	}
	agg, _, err := aggregate.GetReview(context.Background(), deps, fx.Rec.Namespace, fx.Rec.Name, id, psQ, "all", reviewfixture.Owner)
	if err != nil {
		t.Fatalf("aggregate %s: %v", id, err)
	}
	return agg
}

func errString(err error) any {
	if err == nil {
		return nil
	}
	return map[string]string{"error": err.Error()}
}

// TestCharacterizeReviewDiffs pins each review's compare-base options and
// selection, the file list against the selected base, and every file's
// highlighted diff, through both the review page (aggregate) and the API
// (store) resolvers.
func TestCharacterizeReviewDiffs(t *testing.T) {
	t.Parallel()
	s, fx, deps := diffsServer(t, "acme")
	ctx := context.Background()
	got := map[string]any{}
	cases := []struct {
		name, id string
		ps       int
		base     string
	}{
		{"r1-ps2-default", "R1", 2, ""},
		{"r1-ps2-patchset1", "R1", 2, "patchset:1"},
		{"r1-ps1-default", "R1", 1, ""},
		{"r2-default", "R2", 1, ""},
		{"r2-branch", "R2", 1, "branch"},
		{"r3-pr-default", "R3", 1, ""},
		{"r4-empty-base", "R4", 1, ""},
		{"r5-recorded", "R5", 1, ""},
		{"r5-branch", "R5", 1, "branch"},
		{"r6-ps2-patchset1-clash", "R6", 2, "patchset:1"},
		{"r1-unknown-base", "R1", 2, "nope"},
		{"r1-unknown-patchset", "R1", 9, ""},
	}
	for _, c := range cases {
		refs, sel, opts, err := ResolveReviewDiffTarget(ctx, s.diffs(), fxRepo(fx), c.id, c.ps, c.base)
		entry := map[string]any{"refs": refs, "selected": sel, "options": opts, "err": errString(err)}
		aggPS := c.ps
		if c.name == "r1-unknown-patchset" {
			aggPS = 0
		}
		agg := reviewAgg(t, deps, fx, c.id, aggPS)
		refs2, sel2, opts2, err2 := ResolveReviewDiffTargetFromAggregate(ctx, s.diffs(), fxRepo(fx), agg, c.ps, c.base)
		if !reflect.DeepEqual(refs, refs2) || !reflect.DeepEqual(sel, sel2) || !reflect.DeepEqual(opts, opts2) || (err == nil) != (err2 == nil) {
			t.Errorf("%s: store and aggregate resolvers disagree:\n%+v %+v %v\n%+v %+v %v", c.name, refs, sel, err, refs2, sel2, err2)
		}
		if err != nil {
			got[c.name] = entry
			continue
		}
		rows, err := computeFileList(ctx, s.diffs(), fxRepo(fx), refs.BaseSHA, refs.TipSHA, refs.BaseBranch, map[string]int{"main.go": 2})
		entry["files"], entry["files_err"] = rows, errString(err)
		diffs := map[string]any{}
		for _, row := range rows {
			fd, err := ComputeFileDiff(ctx, s.diffs(), fxRepo(fx), refs.BaseSHA, refs.TipSHA, refs.BaseTreeSHA, refs.BaseBranch, row.Path)
			if err != nil {
				diffs[row.Path] = errString(err)
				continue
			}
			diffs[row.Path] = fd
		}
		_, err = ComputeFileDiff(ctx, s.diffs(), fxRepo(fx), refs.BaseSHA, refs.TipSHA, refs.BaseTreeSHA, refs.BaseBranch, "not-in-diff.txt")
		diffs["not-in-diff.txt"] = errString(err)
		entry["diffs"] = diffs
		got[c.name] = entry
	}
	_, _, _, err := ResolveReviewDiffTarget(ctx, s.diffs(), fxRepo(fx), "R99", 1, "")
	got["unknown-review"] = errString(err)

	// The review page's stack rail and the branch page.
	agg := reviewAgg(t, deps, fx, "R2", 0)
	rows, uncovered, err := buildReviewStackRows(ctx, s.reviews(), s.diffs(), fx.Rec.RepoID(), agg)
	got["stack_rows"] = map[string]any{"rows": rows, "uncovered": uncovered, "err": errString(err)}
	for _, branch := range []string{"feat", "solo2", "rec", "delta", "missing"} {
		bs, err := LoadBranchStack(ctx, s.reviews(), s.diffs(), fx.Rec.RepoID(), branch)
		got["branch_stack/"+branch] = map[string]any{"stack": bs, "err": errString(err)}
	}
	desc, html, err := loadStackDescription(ctx, s.reviews(), fx.Rec.RepoID(), "feat")
	got["stack_description"] = map[string]any{"raw": desc, "html": html, "err": errString(err)}
	desc, html, err = loadStackDescription(ctx, s.reviews(), fx.Rec.RepoID(), "pr")
	got["stack_description_none"] = map[string]any{"raw": desc, "html": html, "err": errString(err)}
	compareGolden(t, "characterize_review_diffs.json", got)
}

// TestCharacterizeCommitAndUncoveredDiffs pins the commit page's diff
// (vs the first parent, the empty tree for a root, the first parent for a
// merge), the uncovered segment's diff, and the branch-delta preview.
func TestCharacterizeCommitAndUncoveredDiffs(t *testing.T) {
	t.Parallel()
	s, fx, _ := diffsServer(t, "acme")
	ctx := context.Background()
	got := map[string]any{}
	for _, name := range []string{"a1", "m0", "g1", "main", "bogus", "u1"} {
		rev := fx.Commits[name]
		if rev == "" {
			rev = name
		}
		base, baseTree, full, err := CommitDiffRefs(ctx, s.diffs(), fxRepo(fx), rev)
		entry := map[string]any{"base": base, "base_tree": baseTree, "sha": full, "err": errString(err)}
		data, found, err := LoadCommitDetail(ctx, s.diffs(), fx.Rec.RepoID(), rev, "csrf", "/dv.js", "/boot.js")
		data.WhenRel = ""
		entry["detail"], entry["found"], entry["detail_err"] = data, found, errString(err)
		if found {
			diffs := map[string]any{}
			for _, f := range data.DiffViewerProps.Files {
				fd, err := ComputeFileDiff(ctx, s.diffs(), fxRepo(fx), base, full, baseTree, "", f.Path)
				if err != nil {
					diffs[f.Path] = errString(err)
					continue
				}
				diffs[f.Path] = fd
			}
			entry["diffs"] = diffs
		}
		got["commit/"+name] = entry
	}
	for _, branch := range []string{"feat", "pr", "missing"} {
		target, found, err := ResolveUncoveredDiffTarget(ctx, s.diffs(), fxRepo(fx), branch)
		entry := map[string]any{"target": target, "found": found, "err": errString(err)}
		sv, svErr := s.reviews().Stack(ctx, fx.Rec.RepoID(), branch)
		if svErr == nil {
			t2, found2, err2 := uncoveredTargetFromStack(ctx, s.diffs(), fxRepo(fx), sv)
			if !reflect.DeepEqual(target, t2) || found != found2 || (err == nil) != (err2 == nil) {
				t.Errorf("%s: uncovered targets disagree: %+v %v / %+v %v", branch, target, found, t2, found2)
			}
		}
		if found {
			rows, err := computeFileList(ctx, s.diffs(), fxRepo(fx), target.Segment.BaseSHA, target.Segment.TipSHA, "", nil)
			entry["files"], entry["files_err"] = rows, errString(err)
			diffs := map[string]any{}
			for _, row := range rows {
				fd, err := ComputeFileDiff(ctx, s.diffs(), fxRepo(fx), target.Segment.BaseSHA, target.Segment.TipSHA, target.BaseTreeSHA, "", row.Path)
				if err != nil {
					diffs[row.Path] = errString(err)
					continue
				}
				diffs[row.Path] = fd
			}
			entry["diffs"] = diffs
		}
		got["uncovered/"+branch] = entry
	}
	for _, pair := range [][2]string{
		{"main", "delta"}, {"main", "main"}, {"main", "missing"}, {"main", "feat"},
		{"delta", "main"}, {"feat", "delta"}, {" main ", " delta "}, {"-x", "delta"},
	} {
		p, err := previewBranchDelta(ctx, s.diffs(), fxRepo(fx), "main", pair[0], pair[1])
		got["preview/"+pair[0]+".."+pair[1]] = map[string]any{"preview": p, "err": errString(err)}
	}
	compareGolden(t, "characterize_commit_diffs.json", got)
}

// TestCharacterizeContextLines pins the diff viewer's context expansion:
// plain and block ranges, clamping, and every refusal.
func TestCharacterizeContextLines(t *testing.T) {
	t.Parallel()
	s, fx, _ := diffsServer(t, "acme")
	ctx := context.Background()
	c := fx.Commits
	got := map[string]any{}
	cases := []struct {
		name, sha, path   string
		start, end, block int
	}{
		{"main-1-12", c["a2"], "main.go", 1, 12, 0},
		{"main-block-down", c["a2"], "main.go", 30, 45, 29},
		{"main-block-up", c["a2"], "main.go", 20, 35, 36},
		{"main-past-eof", c["a2"], "main.go", 500, 510, 0},
		{"main-clamp", c["a2"], "main.go", 60, 200, 0},
		{"base-side", c["m0"], "README.md", 1, 3, 0},
		{"big-over-highlight-cap", c["b1"], "big.txt", 1, 3, 0},
		{"huge-too-large", c["u1"], "huge.txt", 1, 3, 0},
		{"binary", c["a1"], "logo.png", 1, 3, 0},
		{"missing", c["a1"], "nope.txt", 1, 3, 0},
		{"deleted", c["a1"], "gone.txt", 1, 3, 0},
		{"leading-slash", c["a2"], "/main.go", 1, 3, 0},
		{"dot-slash", c["a2"], "./main.go", 1, 3, 0},
		{"directory", c["a2"], ".", 1, 3, 0},
		{"non-ascii", c["a2"], "café.txt", 1, 1, 0},
		{"bad-range", c["a2"], "main.go", 5, 4, 0},
		{"tree-id", mustRevParse(t, fx.Bare, c["a2"]+"^{tree}"), "main.go", 1, 2, 0},
	}
	for _, cs := range cases {
		cl, err := ComputeContextLines(ctx, s.diffs(), fxRepo(fx), cs.sha, cs.path, cs.start, cs.end, cs.block)
		got[cs.name] = map[string]any{"lines": cl, "err": errString(err)}
	}
	compareGolden(t, "characterize_context_lines.json", got)
}

// TestCharacterizeHistoryReads pins the History pages' git reads: the
// branch log and its stats, commit counts, path filters, path
// suggestions, the jump box, the commit page's neighbours, and the
// navbar's commit lookup.
func TestCharacterizeHistoryReads(t *testing.T) {
	t.Parallel()
	s, fx, _ := diffsServer(t, "acme")
	ctx := context.Background()
	got := map[string]any{}
	for _, rev := range []string{"main", "feat", "merged", fx.Commits["a1"], "nope", "-x"} {
		commits, truncated, err := loadBranchLog(ctx, s.history(), fxRepo(fx), rev, 4)
		got["log/"+rev] = map[string]any{"commits": commits, "truncated": truncated, "err": errString(err), "count": countBranchCommits(ctx, s.history(), fxRepo(fx), rev)}
	}
	var shas []string
	for _, n := range []string{"g1", "a1", "m0", "b1", "u1"} {
		shas = append(shas, fx.Commits[n])
	}
	got["stats"] = loadCommitStats(ctx, s.history(), fxRepo(fx), shas)
	for _, q := range [][2]string{{"feat", "main.go"}, {"feat", "big.txt"}, {"main", "nope"}, {"nope", "main.go"}, {"merged", "pr.txt"}} {
		set, err := pathCommits(ctx, s.history(), fxRepo(fx), q[0], q[1], 10)
		got["path/"+q[0]+":"+q[1]] = map[string]any{"set": set, "err": errString(err)}
	}
	sha, err := s.history().ResolveCommit(ctx, fxRepo(fx), "feat")
	got["resolve/feat"] = map[string]any{"sha": sha, "err": errString(err)}
	_, err = s.history().ResolveCommit(ctx, fxRepo(fx), "nope")
	got["resolve/nope"] = errString(err)
	entries, err := s.historyPathEntries(ctx, fxRepo(fx), sha)
	paths := make([]string, 0, len(entries))
	for _, e := range entries {
		paths = append(paths, e.path+map[bool]string{true: "/", false: ""}[e.dir])
	}
	got["path_entries"] = map[string]any{"paths": paths, "err": errString(err)}
	clock := historyClock{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), Loc: time.UTC}
	people := newHistoryPeople(s.opts.Users)
	for _, q := range []string{fx.Commits["a1"][:7], fx.Commits["a1"], "0000", "beef", "R1"} {
		got["jump/"+q] = historyJump(ctx, s.reviews(), s.history(), fx.Rec.RepoID(), q, nil, people, clock)
	}
	got["prefix/all-hex"] = commitsWithPrefix(ctx, s.history(), fxRepo(fx), fx.Commits["m0"][:4], 5)
	got["describe"] = describeCommits(ctx, s.history(), fxRepo(fx), shas)
	for _, n := range []string{"m0", "m1", "a1"} {
		nb, err := s.history().FirstParentNeighbors(ctx, fxRepo(fx), fx.Commits["m1"], fx.Commits[n], 10)
		newer, older, found := nb.Newer, nb.Older, nb.Found
		got["neighbors/"+n] = map[string]any{"newer": newer, "older": older, "found": found, "err": errString(err)}
	}
	for _, n := range []string{"m0", "m1", "a1"} {
		data, found, err := LoadCommitDetail(ctx, s.diffs(), fx.Rec.RepoID(), fx.Commits[n], "csrf", "", "")
		if !found || err != nil {
			t.Fatalf("commit %s: %v %v", n, found, err)
		}
		s.commitHistoryContext(ctx, fx.Rec.Namespace, fx.Rec.Name, &data)
		got["commit_nav/"+n] = map[string]any{"on_default": data.OnDefault, "newer": data.NewerURL, "older": data.OlderURL}
	}
	for _, p := range []string{"", "main.go", "README.md", "nope", "../x"} {
		bc, found, err := lastPathCommit(ctx, s.history(), fxRepo(fx), fx.Commits["u1"], p)
		got["last_change/"+p] = map[string]any{"commit": bc, "found": found, "err": errString(err)}
	}
	for _, prefix := range []string{fx.Commits["a1"][:6], fx.Commits["m0"][:4], "ffffff"} {
		cs, err := navLookupCommits(ctx, s.history(), fxRepo(fx), prefix)
		got["nav_lookup/"+prefix] = map[string]any{"commits": cs, "err": errString(err)}
		got["nav_commits/"+prefix] = s.navSearchCommits(ctx, &fx.Rec, prefix)
	}
	for _, rev := range []string{"main", "HEAD", "feat", fx.Commits["a1"][:8], "nope"} {
		got["resolvable/"+rev] = resolvable(ctx, s, fx, rev)
	}
	got["default_branch"] = headBranch(ctx, s.gitReads(), fxRepo(fx))
	compareGolden(t, "characterize_history_reads.json", got)
}

func mustRevParse(t *testing.T, bare, rev string) string {
	t.Helper()
	sha, err := gitBytes(context.Background(), bare, "rev-parse", rev)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(sha))
}

// TestCharacterizeDiffGitCost pins the git processes behind each diff
// read, cold and then warm from its caches.
func TestCharacterizeDiffGitCost(t *testing.T) {
	s, fx, deps := diffsServer(t, "cost")
	ctx := context.Background()
	c := fx.Commits
	agg := reviewAgg(t, deps, fx, "R1", 0)
	agg2 := reviewAgg(t, deps, fx, "R2", 0)
	sv, err := s.reviews().Stack(ctx, fx.Rec.RepoID(), "feat")
	if err != nil {
		t.Fatal(err)
	}
	count := fixtures.CountGit(t, fx.Rec.ID, fx.Bare)
	measure := func(name string, max int, f func()) {
		t.Helper()
		f()
		assertGitCost(t, name, count(), max)
	}
	var refs aggregate.PatchsetRef
	for _, pass := range []string{"cold", "warm"} {
		measure("review base/"+pass, map[string]int{"cold": 1, "warm": 1}[pass], func() {
			refs, _, _, _ = ResolveReviewDiffTargetFromAggregate(ctx, s.diffs(), fxRepo(fx), agg, 2, "")
		})
		// Warm, the storage core also checks the replayed tree is still in
		// the repo's cache, which an eviction empties (cachedReplayTree).
		measure("review base patchset/"+pass, map[string]int{"cold": 5, "warm": 2}[pass], func() {
			_, _, _, _ = ResolveReviewDiffTargetFromAggregate(ctx, s.diffs(), fxRepo(fx), agg, 2, "patchset:1")
		})
		measure("api review base/"+pass, map[string]int{"cold": 6, "warm": 6}[pass], func() {
			_, _, _, _ = ResolveReviewDiffTarget(ctx, s.diffs(), fxRepo(fx), "R1", 2, "")
		})
		measure("file list/"+pass, map[string]int{"cold": 2, "warm": 0}[pass], func() {
			_, _ = computeFileList(ctx, s.diffs(), fxRepo(fx), refs.BaseSHA, refs.TipSHA, refs.BaseBranch, nil)
		})
		measure("file diff/"+pass, map[string]int{"cold": 5, "warm": 0}[pass], func() {
			_, _ = ComputeFileDiff(ctx, s.diffs(), fxRepo(fx), refs.BaseSHA, refs.TipSHA, refs.BaseTreeSHA, refs.BaseBranch, "main.go")
		})
		measure("context lines/"+pass, map[string]int{"cold": 2, "warm": 2}[pass], func() {
			_, _ = ComputeContextLines(ctx, s.diffs(), fxRepo(fx), c["a2"], "main.go", 30, 45, 29)
		})
		measure("stack rows/"+pass, map[string]int{"cold": 8, "warm": 6}[pass], func() {
			_, _, _ = buildReviewStackRows(ctx, s.reviews(), s.diffs(), fx.Rec.RepoID(), agg2)
		})
		measure("commit detail/"+pass, map[string]int{"cold": 3, "warm": 1}[pass], func() {
			_, _, _ = LoadCommitDetail(ctx, s.diffs(), fx.Rec.RepoID(), c["a1"], "", "", "")
		})
		measure("commit refs/"+pass, map[string]int{"cold": 1, "warm": 1}[pass], func() {
			_, _, _, _ = CommitDiffRefs(ctx, s.diffs(), fxRepo(fx), c["a1"])
		})
		measure("api uncovered/"+pass, map[string]int{"cold": 7, "warm": 7}[pass], func() {
			_, _, _ = ResolveUncoveredDiffTarget(ctx, s.diffs(), fxRepo(fx), "feat")
		})
		measure("page uncovered/"+pass, map[string]int{"cold": 1, "warm": 1}[pass], func() {
			_, _, _ = uncoveredTargetFromStack(ctx, s.diffs(), fxRepo(fx), sv)
		})
		measure("preview/"+pass, map[string]int{"cold": 11, "warm": 11}[pass], func() {
			_, _ = previewBranchDelta(ctx, s.diffs(), fxRepo(fx), "main", "main", "delta")
		})
		measure("description/"+pass, map[string]int{"cold": 2, "warm": 2}[pass], func() {
			_, _, _ = loadStackDescription(ctx, s.reviews(), fx.Rec.RepoID(), "feat")
		})
	}
}

// TestCharacterizeHistoryGitCost pins the git processes behind the
// History pages' reads, the commit page's and the navbar's lookups.
func TestCharacterizeHistoryGitCost(t *testing.T) {
	s, fx, _ := diffsServer(t, "hcost")
	ctx := context.Background()
	c := fx.Commits
	count := fixtures.CountGit(t, fx.Rec.ID, fx.Bare)
	measure := func(name string, max int, f func()) {
		t.Helper()
		f()
		assertGitCost(t, name, count(), max)
	}
	clock := historyClock{Now: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), Loc: time.UTC}
	people := newHistoryPeople(s.opts.Users)
	measure("branch log", 2, func() { _, _, _ = loadBranchLog(ctx, s.history(), fxRepo(fx), "feat", historyCommitsScanMax) })
	measure("count", 2, func() { _ = countBranchCommits(ctx, s.history(), fxRepo(fx), "feat") })
	measure("stats", 1, func() { _ = loadCommitStats(ctx, s.history(), fxRepo(fx), []string{c["a1"], c["b1"]}) })
	measure("path commits", 2, func() { _, _ = pathCommits(ctx, s.history(), fxRepo(fx), "feat", "main.go", historyCommitsScanMax) })
	measure("jump", 3, func() {
		_ = historyJump(ctx, s.reviews(), s.history(), fx.Rec.RepoID(), c["a1"][:7], nil, people, clock)
	})
	// Before the move this was a resolve (1) then the walk (1); the git
	// side's one call does both.
	measure("neighbors with resolve", 2, func() { _, _ = s.history().FirstParentNeighbors(ctx, fxRepo(fx), c["m1"], c["m0"], 10) })
	measure("resolve", 1, func() { _, _ = s.history().ResolveCommit(ctx, fxRepo(fx), "feat") })
	measure("last change", 1, func() { _, _, _ = lastPathCommit(ctx, s.history(), fxRepo(fx), c["u1"], "main.go") })
	measure("nav lookup", 3, func() { _, _ = navLookupCommits(ctx, s.history(), fxRepo(fx), c["a1"][:6]) })
	measure("default branch", 0, func() { _ = headBranch(ctx, s.gitReads(), fxRepo(fx)) })
	measure("resolvable", 0, func() { _ = resolvable(ctx, s, fx, "feat") })
}

// fxRepo is the diffs fixture's repo id.
func fxRepo(fx reviewfixture.DiffsRepo) gitserver.RepoID {
	return fx.Rec.RepoID()
}

// resolvable is the History pages' ?branch= check.
func resolvable(ctx context.Context, s *Server, fx reviewfixture.DiffsRepo, rev string) bool {
	_, err := resolveCommitID(ctx, s.gitReads(), fxRepo(fx), rev)
	return err == nil
}
