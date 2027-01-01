package server

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/sync/errgroup"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcaches"
	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/searchmatch"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The top bar's global search: repos by name, reviews by title, R-id, or
// their stack's description, and file paths at the rev the page browses (a
// repo's default branch off the code browser), over only what the viewer
// can read. Names, titles, descriptions, and paths match through
// searchmatch: case and separators aside, and a query's words in any order.
//
// Every repo a result can come from passes the same check a repo page makes
// before it renders (gateRepoRead): authz.CanRead on the registry row,
// which carries the repo's grants. Nothing here reads
// a repo's reviews or tree before that check has passed for the viewer.
//
// Where each group looks:
//
//   - Repos: every registered repo whose "ns/name" contains the query
//     (Everywhere), or those in the page repo's namespace (This repo).
//   - Reviews: the page's repo (This repo), or the repos the viewer works in
//     (Everywhere): their own and their orgs' namespaces plus repos that
//     grant them a role by name, the same set the dashboard queue walks
//     (dashboardHomeRepos), plus the page's repo. Strangers' public repos
//     are left out unless the viewer is on one; reading every repo's
//     reviews on each keystroke does not scale. Everywhere on a repo page
//     ranks that repo's reviews first within each match rank.
//   - Files: the page's repo only, in either scope: Everywhere widens
//     reviews and repos, and still lists the page repo's files. A
//     "path:line" query matches the path and links to that line.
//   - Commits (a query that reads as a commit id prefix): the page's repo
//     only, like Files; a page with no repo looks up no commits
//     (nav_search_commits.go). A landed review whose landed commit starts
//     with the query also shows under Reviews, in either scope.
//   - Symbols and Code (All only, queries of navSearchCodeMinRunes or
//     more): the page's repo at the same rev, through the code search
//     engine (nav_search_code.go).
//
// Review ids are allocated per repo, so R12 can exist in several repos; an
// R-id query lists every readable match first. Naming the repo too ("app
// R12", "alice/app R12", "app#R12") looks in the repos of that name only,
// in either scope (navSearchScopedID).

// navSearchGroupMax caps each result group.
const navSearchGroupMax = 5

// navSearchCodeGroupMax caps Files and Symbols beside the Code group.
const navSearchCodeGroupMax = 3

// navSearchExpandedMax caps a group the viewer expanded with its "N more"
// row (Files, Symbols).
const navSearchExpandedMax = 20

// navSearchQueryMax caps the query, in runes.
const navSearchQueryMax = 128

// navSearchPathsMax caps how many paths a repo's file index holds, so one
// huge tree cannot pin unbounded memory; files past it are not searched.
const navSearchPathsMax = 100_000

// navSearchKind narrows the results to one group ("all" shows every group).
type navSearchKind string

const (
	navSearchKindAll     navSearchKind = "all"
	navSearchKindReviews navSearchKind = "reviews"
	navSearchKindRepos   navSearchKind = "repos"
	navSearchKindFiles   navSearchKind = "files"
	navSearchKindCommits navSearchKind = "commits"
)

// navSearchKindSymbols names the Symbols group, which has no chip: it shows
// under All only, and is a value of ?expand=.
const navSearchKindSymbols navSearchKind = "symbols"

// parseNavSearchExpand maps an ?expand= value onto the group it expands:
// files, symbols, or none.
func parseNavSearchExpand(s string) navSearchKind {
	switch k := navSearchKind(s); k {
	case navSearchKindFiles, navSearchKindSymbols:
		return k
	}
	return ""
}

// parseNavSearchKind maps a ?kind= value onto a kind, defaulting to all.
func parseNavSearchKind(s string) navSearchKind {
	switch k := navSearchKind(s); k {
	case navSearchKindReviews, navSearchKindRepos, navSearchKindFiles, navSearchKindCommits:
		return k
	}
	return navSearchKindAll
}

func (k navSearchKind) wants(group navSearchKind) bool {
	return k == navSearchKindAll || k == group
}

// normalizeNavSearchQuery trims the query and caps its length.
func normalizeNavSearchQuery(q string) string {
	q = strings.TrimSpace(q)
	if r := []rune(q); len(r) > navSearchQueryMax {
		q = string(r[:navSearchQueryMax])
	}
	return q
}

// navSearchParams is one search.
type navSearchParams struct {
	Query string
	Kind  navSearchKind
	// Repo is the page's repo, readable by the viewer (authz.CanRead); nil
	// on a page that belongs to no repo.
	Repo *registry.Repo
	// Everywhere widens reviews and repos past the page's repo; files
	// always come from the page's repo. It is always true when Repo is nil.
	Everywhere bool
	// Rev is the branch or revision the page browses, as the page named
	// it (result links keep it), and SHA its commit, resolved in-process.
	// Both are the default branch's when the page names none; SHA is ""
	// when there is no commit to search (an empty repo, a deleted branch).
	Rev string
	SHA string
	// Expand is the group whose "N more" row the viewer picked
	// (navSearchKindFiles or navSearchKindSymbols); it shows up to
	// navSearchExpandedMax rows.
	Expand navSearchKind
}

// groupMax is how many rows group shows: navSearchExpandedMax once the
// viewer expanded it, navSearchCodeGroupMax for Files and Symbols when
// the Code group runs too (so all three fit the panel), else
// navSearchGroupMax.
func (p navSearchParams) groupMax(group navSearchKind) int {
	switch {
	case p.Expand == group:
		return navSearchExpandedMax
	case p.wantsCode() && (group == navSearchKindFiles || group == navSearchKindSymbols):
		return navSearchCodeGroupMax
	}
	return navSearchGroupMax
}

// navSearchResults holds each group's rows, ranked and capped.
type navSearchResults struct {
	Reviews []navSearchReview
	Repos   []navSearchRepo
	Files   []navSearchFile
	// FilesTotal counts every matching path, shown or not.
	FilesTotal int
	Symbols    *codesearch.Symbols
	Code       *codesearch.Result
	Commits    []navSearchCommit
}

type navSearchReview struct {
	Namespace string
	RepoName  string
	ReviewID  string
	Title     string
	Status    string // a store.Status* value
	// Exact marks a review whose id is the query (an R-number jump).
	Exact bool
	// LandedMatch marks a landed review found by its landed commit: the
	// query is a prefix of that commit's id.
	LandedMatch bool
	// Snippet is the stack description around the match, set only when
	// the description (not the id or title) is what matched.
	Snippet string
	rank    int
	// here marks a review from the page's repo, which ranks first within
	// its match rank.
	here bool
	num  int
}

type navSearchRepo struct {
	Rec         registry.Repo
	OpenReviews int
	// Exact marks a repo whose name or "ns/name" is the query; the panel
	// then leads with the Repos group.
	Exact bool
}

type navSearchFile struct {
	Namespace string
	RepoName  string
	// Rev is the branch or revision the result links open.
	Rev  string
	Path string
	// Line is the line the result link opens at, from a "path:line"
	// query; 0 for none.
	Line int
}

// navSearch runs one search for viewer. An empty query finds nothing. A
// nil viewer (a signed-out visitor on the demo repo) searches only the
// page's repo, never Everywhere and never the repos group.
func (s *Server) navSearch(ctx context.Context, viewer *users.User, p navSearchParams) navSearchResults {
	var res navSearchResults
	if p.Query == "" || (viewer == nil && p.Repo == nil) {
		return res
	}
	if p.Repo == nil {
		p.Everywhere = true
	}
	if viewer == nil {
		p.Everywhere = false
	}
	var wg sync.WaitGroup
	if p.Kind.wants(navSearchKindReviews) {
		wg.Go(func() { res.Reviews = s.navSearchReviews(ctx, viewer, p) })
	}
	if p.Kind.wants(navSearchKindRepos) && viewer != nil {
		wg.Go(func() { res.Repos = s.navSearchRepos(ctx, viewer, p) })
	}
	if p.Kind.wants(navSearchKindFiles) && p.Repo != nil && p.SHA != "" {
		wg.Go(func() {
			// "path:line" finds the path and opens it at that line.
			query, line := searchmatch.SplitLine(p.Query)
			res.Files, res.FilesTotal = s.navSearchFiles(ctx, p.Repo, p.Rev, p.SHA, query, p.groupMax(navSearchKindFiles))
			for i := range res.Files {
				res.Files[i].Line = line
			}
		})
	}
	if prefix, ok := navSearchSHAPrefix(p.Query); ok && p.Kind.wants(navSearchKindCommits) && p.Repo != nil {
		wg.Go(func() { res.Commits = s.navSearchCommits(ctx, p.Repo, prefix) })
	}
	if p.wantsCode() {
		wg.Go(func() { res.Symbols = s.navSearchSymbols(ctx, p) })
		wg.Go(func() { res.Code = s.navSearchCode(ctx, p) })
	}
	wg.Wait()
	return res
}

// --- Repos -----------------------------------------------------------------

// navSearchRepos matches the query against "ns/name", ranked by
// navRepoRank. Candidates are ranked on the registry row alone, then checked
// for read access in rank order until the group is full.
func (s *Server) navSearchRepos(ctx context.Context, viewer *users.User, p navSearchParams) []navSearchRepo {
	mq := searchmatch.New(p.Query)
	if mq.Empty() {
		return nil
	}
	type cand struct {
		rec  registry.Repo
		rank int
	}
	var cands []cand
	for _, rec := range s.opts.Repos.List(ctx) {
		if !p.Everywhere && rec.Namespace != p.Repo.Namespace {
			continue
		}
		rank := navRepoRank(mq, rec)
		if rank < 0 {
			continue
		}
		cands = append(cands, cand{rec: rec, rank: rank})
	}
	// Within a rank, repos nearer the viewer come first: the page's
	// namespace, then the viewer's own and their orgs', so "app" picks
	// alice/app over a stranger's app.
	near := func(ns string) int {
		switch {
		case p.Repo != nil && ns == p.Repo.Namespace:
			return 0
		case ns == viewer.Handle || viewer.OrgMemberships[ns] != "":
			return 1
		}
		return 2
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if an, bn := near(a.rec.Namespace), near(b.rec.Namespace); an != bn {
			return an < bn
		}
		return a.rec.QualifiedName() < b.rec.QualifiedName()
	})
	recs := make([]registry.Repo, len(cands))
	for i := range cands {
		recs[i] = cands[i].rec
	}
	shown := firstReadable(viewer, recs, navSearchGroupMax)
	facts := s.loadRepoFactsAll(ctx, shown)
	out := make([]navSearchRepo, 0, len(shown))
	for _, rec := range shown {
		open := 0
		if f := facts[rec.QualifiedName()]; f != nil {
			for _, st := range f.Stacks {
				open += len(st.Reviews)
			}
		}
		out = append(out, navSearchRepo{
			Rec:         rec,
			OpenReviews: open,
			Exact:       navRepoRank(mq, rec) <= navRepoRankName,
		})
	}
	return out
}

// navRepoRankName is the rank of a repo whose name is the query; it and
// the "ns/name" rank under it are exact matches.
const navRepoRankName = 1

// navRepoRank ranks how rec's "ns/name" matches mq, best first, or -1 for
// no match: "ns/name" itself, the name itself, a name prefix, the name
// containing the query, the namespace containing it, and last every word
// somewhere in "ns/name".
func navRepoRank(mq searchmatch.Query, rec registry.Repo) int {
	full, name := searchmatch.Fold(rec.QualifiedName()), searchmatch.Fold(rec.Name)
	switch {
	case mq.Equal(full):
		return 0
	case mq.Equal(name):
		return navRepoRankName
	case mq.HasPrefix(name):
		return 2
	case mq.Match(name, false) == searchmatch.Phrase:
		return 3
	case mq.Match(full, false) == searchmatch.Phrase:
		return 4
	case mq.Match(full, false) == searchmatch.Words:
		return 5
	}
	return -1
}

// firstReadable returns, in order, the first limit repos of recs that
// viewer can read (authz.CanRead).
func firstReadable(viewer *users.User, recs []registry.Repo, limit int) []registry.Repo {
	var out []registry.Repo
	for i := range recs {
		if len(out) == limit {
			break
		}
		if authz.CanRead(viewer, &recs[i]) {
			out = append(out, recs[i])
		}
	}
	return out
}

// --- Reviews ---------------------------------------------------------------

// navSearchReviewRepos is the set of repos an Everywhere review search
// reads: every repo the viewer works in, as dashboardHomeRepos defines it
// (a grant is what finds a repo in someone else's namespace), plus page, the page's repo, when
// that set lacks it (page has already passed the viewer's read check), so
// Everywhere never finds less than This repo.
func (s *Server) navSearchReviewRepos(ctx context.Context, viewer *users.User, page *registry.Repo) []registry.Repo {
	out := s.navSearchWorkingRepos(ctx, viewer)
	if page != nil && !slices.ContainsFunc(out, func(rec registry.Repo) bool {
		return rec.QualifiedName() == page.QualifiedName()
	}) {
		out = append(out, *page)
	}
	return out
}

// navSearchWorkingRepos is every repo viewer works in (dashboardWorkRepos).
func (s *Server) navSearchWorkingRepos(ctx context.Context, viewer *users.User) []registry.Repo {
	all := s.sortedHydratedRepos(ctx)
	return dashboardWorkRepos(all, viewer, s.dashboardNamespaces(ctx, viewer), s.contributedRepos(ctx, all, viewer))
}

// navSearchReviews matches reviews by id, landed commit, title, and stack
// description. Ranking: the exact id first, then ids that start with the
// query's digits, then landed reviews whose landed commit id starts with
// the query, then titles holding the query, then titles holding its words,
// then description matches; within a rank
// the page's repo comes first, then open reviews, then the newest.
func (s *Server) navSearchReviews(ctx context.Context, viewer *users.User, p navSearchParams) []navSearchReview {
	var recs []registry.Repo
	jump, _ := reviewid.ParseID(p.Query)
	if repo, id, ok := navSearchScopedID(p.Query); ok && viewer != nil {
		recs, jump = s.navSearchNamedRepos(ctx, viewer, repo), id
	} else if p.Everywhere {
		recs = s.navSearchReviewRepos(ctx, viewer, p.Repo)
	} else {
		recs = []registry.Repo{*p.Repo}
	}
	mq := searchmatch.New(p.Query)
	shaPrefix, isSHA := navSearchSHAPrefix(p.Query)
	var mu sync.Mutex
	var out []navSearchReview
	versions := s.navReviewIndexVersions(ctx, recs)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(dashboardRepoParallelism)
	for i := range recs {
		rec := recs[i]
		here := p.Repo != nil && rec.QualifiedName() == p.Repo.QualifiedName()
		version := versionAt(versions, i)
		g.Go(func() error {
			idx, err := s.loadNavReviewIndex(gctx, rec.RepoID(), version)
			if errors.Is(err, gitserver.ErrRepoNotFound) {
				return nil
			}
			if err != nil {
				log.WarnContext(gctx, "nav search review index", "repo", rec.QualifiedName(), "err", err)
				return nil
			}
			var hits []navSearchReview
			for _, e := range idx {
				rank := -1
				switch {
				case jump != "" && e.ReviewID == jump:
					rank = 0
				case jump != "" && strings.HasPrefix(e.ReviewID, jump):
					rank = 1
				case isSHA && e.Status == store.StatusLanded && strings.HasPrefix(e.LandedSHA, shaPrefix):
					rank = navReviewRankLanded
				case mq.Match(e.titleFold, false) == searchmatch.Phrase:
					rank = 3
				case mq.Match(e.titleFold, false) == searchmatch.Words:
					rank = 4
				case mq.Match(e.descFold, false) != searchmatch.None:
					rank = navReviewRankDesc
				}
				if rank < 0 {
					continue
				}
				hit := navSearchReview{
					Namespace:   rec.Namespace,
					RepoName:    rec.Name,
					ReviewID:    e.ReviewID,
					Title:       e.Title,
					Status:      e.Status,
					Exact:       rank == 0,
					LandedMatch: rank == navReviewRankLanded,
					rank:        rank,
					here:        here,
					num:         e.num,
				}
				if rank == navReviewRankDesc {
					hit.Snippet = navSearchSnippet(e.Description, e.descFold, mq)
				}
				hits = append(hits, hit)
			}
			mu.Lock()
			out = append(out, hits...)
			mu.Unlock()
			return nil
		})
	}
	_ = g.Wait()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.here != b.here {
			return a.here
		}
		if ao, bo := a.Status == store.StatusOpen, b.Status == store.StatusOpen; ao != bo {
			return ao
		}
		if a.num != b.num {
			return a.num > b.num
		}
		return a.Namespace+"/"+a.RepoName < b.Namespace+"/"+b.RepoName
	})
	return out[:min(len(out), navSearchGroupMax)]
}

// navSearchScopedIDRepos caps how many same-named repos a scoped review id
// looks in.
const navSearchScopedIDRepos = 20

// navSearchScopedID splits a query that names a repo and a review id, as
// "repo R12", "ns/repo R12", or "repo#R12", into the repo and the id.
func navSearchScopedID(q string) (repo, id string, ok bool) {
	i := strings.LastIndexAny(q, " #")
	if i <= 0 {
		return "", "", false
	}
	repo = strings.TrimSpace(q[:i])
	id, err := reviewid.ParseID(q[i+1:])
	if err != nil || repo == "" || strings.ContainsAny(repo, " #") {
		return "", "", false
	}
	return repo, id, true
}

// navSearchNamedRepos is the readable repos whose name or "ns/name" is
// name, ignoring case, in name order.
func (s *Server) navSearchNamedRepos(ctx context.Context, viewer *users.User, name string) []registry.Repo {
	var cands []registry.Repo
	for _, rec := range s.opts.Repos.List(ctx) {
		if strings.EqualFold(rec.Name, name) || strings.EqualFold(rec.QualifiedName(), name) {
			cands = append(cands, rec)
		}
	}
	sort.Slice(cands, func(i, j int) bool { return cands[i].QualifiedName() < cands[j].QualifiedName() })
	return firstReadable(viewer, cands, navSearchScopedIDRepos)
}

// The review match ranks the landed commit and description matches take.
const (
	navReviewRankLanded = 2
	navReviewRankDesc   = 5
)

// navReviewEntry is the slice of a review the search needs.
type navReviewEntry struct {
	ReviewID string
	Title    string
	Status   string
	// LandedSHA is the commit a landed review landed as (lowercase hex);
	// empty otherwise.
	LandedSHA string
	// LandedBy is the ULID of the user who landed it; empty for reviews
	// landed before landers were recorded.
	LandedBy string
	// Branch and Author are the review's branch and author ULID; LandedAt
	// is when it landed (zero unless landed). The dashboard's Landed
	// filter groups recent landings by them.
	Branch   string
	Author   string
	LandedAt time.Time
	// PRNumber is the GitHub PR a PR-synced review mirrors; empty for a
	// native review.
	PRNumber string
	// Description is the review's stack description (the branch's, shared
	// by every review on it) with its whitespace collapsed to single spaces.
	Description string
	// Summary is that description's opening paragraph on one line, and
	// BaseBranch the branch the review lands into: what a landed stack's
	// card shows.
	Summary    string
	BaseBranch string
	// titleFold and descFold are Title and Description through
	// searchmatch.Fold.
	titleFold string
	descFold  string
	num       int
}

// navReviewIndexCache holds each repo's review entries keyed by repo id and
// the git side's fingerprint of its review meta refs and stack description
// refs, so an unchanged repo costs one for-each-ref per search and a changed
// one is simply re-read.
var navReviewIndexCache = newFingerprintCache[[]navReviewEntry](2048)

// loadNavReviewIndex returns every review in repo (any status). version
// is the repo's index fingerprint when the caller read it already
// (navReviewIndexVersions); a cached index at that fingerprint is returned
// without asking the git side.
func (s *Server) loadNavReviewIndex(ctx context.Context, repo gitserver.RepoID, version string) ([]navReviewEntry, error) {
	held, cached, ok := navReviewIndexCache.held(repoKey(repo))
	if ok && version != "" && held == version {
		return cached, nil
	}
	ri, err := s.reviews().ReviewIndex(ctx, repo, held, version)
	if err != nil {
		return nil, err
	}
	if ri.Unchanged {
		return cached, nil
	}
	idx := make([]navReviewEntry, 0, len(ri.Reviews))
	for i := range ri.Reviews {
		rv := &ri.Reviews[i].Review
		title := strings.TrimSpace(rv.Title)
		if title == "" {
			title = rv.BranchName
		}
		num, _ := strconv.Atoi(strings.TrimPrefix(rv.ReviewID, "R"))
		desc, summary := "", ""
		if d, ok := ri.Descriptions[rv.BranchName]; ok {
			desc = strings.Join(strings.Fields(d), " ")
			summary = stackSnippet(d)
		}
		landedAt, _ := time.Parse(time.RFC3339, rv.LandedAt)
		idx = append(idx, navReviewEntry{
			ReviewID:    rv.ReviewID,
			Title:       title,
			Status:      rv.Status,
			LandedSHA:   strings.ToLower(rv.LandedCommitSHA),
			LandedBy:    rv.LandedByULID,
			Branch:      rv.BranchName,
			Author:      rv.AuthorULID,
			LandedAt:    landedAt,
			PRNumber:    prNumber(rv.Origin, rv.OriginRef),
			Description: desc,
			Summary:     summary,
			BaseBranch:  rv.BaseBranch,
			titleFold:   searchmatch.Fold(title),
			descFold:    searchmatch.Fold(desc),
			num:         num,
		})
	}
	navReviewIndexCache.put(repoKey(repo), ri.Fingerprint, idx)
	return idx, nil
}

// navReviewIndexVersions reads the review index fingerprint of each of
// recs in one call, so a page over many repos asks for the index of only
// the ones that changed. Nil when the read fails; each repo then asks.
func (s *Server) navReviewIndexVersions(ctx context.Context, recs []registry.Repo) []string {
	repos := make([]gitserver.RepoID, len(recs))
	for i := range recs {
		repos[i] = recs[i].RepoID()
	}
	versions, err := s.reviews().ReviewIndexVersions(ctx, repos)
	if err != nil || len(versions) != len(recs) {
		return nil
	}
	return versions
}

// versionAt is versions[i], "" when versions is nil.
func versionAt(versions []string, i int) string {
	if versions == nil {
		return ""
	}
	return versions[i]
}

// navSnippetBefore and navSnippetAfter bound a description snippet: this
// many bytes of context either side of the match.
const (
	navSnippetBefore = 40
	navSnippetAfter  = 80
)

// navSearchSnippet cuts the part of desc around mq's first match (folded is
// desc through searchmatch.Fold), cutting between words, and marks trimmed
// ends with an ellipsis. When folding changed desc's byte length (some
// non-ASCII letters), offsets in folded do not map onto desc, so it falls
// back to the description's opening.
func navSearchSnippet(desc, folded string, mq searchmatch.Query) string {
	at, n := mq.Find(folded)
	if at < 0 || len(folded) != len(desc) {
		at, n = 0, 0
	}
	start := max(0, at-navSnippetBefore)
	for start > 0 && !utf8.RuneStart(desc[start]) {
		start--
	}
	end := min(len(desc), at+n+navSnippetAfter)
	for end < len(desc) && !utf8.RuneStart(desc[end]) {
		end++
	}
	// Cut between words, not through one.
	if start > 0 {
		if i := strings.IndexByte(desc[start:at], ' '); i >= 0 {
			start += i + 1
		}
	}
	if end < len(desc) {
		if i := strings.LastIndexByte(desc[at+n:end], ' '); i >= 0 {
			end = at + n + i
		}
	}
	out := strings.TrimSpace(desc[start:end])
	if start > 0 {
		out = "…" + out
	}
	if end < len(desc) {
		out += "…"
	}
	return out
}

// --- Files -----------------------------------------------------------------

// navPathIndex is a repo's file list at one commit.
type navPathIndex struct {
	paths []string
	// folded holds each path through searchmatch.Fold.
	folded []string
}

// navPathIndexCache holds file lists keyed by the searched commit.
// Few entries: a file list is the biggest thing the search keeps, and only
// repos someone is searching right now need one.
var navPathIndexCache = newFingerprintCache[*navPathIndex](32)

// navSearchFiles matches the query against the paths at commit sha of
// rec, which the page browses as rev: the best limit of them, and how many
// matched in all. Paths rank by navFileTier, fuzzy matches by their
// score, then shorter paths first.
func (s *Server) navSearchFiles(ctx context.Context, rec *registry.Repo, rev, sha, query string, limit int) (rows []navSearchFile, total int) {
	if err := gsrepo.Validate(rec.Namespace, rec.Name); err != nil {
		return nil, 0
	}
	idx, err := s.loadNavPathIndex(ctx, rec.RepoID(), sha)
	if err != nil {
		log.WarnContext(ctx, "nav search path index", "repo", rec.QualifiedName(), "err", err)
		return nil, 0
	}
	mq := searchmatch.New(query)
	if mq.Empty() {
		return nil, 0
	}
	type hit struct {
		i    int
		tier int
		// fuzzy is the fuzzy tier's FuzzyScore, which orders that tier.
		fuzzy int
	}
	better := func(a, b hit) bool {
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.fuzzy != b.fuzzy {
			return a.fuzzy > b.fuzzy
		}
		if la, lb := len(idx.paths[a.i]), len(idx.paths[b.i]); la != lb {
			return la < lb
		}
		return idx.paths[a.i] < idx.paths[b.i]
	}
	// Keep the best limit hits in order as the scan goes.
	var top []hit
	for i, f := range idx.folded {
		tier := navFileTier(mq, idx.paths[i], f)
		if tier < 0 {
			continue
		}
		total++
		h := hit{i: i, tier: tier}
		if tier == navFileTierFuzzy {
			h.fuzzy = mq.FuzzyScore(idx.paths[i], f)
		}
		if len(top) == limit && !better(h, top[len(top)-1]) {
			continue
		}
		at := sort.Search(len(top), func(k int) bool { return better(h, top[k]) })
		if len(top) < limit {
			top = append(top, hit{})
		}
		copy(top[at+1:], top[at:])
		top[at] = h
	}
	out := make([]navSearchFile, 0, len(top))
	for _, h := range top {
		out = append(out, navSearchFile{Namespace: rec.Namespace, RepoName: rec.Name, Rev: rev, Path: idx.paths[h.i]})
	}
	return out, total
}

// navFileTierFuzzy is the tier of a path that holds the query's letters
// in order and nothing more, the way an editor's file finder matches
// ("nsh" for nav_search_handler.go).
const navFileTierFuzzy = 3

// navFileTier ranks how path (folded through searchmatch.Fold) matches mq,
// best first, or -1 for no match: the file name holding the query, the
// path holding it, the path holding each of its words, and the path
// holding its letters in order (navFileTierFuzzy).
func navFileTier(mq searchmatch.Query, path, folded string) int {
	switch mq.Match(folded, true) {
	case searchmatch.Phrase:
		base := path[strings.LastIndexByte(path, '/')+1:]
		if len(path) == len(folded) {
			base = folded[len(path)-len(base):]
		} else {
			base = searchmatch.Fold(base)
		}
		if mq.Match(base, false) == searchmatch.Phrase {
			return 0
		}
		return 1
	case searchmatch.Words:
		return 2
	case searchmatch.Fuzzy:
		return navFileTierFuzzy
	}
	return -1
}

// loadNavPathIndex returns the file list at commit sha (a full id). The
// paths come from the code search engine's tree listing (Search.Paths), so
// the server parses ls-tree in one place.
func (s *Server) loadNavPathIndex(ctx context.Context, repo gitserver.RepoID, sha string) (*navPathIndex, error) {
	if idx, ok := navPathIndexCache.get(repoKey(repo), sha); ok {
		return idx, nil
	}
	paths, err := s.search().Paths(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	n := min(len(paths), navSearchPathsMax)
	idx := &navPathIndex{paths: make([]string, n), folded: make([]string, n)}
	for i, p := range paths[:n] {
		idx.paths[i] = p
		idx.folded[i] = searchmatch.Fold(p)
	}
	navPathIndexCache.put(repoKey(repo), sha, idx)
	return idx, nil
}

// --- Cache -----------------------------------------------------------------

// fingerprintCache maps a repo (its id) to a value computed
// from the repo's state at one fingerprint (a ref hash or a tip SHA). A
// lookup with a different fingerprint misses; the oldest-inserted repo is
// evicted first.
type fingerprintCache[V any] struct {
	mu      sync.Mutex
	limit   int
	entries map[string]fingerprintEntry[V]
	order   []string
}

type fingerprintEntry[V any] struct {
	fingerprint string
	value       V
}

func newFingerprintCache[V any](limit int) *fingerprintCache[V] {
	c := &fingerprintCache[V]{limit: limit, entries: map[string]fingerprintEntry[V]{}}
	gitcaches.Register(c.clear)
	return c
}

func (c *fingerprintCache[V]) clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.entries)
	c.order = nil
}

func (c *fingerprintCache[V]) get(bare, fingerprint string) (V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[bare]
	if !ok || e.fingerprint != fingerprint {
		var zero V
		return zero, false
	}
	return e.value, true
}

// held is the fingerprint and value cached for key, whatever the
// fingerprint, for a caller that asks the git side whether it still holds.
func (c *fingerprintCache[V]) held(key string) (string, V, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	return e.fingerprint, e.value, ok
}

func (c *fingerprintCache[V]) put(bare, fingerprint string, v V) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.entries[bare]; !ok {
		c.order = append(c.order, bare)
	}
	c.entries[bare] = fingerprintEntry[V]{fingerprint: fingerprint, value: v}
	for len(c.entries) > c.limit && len(c.order) > 0 {
		victim := c.order[0]
		c.order = c.order[1:]
		delete(c.entries, victim)
	}
}
