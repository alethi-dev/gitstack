package server

import (
	"context"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

// History page data: the landed reviews of a branch grouped into land
// actions and days, rendered in the viewer's time zone.

// legacyLandWindow is how close two landed_at stamps on one branch must be
// for reviews landed before land ids were recorded to count as one land.
// A real land stamps every review it lands with the same second, so the
// window only absorbs clock rounding.
const legacyLandWindow = 5 * time.Second

// historyReviewsPageSize is how many reviews one page of the Reviews tab
// shows before "Load more". A land group is never split across pages.
const historyReviewsPageSize = 60

// historyCollapseAt is the size above which a landed-together group shows
// only its first historyCollapseKeep rows behind a "Show N more" control.
const (
	historyCollapseAt   = 5
	historyCollapseKeep = 4
)

// historyClock is the "now" and the zone a History page renders in. The
// server always renders UTC; history.js localizes times and day groups in
// the browser, so the zone is fixed here (tests may pin another).
type historyClock struct {
	Now time.Time
	Loc *time.Location
}

func newHistoryClock(now time.Time) historyClock {
	return historyClock{Now: now, Loc: time.UTC}
}

// historyBuckets counts times per 15-minute UTC bucket, encoded as
// "bucket:count" pairs in base 36 (bucket = unix seconds / 900), so the
// browser can count any local day without the full list: every zone's
// midnight falls on a 15-minute boundary.
func historyBuckets(times []time.Time) string {
	counts := map[int64]int{}
	for _, t := range times {
		if !t.IsZero() {
			counts[t.Unix()/900]++
		}
	}
	keys := make([]int64, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(k, 36))
		b.WriteByte(':')
		b.WriteString(strconv.FormatInt(int64(counts[k]), 36))
	}
	return b.String()
}

// landedEntry is one landed review with its parsed land time and the key of
// the land action it belongs to.
type landedEntry struct {
	Rev *store.Review
	At  time.Time
	Key string
}

// historyLanded returns the reviews landed onto branch, newest first, each
// tagged with its land-group key. Reviews sharing a land id share a key; a
// review landed before land ids existed joins the previous review when both
// landed from the same stack branch within legacyLandWindow. The
// records are read without their patchsets, which no history view shows
// and which cost most of a long history's read.
func historyLanded(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, branch string) ([]landedEntry, error) {
	ns, name := repo.Namespace, repo.Name
	return listLanded(ctx, reviews, repo, store.Filter{
		Repo: ns + "/" + name, Status: store.StatusLanded, BaseBranch: branch, NoPatchsets: true,
	})
}

// listLanded reads the landed reviews f keeps as historyLanded returns
// them: newest first, grouped into lands. Only reviews whose base branch
// is f.BaseBranch are kept: SQL filters a named one, and "" keeps the
// records that name none, as the filter cannot.
func listLanded(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID, f store.Filter) ([]landedEntry, error) {
	recs, err := reviews.ListReviews(ctx, repo, f)
	if err != nil {
		return nil, err
	}
	revs := reviewsOf(recs)
	out := make([]landedEntry, 0, len(revs))
	for _, r := range revs {
		if r.BaseBranch != f.BaseBranch {
			continue
		}
		at, _ := time.Parse(time.RFC3339, r.LandedAt)
		out = append(out, landedEntry{Rev: r, At: at})
	}
	sortLanded(out)
	groupLanded(out)
	return out, nil
}

// sortLanded orders entries newest land first, keeping one land's reviews
// adjacent (same time, same land id or stack branch) with the top of the
// stack first.
func sortLanded(es []landedEntry) {
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i], es[j]
		if !a.At.Equal(b.At) {
			return a.At.After(b.At)
		}
		if a.Rev.LandID != b.Rev.LandID {
			return a.Rev.LandID > b.Rev.LandID
		}
		if a.Rev.BranchName != b.Rev.BranchName {
			return a.Rev.BranchName < b.Rev.BranchName
		}
		if a.Rev.PositionInStack != b.Rev.PositionInStack {
			return a.Rev.PositionInStack > b.Rev.PositionInStack
		}
		return reviewNum(a.Rev.ReviewID) > reviewNum(b.Rev.ReviewID)
	})
}

// groupLanded assigns each entry's land-group key (see historyLanded), then
// reorders so every group's entries are adjacent: legacy reviews of one land
// can interleave with another stack's land from the same few seconds.
func groupLanded(es []landedEntry) {
	type cluster struct {
		key    string
		lastAt time.Time
	}
	open := map[string]cluster{} // stack branch -> its newest legacy cluster
	anchor := map[string]time.Time{}
	for i := range es {
		r := es[i].Rev
		switch {
		case r.LandID != "":
			es[i].Key = "land:" + r.LandID
		default:
			c, ok := open[r.BranchName]
			if ok && c.lastAt.Sub(es[i].At) <= legacyLandWindow {
				es[i].Key = c.key
			} else {
				es[i].Key = "legacy:" + r.ReviewID
			}
			open[r.BranchName] = cluster{key: es[i].Key, lastAt: es[i].At}
		}
		if _, ok := anchor[es[i].Key]; !ok {
			anchor[es[i].Key] = es[i].At // entries arrive newest first
		}
	}
	sort.SliceStable(es, func(i, j int) bool {
		ai, aj := anchor[es[i].Key], anchor[es[j].Key]
		if !ai.Equal(aj) {
			return ai.After(aj)
		}
		return es[i].Key > es[j].Key // land ids are ULIDs: newer first
	})
}

func reviewNum(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "R"))
	return n
}

// landedGroup is one land action's entries, newest (top of stack) first.
type landedGroup struct {
	Key     string
	Entries []landedEntry
}

func (g landedGroup) At() time.Time { return g.Entries[0].At }

// collectGroups folds consecutive same-key entries into groups.
func collectGroups(es []landedEntry) []landedGroup {
	var out []landedGroup
	for _, e := range es {
		if n := len(out); n > 0 && out[n-1].Key == e.Key {
			out[n-1].Entries = append(out[n-1].Entries, e)
			continue
		}
		out = append(out, landedGroup{Key: e.Key, Entries: []landedEntry{e}})
	}
	return out
}

// historyPeople resolves user ULIDs to person cells, caching per request.
type historyPeople struct {
	users users.Store
	cache map[string]views.HistoryPerson
	// prAvatar is the avatar GitHub reported for the author of the pull
	// request a review mirrors ("" when unknown); nil skips the lookup.
	prAvatar func(repo, reviewID string) string
	// accounts is every user, read once for matching GitHub logins.
	accounts       []users.User
	accountsLoaded bool
}

func newHistoryPeople(us users.Store) *historyPeople {
	return &historyPeople{users: us, cache: map[string]views.HistoryPerson{}}
}

// historyPeople is newHistoryPeople with the pull request lookup Author
// uses for the avatars of reviews mirrored from GitHub PRs.
func (s *Server) historyPeople(ctx context.Context) *historyPeople {
	p := newHistoryPeople(s.opts.Users)
	if s.opts.Issues == nil {
		return p
	}
	p.prAvatar = func(repo, reviewID string) string {
		ns, name, _ := strings.Cut(repo, "/")
		pr, found, err := s.opts.Issues.GetPullRequestByReviewID(ctx, ns, name, reviewID)
		if err != nil {
			log.WarnContext(ctx, "ui history pr author", "repo", repo, "review", reviewID, "err", err)
			return ""
		}
		if !found {
			return ""
		}
		return pr.AuthorAvatarURL
	}
	return p
}

// Person resolves a ULID; "" and unknown users yield the "-" cell.
func (p *historyPeople) Person(ctx context.Context, ulid string) views.HistoryPerson {
	if ulid == "" {
		return views.HistoryPerson{}
	}
	if got, ok := p.cache[ulid]; ok {
		return got
	}
	var out views.HistoryPerson
	switch {
	case ulid == refs.AutomergeULID:
		out = views.HistoryPerson{Handle: "automerge", Automerge: true}
	case ulid == refs.SystemULID:
		out = views.HistoryPerson{Handle: "gitstack"}
	case ulid == refs.AutorevertULID:
		out = views.HistoryPerson{Handle: refs.AutorevertHandle}
	case p.users != nil:
		if u, ok := p.users.ByULID(ctx, ulid); ok && u != nil {
			out = views.HistoryPerson{Handle: u.Handle, AvatarURL: u.GitHubAvatarURL}
		}
	}
	p.cache[ulid] = out
	return out
}

// Author is who wrote r. A review mirrored from a GitHub pull request is
// authored by the server's bot, so it credits the PR's author instead: the
// account linked to the PR author's GitHub id (their login only for a PR
// recorded without an id; stricter than policy.IsPRAuthor, which also
// matches the login because there a wider match only leaves more accounts
// out), else the login itself with the avatar GitHub sent with the PR (a
// bot's avatar cannot be found from its login). A login alone could credit
// another account: GitHub hands a login to someone else after a rename or a
// deletion.
func (p *historyPeople) Author(ctx context.Context, r *store.Review) views.HistoryPerson {
	if r == nil {
		return views.HistoryPerson{}
	}
	if r.OriginAuthor == "" && r.OriginAuthorID == 0 {
		return p.Person(ctx, r.AuthorULID)
	}
	// ULIDs never contain ':', so GitHub ids and logins share the cache
	// safely.
	key := "github:" + strings.ToLower(r.OriginAuthor)
	if r.OriginAuthorID != 0 {
		key = "github-id:" + strconv.FormatInt(r.OriginAuthorID, 10)
	}
	if got, ok := p.cache[key]; ok {
		return got
	}
	out := views.HistoryPerson{Handle: r.OriginAuthor}
	if u := p.prAuthorAccount(ctx, r); u != nil {
		out = views.HistoryPerson{Handle: u.Handle, AvatarURL: u.GitHubAvatarURL}
	} else if p.prAvatar != nil {
		out.AvatarURL = p.prAvatar(r.Repo, r.ReviewID)
	}
	p.cache[key] = out
	return out
}

// prAuthorAccount is the account linked to r's PR author: by GitHub id
// when r has one, else by login. A failed read counts as no match.
func (p *historyPeople) prAuthorAccount(ctx context.Context, r *store.Review) *users.User {
	if r.OriginAuthorID == 0 {
		return p.accountForLogin(ctx, r.OriginAuthor)
	}
	if p.users == nil {
		return nil
	}
	u, ok, err := p.users.ByGitHubID(ctx, r.OriginAuthorID)
	if err != nil || !ok {
		return nil
	}
	return u
}

// accountForLogin is the one account whose GitHub login is login, or nil.
// A failed read counts as no match: the cell falls back to the login.
func (p *historyPeople) accountForLogin(ctx context.Context, login string) *users.User {
	if p.users == nil {
		return nil
	}
	if !p.accountsLoaded {
		p.accounts, _ = p.users.All(ctx)
		p.accountsLoaded = true
	}
	return users.UniqueByGitHubLogin(p.accounts, login)
}

// historyDayKey is the calendar day t falls on in loc.
func historyDayKey(t time.Time, loc *time.Location) string {
	return t.In(loc).Format("2006-01-02")
}

// historyDayLabels names a day for its header: "Today" / "Yesterday" with
// the full date beside it, else the short date with the weekday.
func historyDayLabels(t time.Time, c historyClock) (label, date string) {
	lt := t.In(c.Loc)
	today := c.Now.In(c.Loc)
	switch historyDayKey(lt, c.Loc) {
	case historyDayKey(today, c.Loc):
		return "Today", lt.Format("Monday, Jan 2")
	case historyDayKey(today.AddDate(0, 0, -1), c.Loc):
		return "Yesterday", lt.Format("Monday, Jan 2")
	}
	if lt.Year() == today.Year() {
		return lt.Format("Jan 2"), lt.Format("Monday")
	}
	return lt.Format("Jan 2, 2006"), lt.Format("Monday")
}

func historyTime(t time.Time, loc *time.Location) (short, full, at string) {
	if t.IsZero() {
		return "", "", ""
	}
	lt := t.In(loc)
	return lt.Format("15:04"), lt.Format("Mon, Jan 2 2006 15:04 MST"), t.UTC().Format(time.RFC3339)
}

// historyShortSHA is the 8-digit SHA the History rows show.
func historyShortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}

// historyURL builds a History URL for tab with the given query (empty
// values dropped, keys sorted, so equal views get equal URLs).
func historyURL(ns, name, tab string, q url.Values) string {
	u := "/" + ns + "/" + name + "/history"
	if tab == views.HistoryTabCommits {
		u += "/commits"
	}
	clean := url.Values{}
	for k, vs := range q {
		for _, v := range vs {
			if v != "" {
				clean.Add(k, v)
			}
		}
	}
	if enc := clean.Encode(); enc != "" {
		u += "?" + enc
	}
	return u
}

// historyBranchQuery is the query that selects branch: none for the default.
func historyBranchQuery(branch, defaultBranch string) url.Values {
	q := url.Values{}
	if branch != defaultBranch {
		q.Set("branch", branch)
	}
	return q
}

// historyBranchOptions lists the branch picker: the default branch, every
// branch reviews have landed onto, and the current one.
func historyBranchOptions(ns, name, tab, current, defaultBranch string, landedOnto []string) []views.HistoryBranchOption {
	seen := map[string]bool{}
	var names []string
	add := func(b string) {
		if b != "" && !seen[b] {
			seen[b] = true
			names = append(names, b)
		}
	}
	add(defaultBranch)
	sorted := append([]string(nil), landedOnto...)
	sort.Strings(sorted)
	for _, b := range sorted {
		add(b)
	}
	add(current)
	out := make([]views.HistoryBranchOption, 0, len(names))
	for _, b := range names {
		out = append(out, views.HistoryBranchOption{
			Name:     b,
			URL:      historyURL(ns, name, tab, historyBranchQuery(b, defaultBranch)),
			Selected: b == current,
		})
	}
	return out
}

// landedOntoBranches is every base branch a review has landed onto.
func landedOntoBranches(ctx context.Context, reviews gitserver.ReviewReads, repo gitserver.RepoID) ([]string, error) {
	ns, name := repo.Namespace, repo.Name
	recs, err := reviews.ListReviews(ctx, repo, store.Filter{Repo: ns + "/" + name, Status: store.StatusLanded, NoPatchsets: true})
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range reviewsOf(recs) {
		if r.BaseBranch != "" && !seen[r.BaseBranch] {
			seen[r.BaseBranch] = true
			out = append(out, r.BaseBranch)
		}
	}
	return out, nil
}

// countBranchCommits is the number of commits reachable from rev (0 for an
// unknown or unborn branch, or a failed count).
func countBranchCommits(ctx context.Context, hist gitserver.History, repo gitserver.RepoID, rev string) int {
	n, err := hist.CountReachable(ctx, repo, rev)
	if err != nil {
		return 0
	}
	return n
}

// historyReviewsQuery is what the Reviews tab lists: which page, and whether
// long groups collapse.
type historyReviewsQuery struct {
	Offset   int // land groups already shown
	Collapse bool
	// Filter keeps an entry (nil keeps all).
	Filter func(landedEntry) bool
	// PageQuery is the view's query, carried into the load-more URL.
	PageQuery url.Values
}

// buildHistoryReviews lays out one page of land groups as days.
func buildHistoryReviews(ctx context.Context, ns, name string, all []landedEntry, q historyReviewsQuery, people *historyPeople, c historyClock) (days []views.HistoryReviewDay, total int, moreURL, buckets string) {
	var kept []landedEntry
	var times []time.Time
	for _, e := range all {
		if q.Filter == nil || q.Filter(e) {
			kept = append(kept, e)
			times = append(times, e.At)
		}
	}
	total = len(kept)
	buckets = historyBuckets(times)
	groups := collectGroups(kept)
	dayCount := map[string]int{}
	for _, g := range groups {
		dayCount[historyDayKey(g.At(), c.Loc)] += len(g.Entries)
	}
	if q.Offset >= len(groups) {
		return nil, total, "", buckets
	}
	end, n := q.Offset, 0
	for end < len(groups) && (n == 0 || n+len(groups[end].Entries) <= historyReviewsPageSize) {
		n += len(groups[end].Entries)
		end++
	}
	prevDay := ""
	if q.Offset > 0 {
		prevDay = historyDayKey(groups[q.Offset-1].At(), c.Loc)
	}
	lastKey := ""
	for gi := q.Offset; gi < end; gi++ {
		g := groups[gi]
		key := historyDayKey(g.At(), c.Loc)
		if len(days) == 0 || key != lastKey {
			lastKey = key
			label, date := historyDayLabels(g.At(), c)
			days = append(days, views.HistoryReviewDay{
				Label: label, Date: date,
				Summary:   strconv.Itoa(dayCount[key]) + " landed",
				Continued: len(days) == 0 && key == prevDay,
			})
		}
		d := &days[len(days)-1]
		d.Groups = append(d.Groups, historyReviewGroup(ctx, ns, name, g, gi, q, people, c))
	}
	if end < len(groups) {
		next := url.Values{}
		for k, v := range q.PageQuery {
			next[k] = v
		}
		next.Set("offset", strconv.Itoa(end))
		next.Set("fragment", "more")
		moreURL = historyURL(ns, name, views.HistoryTabReviews, next)
	}
	return days, total, moreURL, buckets
}

func historyReviewGroup(ctx context.Context, ns, name string, g landedGroup, index int, q historyReviewsQuery, people *historyPeople, c historyClock) views.HistoryReviewGroup {
	t, full, at := historyTime(g.At(), c.Loc)
	branch := g.Entries[0].Rev.BranchName
	out := views.HistoryReviewGroup{
		ID:        "history-land-" + strconv.Itoa(index),
		Branch:    branch,
		BranchURL: historyURL(ns, name, views.HistoryTabReviews, mergeQuery(q.PageQuery, "q", branch)),
		StackURL:  "/" + ns + "/" + name + "/reviews/" + url.PathEscape(g.Entries[0].Rev.ReviewID),
		Time:      t,
		TimeTitle: full,
		At:        at,
	}
	n := len(g.Entries)
	collapse := q.Collapse && n > historyCollapseAt
	for i, e := range g.Entries {
		r := e.Rev
		row := views.HistoryReviewRow{
			ReviewID:  r.ReviewID,
			ReviewURL: "/" + ns + "/" + name + "/reviews/" + url.PathEscape(r.ReviewID),
			Title:     r.Title,
			Author:    people.Author(ctx, r),
			LandedBy:  people.Person(ctx, r.LandedByULID),
			SHA:       r.LandedCommitSHA,
			ShortSHA:  historyShortSHA(r.LandedCommitSHA),
			TimeTitle: full,
			At:        at,
		}
		if r.LandedCommitSHA != "" {
			row.CommitURL = "/" + ns + "/" + name + "/commit/" + r.LandedCommitSHA
		}
		// A group's line starts at the caption row's marker, so every row
		// but the last continues it.
		switch {
		case n == 1:
			row.Rail = views.HistoryRailSolo
			row.Time = t
		case i == n-1:
			row.Rail = views.HistoryRailBottom
		default:
			row.Rail = views.HistoryRailMiddle
		}
		if collapse && i >= historyCollapseKeep {
			row.Extra = true
			out.MoreCount++
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

// mergeQuery copies q with key set to val.
func mergeQuery(q url.Values, key, val string) url.Values {
	out := url.Values{}
	for k, v := range q {
		out[k] = append([]string(nil), v...)
	}
	out.Set(key, val)
	return out
}
