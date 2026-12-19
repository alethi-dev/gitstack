package server

import (
	"context"
	"errors"
	"html"
	"net/url"
	pathpkg "path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/tracing"
	"github.com/alethi-dev/gitstack/ui/theme"
	"github.com/alethi-dev/gitstack/ui/views"
)

var errUnknownRepoBranch = errors.New("unknown repo branch")

// git reads the repo's refs, commits, README and license files; rv is the
// review state (stack lines, uncovered commits, stack descriptions,
// approvals). doc is the license file the README panel shows instead of
// the README ("" or an unknown name shows the README). head is the branch
// HEAD names (headBranch), from the same read of the refs.
func loadRepoHomeData(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, visibility, csrf, requestedBranch, doc, defaultBranch string, agg *views.OpenReviewsByBranch, rv repoHomeReviews) (data views.RepoHomeData, head string, err error) {
	ns, name := repo.Namespace, repo.Name
	st, err := loadRepoHomeBranchState(ctx, git, repo, requestedBranch, defaultBranch, agg, rv)
	if err != nil {
		return views.RepoHomeData{}, "", err
	}
	primaryBranch := st.primary
	treeURL := ""
	if primaryBranch != "" {
		treeURL = repoTreeURL(ns, name, primaryBranch)
	}
	rctx, endSpan := tracing.Start(ctx, "repohome.reviewable")
	reviewable := repoHomeReviewableBranches(rctx, git, repo, st.defaultName, st.branches, openReviewCountsByBranch(agg), st.stacked)
	endSpan()

	data = views.RepoHomeData{
		Namespace:          ns,
		Name:               name,
		CSRF:               csrf,
		Visibility:         visibility,
		ReadmeBranch:       primaryBranch,
		PrimaryBranch:      primaryBranch,
		DefaultBase:        st.defaultName,
		TreeURL:            treeURL,
		OpenReviewCount:    totalOpenReviews(agg),
		Branches:           st.rows,
		BranchGroups:       st.groups,
		Uncovered:          st.uncoveredByBranch[primaryBranch],
		ReviewableBranches: reviewable,
	}

	if primaryBranch != "" {
		rctx, endSpan := tracing.Start(ctx, "repohome.readme")
		ct, err := openCodeTree(rctx, git, repo, primaryBranch)
		var root []TreeEntry
		if err == nil {
			if tree, err := ct.list(rctx, "", false); err == nil {
				root = tree.Entries
				data.Readme = loadReadme(rctx, ct, ns, name, root)
			}
		}
		endSpan()
		if root != nil {
			lctx, endSpan := tracing.Start(ctx, "repohome.license")
			loadRepoHomeLicenses(lctx, ct, &data, root, requestedBranch, doc)
			endSpan()
		}
		for _, row := range st.rows {
			if row.Name == primaryBranch {
				data.PrimaryCommit = row.LatestCommit
			}
		}
	}
	return data, st.head, nil
}

// repoHomeBranchState is the branch half of the repo home: every branch,
// which one the page shows, and the Open stacks groups. The page's lazy
// fragments (the branch switcher's full list, the stack cards) rebuild it
// without the README and the rest of the page.
type repoHomeBranchState struct {
	branches          []string
	head              string
	primary           string
	defaultName       string
	rows              []views.RepoHomeBranch
	uncoveredByBranch map[string]views.UncoveredCommitSegment
	stacked           map[string]bool
	groups            []views.RepoHomeBranchGroup
}

// rv carries each open review's approval-policy verdict
// (Server.repoHomeApprovals) and the facts the stack lines come from.
func loadRepoHomeBranchState(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, requestedBranch, defaultBranch string, agg *views.OpenReviewsByBranch, rv repoHomeReviews) (repoHomeBranchState, error) {
	ns, name := repo.Namespace, repo.Name
	sctx, endSpan := tracing.Start(ctx, "repohome.refs")
	refs, err := git.Refs(sctx, repo)
	endSpan()
	if err != nil {
		return repoHomeBranchState{}, err
	}
	branches := branchNames(refs)
	openByBranch := openReviewCountsByBranch(agg)
	uncoveredByBranch, stacked, err := repoHomeUncoveredByBranch(ctx, rv, branches)
	if err != nil {
		return repoHomeBranchState{}, err
	}
	primaryBranch, err := primaryRepoBranch(refs.DefaultBranch, branches, requestedBranch, defaultBranch)
	if err != nil {
		return repoHomeBranchState{}, err
	}
	// The default ("main") branch is resolved independently of the selected
	// branch so the merged Branches panel can always surface it alongside the
	// current branch, even when the user is viewing a different one.
	defaultBranchName, _ := primaryRepoBranch(refs.DefaultBranch, branches, "", defaultBranch)
	sctx, endSpan = tracing.Start(ctx, "repohome.branch_tips")
	branchRows := repoHomeBranches(sctx, git, repo, ns, name, branches, primaryBranch, openByBranch, uncoveredByBranch)
	endSpan()
	stackRows := append(append([]views.RepoHomeBranch(nil), branchRows...), laneRows(agg)...)
	groups := repoHomeBranchGroups(ns, name, primaryBranch, defaultBranchName, stackRows, agg, rv.approvals, uncoveredByBranch)
	loadStackDescriptions(ctx, rv, groups)
	return repoHomeBranchState{
		branches:          branches,
		head:              headBranchOf(refs),
		primary:           primaryBranch,
		defaultName:       defaultBranchName,
		rows:              branchRows,
		uncoveredByBranch: uncoveredByBranch,
		stacked:           stacked,
		groups:            groups,
	}, nil
}

// loadRepoHomeStackGroups builds just the groups the Open stacks cards
// need: the existing branches with open reviews (the page's rows come from
// the branch list too), with their LGTMs and descriptions. It skips the
// per-branch uncovered-commit walk, which the cards never show.
func loadRepoHomeStackGroups(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, agg *views.OpenReviewsByBranch, rv repoHomeReviews) ([]views.RepoHomeBranchGroup, error) {
	ns, name := repo.Namespace, repo.Name
	refs, err := git.Refs(ctx, repo)
	if err != nil {
		return nil, err
	}
	branches := branchNames(refs)
	withReviews := map[string]bool{}
	if agg != nil {
		for _, b := range agg.Branches {
			withReviews[b.BranchName] = len(b.Reviews) > 0
		}
	}
	var rows []views.RepoHomeBranch
	for _, b := range branches {
		if withReviews[b] {
			rows = append(rows, views.RepoHomeBranch{Name: b})
		}
	}
	rows = append(rows, laneRows(agg)...)
	groups := repoHomeBranchGroups(ns, name, "", "", rows, agg, rv.approvals, nil)
	loadStackDescriptions(ctx, rv, groups)
	return groups, nil
}

// laneRows are the contributor lanes with open reviews: stacks the Open
// stacks panel lists with the branches', which are no branch the view
// switches to (they have no refs/heads ref).
func laneRows(agg *views.OpenReviewsByBranch) []views.RepoHomeBranch {
	if agg == nil {
		return nil
	}
	var out []views.RepoHomeBranch
	for _, b := range agg.Branches {
		if views.IsLane(b.BranchName) && len(b.Reviews) > 0 {
			out = append(out, views.RepoHomeBranch{Name: b.BranchName})
		}
	}
	return out
}

// loadStackDescriptions fills each group's stack description,
// which titles the stack row and opens its card, from the facts' stack
// lines, or each group's stack when the facts could not be read.
// Best-effort: a stack whose description failed to load shows none.
func loadStackDescriptions(ctx context.Context, rv repoHomeReviews, groups []views.RepoHomeBranchGroup) {
	if rv.factsErr != nil {
		for i := range groups {
			if sv, err := rv.reviews.Stack(ctx, rv.repo, groups[i].BranchName); err == nil && sv.Description != "" {
				groups[i].Description = sv.Description
			}
		}
		return
	}
	if rv.facts == nil {
		return
	}
	descs := map[string]string{}
	for _, l := range rv.facts.lines {
		descs[l.Branch] = l.Description
	}
	for i := range groups {
		if d := descs[groups[i].BranchName]; d != "" {
			groups[i].Description = d
		}
	}
}

// branchNames lists refs' branch names, sorted.
func branchNames(refs gitserver.Refs) []string {
	out := make([]string, 0, len(refs.Branches))
	for _, b := range refs.Branches {
		out = append(out, b.Name)
	}
	return out
}

// primaryRepoBranch picks the branch the page shows: the requested one,
// else the registry's default branch, HEAD's branch, main, or the first.
func primaryRepoBranch(headBranch string, branches []string, requestedBranch, defaultBranch string) (string, error) {
	if requestedBranch != "" {
		if !slices.Contains(branches, requestedBranch) {
			return "", errUnknownRepoBranch
		}
		return requestedBranch, nil
	}
	if defaultBranch != "" && slices.Contains(branches, defaultBranch) {
		return defaultBranch, nil
	}
	if headBranch != "" && slices.Contains(branches, headBranch) {
		return headBranch, nil
	}
	if slices.Contains(branches, "main") {
		return "main", nil
	}
	if len(branches) > 0 {
		return branches[0], nil
	}
	return "", nil
}

// repoHomeBranches builds a row per branch, with its tip commit (left
// out when the commits cannot be read).
func repoHomeBranches(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, ns, name string, branches []string, selectedBranch string, openByBranch map[string]int, uncoveredByBranch map[string]views.UncoveredCommitSegment) []views.RepoHomeBranch {
	out := make([]views.RepoHomeBranch, 0, len(branches))
	tips, _ := git.Commits(ctx, repo, branches)
	for i, branch := range branches {
		row := views.RepoHomeBranch{
			Name:                 branch,
			URL:                  repoBranchURL(ns, name, branch),
			IsSelected:           branch == selectedBranch,
			OpenReviewCount:      openByBranch[branch],
			UncoveredCommitCount: uncoveredByBranch[branch].CommitCount,
		}
		if i < len(tips) {
			row.LatestCommit = repoHomeCommit(tips[i])
		}
		out = append(out, row)
	}
	return out
}

// repoHomeUncoveredByBranch is each branch's commits-not-yet-in-review
// segment, from the facts' stack lines. stacked marks the branches whose
// manifest lists reviews, which the new-review popover leaves out. A branch
// whose manifest or uncovered commits could not be read fails the page.
// Facts that could not be read at all do not: each branch's stack is read
// instead.
func repoHomeUncoveredByBranch(ctx context.Context, rv repoHomeReviews, branches []string) (map[string]views.UncoveredCommitSegment, map[string]bool, error) {
	if rv.factsErr != nil {
		return repoHomeUncoveredByStack(ctx, rv, branches)
	}
	lines := map[string]gitserver.StackSummary{}
	for _, l := range rv.facts.lines {
		lines[l.Branch] = l
	}
	out := make(map[string]views.UncoveredCommitSegment, len(branches))
	stacked := map[string]bool{}
	for _, branch := range branches {
		l, ok := lines[branch]
		if !ok {
			continue
		}
		if l.UncoveredErr != nil {
			return nil, nil, l.UncoveredErr
		}
		if l.Stacked {
			stacked[branch] = true
		}
		if l.Uncovered != nil {
			out[branch] = uncoveredSegmentView(branch, l.Uncovered)
		}
	}
	return out, stacked, nil
}

// repoHomeUncoveredByStack is repoHomeUncoveredByBranch read one branch's
// stack at a time, for when the repo's facts could not be read.
func repoHomeUncoveredByStack(ctx context.Context, rv repoHomeReviews, branches []string) (map[string]views.UncoveredCommitSegment, map[string]bool, error) {
	out := make(map[string]views.UncoveredCommitSegment, len(branches))
	stacked := map[string]bool{}
	for _, branch := range branches {
		sv, err := rv.reviews.Stack(ctx, rv.repo, branch)
		if err != nil {
			return nil, nil, err
		}
		if sv.Manifest != nil && len(sv.Manifest.Reviews) > 0 {
			stacked[branch] = true
		}
		if sv.Uncovered != nil {
			out[branch] = uncoveredSegmentView(branch, sv.Uncovered)
		}
	}
	return out, stacked, nil
}

// reviewableBranchScanCap bounds how many candidate branches (newest push
// first) the popover counts commits for, so a repo with hundreds of stale
// branches doesn't pay a rev-list per branch on every page view.
const reviewableBranchScanCap = 50

// repoHomeReviewableBranches lists the branches the new-review popover offers:
// every branch but the default one that carries no reviews (none open, no
// manifest rows) and has commits the default branch lacks. These are the rules
// resolveBranchDeltaPair enforces on create, checked here from data the page
// already loaded plus one commit count per candidate. Newest push first.
func repoHomeReviewableBranches(ctx context.Context, git gitserver.Reads, repo gitserver.RepoID, defaultBranch string, branches []string, openByBranch map[string]int, stacked map[string]bool) []views.RepoHomeReviewableBranch {
	if defaultBranch == "" {
		return nil
	}
	type candidate struct {
		name    string
		when    time.Time
		subject string
	}
	var names []string
	for _, branch := range branches {
		if branch == defaultBranch || openByBranch[branch] > 0 || stacked[branch] {
			continue
		}
		names = append(names, branch)
	}
	tips, err := git.Commits(ctx, repo, names)
	if err != nil {
		return nil
	}
	var cands []candidate
	for i, tip := range tips {
		if tip.SHA == "" {
			continue
		}
		cands = append(cands, candidate{name: names[i], when: tip.CommitterTime, subject: tip.Subject})
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].when.After(cands[j].when) })
	if len(cands) > reviewableBranchScanCap {
		cands = cands[:reviewableBranchScanCap]
	}
	ranges := make([]gitserver.CommitRange, 0, len(cands))
	for _, c := range cands {
		ranges = append(ranges, gitserver.CommitRange{Include: c.name, Exclude: defaultBranch})
	}
	counts, err := git.CountCommits(ctx, repo, ranges)
	if err != nil {
		return nil
	}

	var out []views.RepoHomeReviewableBranch
	for i, c := range cands {
		n := counts[i]
		if n <= 0 {
			continue
		}
		title := c.subject
		if title == "" {
			title = c.name + " → " + defaultBranch
		}
		out = append(out, views.RepoHomeReviewableBranch{
			Name:         c.name,
			CommitCount:  n,
			LastPush:     relativeTimeShort(c.when),
			DefaultTitle: title,
		})
	}
	return out
}

// repoHomeCommit is a branch tip's card; zero when the tip is unknown.
func repoHomeCommit(c gitserver.Commit) views.RepoHomeCommit {
	if c.SHA == "" {
		return views.RepoHomeCommit{}
	}
	message := c.Subject
	if message == "" {
		message = "(no commit message)"
	}
	return views.RepoHomeCommit{
		SHA:      c.SHA,
		ShortSHA: c.SHA[:min(len(c.SHA), 7)],
		Message:  message,
		Author:   c.AuthorName,
		Date:     formatRepoCommitDate(c.AuthorTime),
	}
}

// loadReadme renders the README at the root of ct's commit (readmePath),
// linking it at ct's rev. root is the root's listing when the caller has
// it (the tree page); nil lists it here.
func loadReadme(ctx context.Context, ct *codeTree, ns, name string, root []TreeEntry) views.RepoHomeReadme {
	if root == nil {
		tree, err := ct.list(ctx, "", false)
		if err != nil {
			return views.RepoHomeReadme{}
		}
		root = tree.Entries
	}
	path := readmePath(root)
	if path == "" {
		return views.RepoHomeReadme{}
	}
	branch := ct.rev
	body, blobSHA, _, err := ct.readBlob(ctx, path)
	if err != nil {
		return views.RepoHomeReadme{}
	}
	out := views.RepoHomeReadme{
		Path:  path,
		URL:   repoBlobURL(ns, name, branch, path),
		Size:  int64(len(body)),
		Found: true,
	}
	if codesearch.IsBinary(body) {
		out.Binary = true
		return out
	}
	if int64(len(body)) > BlobMaxRenderSize {
		out.TooLarge = true
		return out
	}
	rendered, err := renderReadmeHTML(ctx, ct, ns, name, path, blobSHA, string(body))
	if err != nil {
		return out
	}
	out.HTML = rendered
	return out
}

// readmeRank orders the README names a repo root may carry, matched
// case-insensitively: markdown first, then the plain-text kinds.
var readmeRank = map[string]int{
	"readme.md":       1,
	"readme.markdown": 2,
	"readme":          3,
	"readme.rst":      4,
	"readme.txt":      5,
}

// readmePath picks the README among a root listing's files: the best
// ranked name (readmeRank), and of names that tie (README.md and
// readme.md) the first in the listing's order. "" when there is none.
func readmePath(root []TreeEntry) string {
	best, bestRank := "", 0
	for _, e := range root {
		if e.Kind != TreeEntryKindBlob || e.Mode == "160000" {
			continue
		}
		if r := readmeRank[strings.ToLower(e.Name)]; r > 0 && (bestRank == 0 || r < bestRank) {
			best, bestRank = e.Name, r
		}
	}
	return best
}

func renderReadmeHTML(ctx context.Context, ct *codeTree, ns, name, path, blobSHA, body string) (string, error) {
	if isMarkdownPath(path) {
		return renderRepositoryMarkdownHTML(ctx, ct, ns, name, path, blobSHA, body)
	}
	return "<pre><code>" + html.EscapeString(body) + "</code></pre>", nil
}

// renderRepositoryMarkdownHTML renders the markdown file at path in ct's
// commit, its links pointing at ct.rev, for the viewer's theme. The
// document's first image is sized from its file at the commit, so the
// commit is in the render cache's key alongside the file's blob.
func renderRepositoryMarkdownHTML(ctx context.Context, ct *codeTree, ns, name, path, blobSHA, body string) (string, error) {
	opts := repositoryMarkdownOptions(ns, name, ct.rev, path)
	baseDir := repositoryMarkdownBaseDir(path)
	opts.ImageSize = func(src string) (markdown.ImageSize, bool) {
		return ct.markdownImageSize(ctx, baseDir, src)
	}
	out, err := markdown.RenderRepository(
		"repo-markdown:"+ns+"/"+name+":"+ct.rev+":"+ct.resolvedSHA+":"+path+":"+blobSHA,
		body,
		opts,
	)
	if err != nil {
		return "", err
	}
	return markdown.ThemePictureSources(out, theme.FromContext(ctx)), nil
}

// repositoryMarkdownBaseDir is the folder a markdown file's relative links
// and images resolve against: the file's own, "" at the root.
func repositoryMarkdownBaseDir(filePath string) string {
	baseDir := pathpkg.Dir(strings.Trim(filePath, "/"))
	if baseDir == "." {
		return ""
	}
	return baseDir
}

func repositoryMarkdownOptions(ns, name, branch, filePath string) markdown.RepositoryOptions {
	baseDir := repositoryMarkdownBaseDir(filePath)
	return markdown.RepositoryOptions{
		ResolveLink: func(raw string) string {
			return resolveRepositoryMarkdownURL(ns, name, branch, baseDir, raw, false)
		},
		ResolveImage: func(raw string) string {
			return resolveRepositoryMarkdownURL(ns, name, branch, baseDir, raw, true)
		},
	}
}

func resolveRepositoryMarkdownURL(ns, name, branch, baseDir, raw string, image bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.HasPrefix(raw, "#") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if u.Scheme != "" || u.Host != "" {
		return raw
	}
	targetPath, ok := normalizeRepositoryRelativePath(baseDir, u.Path)
	if !ok {
		return raw
	}
	var target string
	if image {
		target = repoRawImageURL(ns, name, branch, targetPath)
	} else {
		target = repoBlobURL(ns, name, branch, targetPath)
	}
	if u.RawQuery != "" {
		sep := "?"
		if strings.Contains(target, "?") {
			sep = "&"
		}
		target += sep + u.RawQuery
	}
	if u.Fragment != "" {
		target += "#" + url.QueryEscape(u.Fragment)
	}
	return target
}

func normalizeRepositoryRelativePath(baseDir, raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if strings.HasPrefix(raw, "/") {
		raw = strings.TrimLeft(raw, "/")
	} else {
		raw = pathpkg.Join(baseDir, raw)
	}
	clean := pathpkg.Clean(raw)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

func openReviewCountsByBranch(agg *views.OpenReviewsByBranch) map[string]int {
	out := map[string]int{}
	if agg == nil {
		return out
	}
	for _, branch := range agg.Branches {
		out[branch.BranchName] = len(branch.Reviews)
	}
	return out
}

func totalOpenReviews(agg *views.OpenReviewsByBranch) int {
	total := 0
	if agg == nil {
		return total
	}
	for _, branch := range agg.Branches {
		total += len(branch.Reviews)
	}
	return total
}

// repoHomeBranchGroups merges the branch list, the open-review aggregate, the
// per-review approval-policy verdicts, and the uncovered-commit segments into the rows of
// the repo-home Stacks panel. Every branch gets a group; the template renders
// Active ones (open reviews or uncovered commits) as stack rows and folds the
// rest into the panel footer. Ordering is current branch first, then most
// recent push, then open reviews and uncovered commits, then name.
func repoHomeBranchGroups(ns, name, selectedBranch, defaultBranch string, branchRows []views.RepoHomeBranch, agg *views.OpenReviewsByBranch, approvals map[string]reviewpolicy.ApprovalStatus, uncoveredByBranch map[string]views.UncoveredCommitSegment) []views.RepoHomeBranchGroup {
	reviewsByBranch := map[string][]views.RepoHomeReview{}
	lastActivityByBranch := map[string]time.Time{}
	if agg != nil {
		for _, branch := range agg.Branches {
			if len(branch.Reviews) == 0 {
				continue
			}
			reviews := make([]views.RepoHomeReview, 0, len(branch.Reviews))
			for _, review := range branch.Reviews {
				// A review missing from approvals (a failed read, a review
				// newer than the facts) reads as unapproved.
				approval, known := approvals[review.ReviewID]
				reviews = append(reviews, views.RepoHomeReview{
					ReviewID:       review.ReviewID,
					Title:          review.Title,
					BranchName:     review.BranchName,
					URL:            "/" + ns + "/" + name + "/reviews/" + url.PathEscape(review.ReviewID),
					Status:         review.Status,
					LatestPatchset: review.LatestPatchset,
					TipSHA:         review.TipSHA,
					PRNumber:       repoHomeReviewPRNumber(review),
					HasLGTM:        known && approval.Approved(),
					LGTMs:          approval.LGTMs,
					Approval:       approvalNote(approval),
				})
				if ts, err := time.Parse(time.RFC3339, review.UpdatedAt); err == nil && ts.After(lastActivityByBranch[branch.BranchName]) {
					lastActivityByBranch[branch.BranchName] = ts
				}
			}
			reviewsByBranch[branch.BranchName] = reviews
		}
	}

	groups := make([]views.RepoHomeBranchGroup, 0, len(branchRows))
	for _, b := range branchRows {
		reviews := reviewsByBranch[b.Name]
		uncovered := uncoveredByBranch[b.Name]
		lastActivity := ""
		if ts, ok := lastActivityByBranch[b.Name]; ok {
			lastActivity = relativeTimeShort(ts)
		}
		branchURL := repoBranchURL(ns, name, b.Name)
		if views.IsLane(b.Name) {
			branchURL = ""
		}
		groups = append(groups, views.RepoHomeBranchGroup{
			BranchName:      b.Name,
			BranchURL:       branchURL,
			Selected:        b.Name == selectedBranch,
			IsDefault:       b.Name == defaultBranch,
			Active:          len(reviews) > 0 || uncovered.CommitCount > 0,
			OpenReviewCount: len(reviews),
			Reviews:         reviews,
			LastActivity:    lastActivity,
			Uncovered:       uncovered,
		})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		gi, gj := groups[i], groups[j]
		if gi.Selected != gj.Selected {
			return gi.Selected
		}
		ti, tj := lastActivityByBranch[gi.BranchName], lastActivityByBranch[gj.BranchName]
		if !ti.Equal(tj) {
			return ti.After(tj)
		}
		if gi.OpenReviewCount != gj.OpenReviewCount {
			return gi.OpenReviewCount > gj.OpenReviewCount
		}
		if gi.Uncovered.CommitCount != gj.Uncovered.CommitCount {
			return gi.Uncovered.CommitCount > gj.Uncovered.CommitCount
		}
		return gi.BranchName < gj.BranchName
	})
	return groups
}

// repoHomeReviewPRNumber returns the PR number for a PR-synced open review
// (Origin == "github-pr"), or "" for native reviews, for the stack chip's PR
// mark.
func repoHomeReviewPRNumber(review views.OpenReviewRow) string {
	return prNumber(review.Origin, review.OriginRef)
}

// prNumber is the PR number of a review with this origin, or "" for a
// native review.
func prNumber(origin, originRef string) string {
	if origin == githubinbound.OriginGitHubPR {
		return originRef
	}
	return ""
}

func repoTreeURL(ns, name, branch string) string {
	return "/" + ns + "/" + name + "/tree/" + url.PathEscape(branch) + "/"
}

func repoBlobURL(ns, name, branch, path string) string {
	return "/" + ns + "/" + name + "/blob/" + url.PathEscape(branch) + "/" + escapePath(strings.Trim(path, "/"))
}

func repoRawBlobURL(ns, name, branch, path string) string {
	return "/api/v1/repos/" + ns + "/" + name + "/blob/" + url.PathEscape(branch) + "/" + escapePath(strings.Trim(path, "/")) + "?raw=1"
}

func repoRawImageURL(ns, name, branch, path string) string {
	return repoRawBlobURL(ns, name, branch, path) + "&inline_image=1"
}

func repoBranchURL(ns, name, branch string) string {
	return "/" + ns + "/" + name + "?branch=" + url.QueryEscape(branch)
}

func formatRepoCommitDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("Jan 2, 2006")
}

// repoHomeLanes lists rec's contributor lanes for a maintainer's Lanes
// card, the ones with open reviews first, each opening its top open
// review. Best-effort: a read failure shows no card.
func (s *Server) repoHomeLanes(ctx context.Context, rec *registry.Repo, agg *views.OpenReviewsByBranch) []views.RepoHomeLane {
	lanes, err := s.reviews().Lanes(ctx, rec.RepoID())
	if err != nil {
		log.WarnContext(ctx, "repo home lanes", "repo", rec.QualifiedName(), "err", err)
		return nil
	}
	open := map[string][]views.OpenReviewRow{}
	if agg != nil {
		for _, b := range agg.Branches {
			open[b.BranchName] = b.Reviews
		}
	}
	out := make([]views.RepoHomeLane, 0, len(lanes))
	for _, l := range lanes {
		row := views.RepoHomeLane{Key: l.Key, OpenReviews: len(open[l.Key])}
		if n := len(open[l.Key]); n > 0 {
			row.URL = "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + url.PathEscape(open[l.Key][n-1].ReviewID)
		}
		out = append(out, row)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].OpenReviews > 0 && out[j].OpenReviews == 0 })
	return out
}

// stackPageURL is where a stack's branch link goes: the branch page for an
// owner branch, the repo's stacks page searched for a lane, which has no
// branch page. label is the key's StackLabel.
func stackPageURL(ns, name, key, label string) string {
	if views.IsLane(key) {
		return views.RepoStacksURL(ns, name) + "?" + url.Values{"q": {label}}.Encode()
	}
	return "/" + ns + "/" + name + "/branches/" + url.PathEscape(key)
}
