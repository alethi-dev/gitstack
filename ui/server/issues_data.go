package server

import (
	"cmp"
	"context"
	"errors"
	"html"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// IssueStackLinks says which stacks name a repo's issues: the stacks a
// push linked to the issue (gs review create --fixes I12, kept in
// issue_links), keyed by issueLinkKey, each shown by one review. The
// server runs with NewIssueStacks; with none (Options.IssueStacks nil) the
// issues pages hide the Linked review column, the rail's Linked review
// section and the In a stack tab. A source that returns an empty map shows
// the column and the tab with nothing in them.
type IssueStackLinks interface {
	IssueStacks(ctx context.Context, ns, name string) (map[string]views.IssueLinkedReview, error)
}

// issueLinkKey names one tracker's issue in IssueStackLinks' map.
func issueLinkKey(integrationID, key string) string { return integrationID + "/" + key }

// IssueTrackers is a repo's issue trackers (issues.Service): the pages
// read every source of the repo and decide the rest (visibility, the
// combined list, references) with package issues' helpers.
type IssueTrackers interface {
	Sources(ctx context.Context, rec registry.Repo) ([]issues.Source, error)
}

// renderIssueMarkdown renders issue markdown to sanitized HTML using the
// same engine (goldmark + bluemonday) as repo comments and READMEs, so
// issue bodies are safe to emit via templ.Raw. On the essentially-
// unreachable render error it falls back to escaped plaintext so the body
// is never lost.
func renderIssueMarkdown(cacheID, body string) string {
	if body == "" {
		return ""
	}
	out, err := markdown.Render(cacheID, body)
	if err != nil {
		return html.EscapeString(body)
	}
	return out
}

// issuesQuery is the list state the URL carries, so a view can be
// shared: the tab, the search, and the filters over them.
type issuesQuery struct {
	State  string // views.IssuesState*
	Q      string
	Source string // a tracker kind, "" for every one
	Label  string
	// Assignee is a handle, or issuesNoAssignee for the issues no one is
	// on; Author a handle.
	Assignee string
	Author   string
	Cursor   string
}

// issuesNoAssignee is the Unassigned view's assignee in the URL.
const issuesNoAssignee = "none"

// filtered reports whether q narrows its tab: a search or a filter.
func (q issuesQuery) filtered() bool {
	return q.Q != "" || q.Source != "" || q.Label != "" || q.Assignee != "" || q.Author != ""
}

// parseIssuesQuery reads the list state from the URL. A state it doesn't
// know, and In a stack when no stacks are known, fall back to Open.
func parseIssuesQuery(v url.Values, showLinks bool) issuesQuery {
	q := issuesQuery{State: views.IssuesStateOpen}
	switch s := strings.TrimSpace(v.Get("state")); s {
	case views.IssuesStateClosed, views.IssuesStateAll:
		q.State = s
	case views.IssuesStateLinked:
		if showLinks {
			q.State = s
		}
	}
	q.Q = strings.TrimSpace(v.Get("q"))
	q.Source = strings.TrimSpace(v.Get("source"))
	q.Label = strings.TrimSpace(v.Get("label"))
	q.Assignee = strings.TrimPrefix(strings.TrimSpace(v.Get("assignee")), "@")
	q.Author = strings.TrimPrefix(strings.TrimSpace(v.Get("author")), "@")
	q.Cursor = v.Get("cursor")
	return q
}

// issuesListURL links base with q, leaving defaults out of the URL.
func issuesListURL(base string, q issuesQuery) string {
	v := url.Values{}
	if q.State != views.IssuesStateOpen {
		v.Set("state", q.State)
	}
	if q.Q != "" {
		v.Set("q", q.Q)
	}
	if q.Source != "" {
		v.Set("source", q.Source)
	}
	if q.Label != "" {
		v.Set("label", q.Label)
	}
	if q.Assignee != "" {
		v.Set("assignee", q.Assignee)
	}
	if q.Author != "" {
		v.Set("author", q.Author)
	}
	if q.Cursor != "" {
		v.Set("cursor", q.Cursor)
	}
	if len(v) == 0 {
		return base
	}
	return base + "?" + v.Encode()
}

// issueSearch is the search box read: "label:bug" (or label:"needs
// design") picks a label, "assignee:robin" and "author:priya" a person, a
// reference ("I12", "#12") an issue, and the rest of the words match the
// title.
type issueSearch struct {
	Title, Label     string
	Assignee, Author string
	Refs             []issues.Ref
}

// parseIssueSearch reads q against the repo's prefix map.
func parseIssueSearch(q string, m issues.Map) issueSearch {
	var out issueSearch
	var words []string
	for rest := strings.TrimSpace(q); rest != ""; rest = strings.TrimSpace(rest) {
		var word string
		if v, ok := strings.CutPrefix(rest, "label:"); ok {
			if quoted, ok := strings.CutPrefix(v, `"`); ok {
				label, after, _ := strings.Cut(quoted, `"`)
				out.Label, rest = label, after
				continue
			}
			label, after, _ := strings.Cut(v, " ")
			out.Label, rest = label, after
			continue
		}
		word, rest, _ = strings.Cut(rest, " ")
		if who, ok := strings.CutPrefix(word, "assignee:"); ok && who != "" {
			out.Assignee = strings.TrimPrefix(who, "@")
			continue
		}
		if who, ok := strings.CutPrefix(word, "author:"); ok && who != "" {
			out.Author = strings.TrimPrefix(who, "@")
			continue
		}
		if r, err := m.Resolve(word); err == nil {
			out.Refs = append(out.Refs, r)
			continue
		}
		words = append(words, word)
	}
	out.Title = strings.Join(words, " ")
	return out
}

// issueSourceFor names where an issue lives: its tracker, and its
// reference there. GitHub's says owner/repo#12 and links out; an issue
// whose page is this one (its URL on this server, publicURL) has no link.
func issueSourceFor(rec registry.Repo, src issues.Source, iss connect.Issue, publicURL string) views.IssueSource {
	_, builtin := src.Tracker.(connect.BuiltinTracker)
	out := views.IssueSource{Kind: src.In.Kind, Label: src.Label(), Ref: src.Ref(iss.Key), Builtin: builtin}
	if iss.URL != "" && iss.URL != strings.TrimRight(publicURL, "/")+issues.IssuePath(rec, out.Ref) {
		out.URL = iss.URL
		if l := rec.GitHubLink; strings.HasPrefix(iss.URL, "https://github.com/") && l.Owner != "" && l.Repo != "" {
			out.Ref = l.Owner + "/" + l.Repo + "#" + iss.Key
		}
	}
	return out
}

// issueExact is a timestamp's tooltip: the exact time in UTC.
func issueExact(t time.Time) string {
	return t.UTC().Format("2006-01-02 15:04 UTC")
}

// issueDay is a short date: "Nov 24", with the year when it is not now's.
func issueDay(t, now time.Time) string {
	if t.UTC().Year() != now.UTC().Year() {
		return t.UTC().Format("Jan 2, 2006")
	}
	return t.UTC().Format("Jan 2")
}

// issueTime parses a stored timestamp; ok is false for "" or garbage.
func issueTime(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339, s)
	return t, err == nil
}

// issueRow builds one issue's row. link is the stack naming it, or nil.
func issueRow(rec registry.Repo, src issues.Source, i connect.Issue, link *views.IssueLinkedReview, now time.Time, publicURL string) views.IssueRow {
	ref := src.Ref(i.Key)
	row := views.IssueRow{
		Ref:         ref,
		Title:       i.Title,
		State:       string(i.State),
		StateReason: i.Reason,
		Author:      i.Author,
		// The tracker's picture of the author: a GitStack account's, or
		// the one GitHub gave.
		AuthorAvatarURL: i.AuthorAvatarURL,
		Labels:          connectLabels(i.Labels),
		Comments:        i.Comments,
		Source:          issueSourceFor(rec, src, i, publicURL),
		URL:             issues.IssuePath(rec, ref),
		Link:            link,
	}
	for _, a := range i.Assignees {
		row.Assignees = append(row.Assignees, views.IssuePerson{Handle: a})
	}
	if !i.CreatedAt.IsZero() {
		row.Opened, row.OpenedTitle = issueDay(i.CreatedAt, now), issueExact(i.CreatedAt)
	}
	if !i.UpdatedAt.IsZero() {
		row.Updated, row.UpdatedTitle = agoLabel(i.UpdatedAt, now), issueExact(i.UpdatedAt)
	}
	if !i.ClosedAt.IsZero() && i.State == connect.StateClosed {
		row.Closed, row.ClosedTitle = agoLabel(i.ClosedAt, now), issueExact(i.ClosedAt)
	}
	return row
}

// readIssueStacks reads the stacks naming the repo's issues; ok is false
// when the server knows none (no source configured, or the read failed),
// which hides every linked-stack element.
func readIssueStacks(ctx context.Context, src IssueStackLinks, ns, name string) (map[string]views.IssueLinkedReview, bool) {
	if src == nil {
		return nil, false
	}
	links, err := src.IssueStacks(ctx, ns, name)
	if err != nil {
		return nil, false
	}
	return links, true
}

// issuePageDeps is what the issues pages read.
type issuePageDeps struct {
	Trackers IssueTrackers
	Stacks   IssueStackLinks
	Now      time.Time
	// PublicURL is this server's address: an issue whose URL is its page
	// here gets no link out.
	PublicURL string
	// Avatars is the picture of each GitStack account among handles, by
	// lower-cased handle; nil gives none.
	Avatars func(ctx context.Context, handles []string) map[string]string
	// TagChoices is what a writer may put on an issue of a source (its
	// labels, the people with write); nil offers none.
	TagChoices func(ctx context.Context, rec registry.Repo, src issues.Source) ([]views.IssueLabel, []views.IssuePerson)
	// FilterChoices is what the list's Label and Assignee menus offer: the
	// labels of the sources the viewer sees, and for a writer the people
	// with write; nil offers none.
	FilterChoices func(ctx context.Context, rec registry.Repo, visible []issues.Source, canWrite bool) ([]views.IssueLabel, []views.IssuePerson)
	// StackRows is each open stack of branches as /stacks shows it to the
	// viewer (Server.issueStackRows); nil shows stacks by their review
	// alone.
	StackRows func(ctx context.Context, branches []string) map[string]views.StacksRow
	// History is an issue's events and the stacks that name it, for its
	// timeline (Server.issueHistory); nil shows no events.
	History func(ctx context.Context, rec registry.Repo, src issues.Source, key string) ([]issueevents.Event, []issues.LinkedStack)
	// People is each account among ULIDs as an issue shows a person; nil
	// names no one.
	People func(ctx context.Context, ulids []string) map[string]views.IssuePerson
	// Subscribed reports whether an account follows an issue; nil offers
	// no Notifications.
	Subscribed func(ctx context.Context, integrationID, key, userULID string) (bool, error)
}

// issueViewer is who reads an issues page: whether they have write on
// the repo, and their handle ("" signed out).
type issueViewer struct {
	CanWrite  bool
	Handle    string
	AvatarURL string
	// ULID is the viewer's account, "" signed out.
	ULID string
}

// visibleIssueSources is the repo's sources the viewer may see.
func visibleIssueSources(ctx context.Context, d issuePageDeps, rec registry.Repo, v issueViewer) ([]issues.Source, error) {
	if d.Trackers == nil {
		return nil, nil
	}
	all, err := d.Trackers.Sources(ctx, rec)
	if err != nil {
		return nil, err
	}
	return issues.VisibleOf(all, rec, v.CanWrite), nil
}

// newIssueURL is the new-issue form when the viewer may file in one of
// srcs, "" otherwise.
func newIssueURL(rec registry.Repo, srcs []issues.Source, v issueViewer) string {
	if v.Handle == "" {
		return ""
	}
	for _, src := range issues.CreatorsOf(srcs) {
		if v.CanWrite || issues.OpenToReaders(src) {
			return "/" + rec.Namespace + "/" + rec.Name + "/issues/new"
		}
	}
	return ""
}

func buildIssueListData(ctx context.Context, d issuePageDeps, rec registry.Repo, csrf string, v url.Values, viewer issueViewer) (views.IssueListData, error) {
	ns, name := rec.Namespace, rec.Name
	visible, err := visibleIssueSources(ctx, d, rec, viewer)
	if err != nil {
		return views.IssueListData{}, err
	}
	links, showLinks := readIssueStacks(ctx, d.Stacks, ns, name)
	q := parseIssuesQuery(v, showLinks)
	base := "/" + ns + "/" + name + "/issues"
	search := parseIssueSearch(q.Q, issues.NewMap(visible))
	if q.Source != "" && !hasSourceKind(visible, q.Source) {
		q.Source = ""
	}

	lq := issues.ListQuery{Title: search.Title, Label: cmp.Or(q.Label, search.Label), Author: cmp.Or(q.Author, search.Author),
		Source: q.Source, Refs: search.Refs, OnlyRefs: len(search.Refs) > 0, Cursor: q.Cursor}
	if who := cmp.Or(q.Assignee, search.Assignee); strings.EqualFold(who, issuesNoAssignee) {
		lq.Unassigned = true
	} else {
		lq.Assignee = who
	}
	// The In a stack tab is the open issues a stack names; its count is
	// that query's open count.
	var linked []issues.Ref
	for k := range links {
		id, key, _ := strings.Cut(k, "/")
		if len(search.Refs) == 0 || containsRef(search.Refs, id, key) {
			linked = append(linked, issues.Ref{IntegrationID: id, Key: key})
		}
	}
	linkedCount := 0
	if showLinks {
		lc := lq
		lc.Refs, lc.OnlyRefs, lc.Cursor, lc.State = linked, true, "", connect.StateOpen
		page, err := issues.ListSources(ctx, visible, lc)
		if err != nil {
			return views.IssueListData{}, err
		}
		linkedCount = page.Counts.Open
	}
	switch q.State {
	case views.IssuesStateOpen:
		lq.State = connect.StateOpen
	case views.IssuesStateLinked:
		lq.State, lq.Refs, lq.OnlyRefs = connect.StateOpen, linked, true
	case views.IssuesStateClosed:
		lq.State = connect.StateClosed
	}
	page, err := issues.ListSources(ctx, visible, lq)
	if err != nil {
		return views.IssueListData{}, err
	}
	counts := page.Counts
	if q.State == views.IssuesStateLinked {
		// The other tabs count every issue the search matches, not only
		// the linked ones this page lists.
		all := lq
		all.Refs, all.OnlyRefs, all.Cursor = search.Refs, len(search.Refs) > 0, ""
		p, err := issues.ListSources(ctx, visible, all)
		if err != nil {
			return views.IssueListData{}, err
		}
		counts = p.Counts
	}

	data := views.IssueListData{
		Namespace: ns, Name: name, CSRF: csrf, BaseURL: base,
		State: q.State, Query: q.Q, ShowLinks: showLinks, Source: q.Source,
		Unavailable: page.Unavailable, TotalKnown: len(page.Uncounted) == 0 && len(page.Unavailable) == 0,
		NewIssueURL: newIssueURL(rec, visible, viewer),
	}
	tab := func(key, label string, count int) {
		tq := q
		tq.State, tq.Cursor = key, ""
		data.Tabs = append(data.Tabs, views.IssueTab{
			Key: key, Label: label, URL: issuesListURL(base, tq), Count: count, Active: q.State == key,
		})
	}
	tab(views.IssuesStateOpen, "Open", counts.Open)
	if showLinks {
		tab(views.IssuesStateLinked, "In a stack", linkedCount)
	}
	tab(views.IssuesStateClosed, "Closed", counts.Closed)
	tab(views.IssuesStateAll, "All", counts.Open+counts.Closed)
	if len(visible) > 1 {
		choice := func(kind, label string) {
			sq := q
			sq.Source, sq.Cursor = kind, ""
			data.Sources = append(data.Sources, views.IssueSourceTab{Kind: kind, Label: label, URL: issuesListURL(base, sq), Active: q.Source == kind})
		}
		choice("", "All sources")
		for _, src := range visible {
			choice(issues.SourceKey(src, visible), src.Label())
		}
	}
	data.Unassignable = page.Unassignable
	issueListFilters(ctx, d, rec, visible, viewer, q, lq, base, &data)
	if viewer.CanWrite && viewer.Handle != "" {
		data.CanTriage = true
		data.BulkAPI = "/api/v1/repos/" + ns + "/" + name + "/issues/bulk"
		if d.FilterChoices != nil {
			data.BulkLabels, data.BulkPeople = d.FilterChoices(ctx, rec, visible, true)
		}
	}

	switch q.State {
	case views.IssuesStateOpen:
		data.Total = counts.Open
	case views.IssuesStateLinked:
		data.Total = linkedCount
	case views.IssuesStateClosed:
		data.Total = counts.Closed
	default:
		data.Total = counts.Open + counts.Closed
	}
	if len(page.Items) > 0 {
		data.From, data.To = page.Offset+1, page.Offset+len(page.Items)
	}
	pageURL := func(cursor string) string {
		pq := q
		pq.Cursor = cursor
		if issues.FirstPage(cursor) {
			pq.Cursor = ""
		}
		return issuesListURL(base, pq)
	}
	if page.Prev != "" {
		data.PrevURL = pageURL(page.Prev)
	}
	if page.Next != "" {
		data.NextURL = pageURL(page.Next)
	}
	for _, it := range page.Items {
		var link *views.IssueLinkedReview
		if l, ok := links[issueLinkKey(it.Source.In.ID, it.Issue.Key)]; ok {
			link = &l
		}
		row := issueRow(rec, it.Source, it.Issue, link, d.Now, d.PublicURL)
		row.DuplicateOf = duplicateRef(ctx, rec, visible, it.Issue.DuplicateOf, false)
		_, row.Taggable = it.Source.Tracker.(connect.Editor)
		data.Issues = append(data.Issues, row)
		data.IDWidth = max(data.IDWidth, len(row.Ref))
	}
	attachIssueStacks(ctx, d, data.Issues)
	attachAssigneeAvatars(ctx, d, data.Issues)
	data.EmptyMessage = issuesEmptyMessage(q)
	data.FirstIssue = !q.filtered() && counts.Open+counts.Closed == 0 && len(page.Unavailable) == 0
	if q.filtered() && len(data.Issues) == 0 {
		data.NoMatch = issuesNoMatch(q, viewer, data.Menus)
	}
	return data, nil
}

// duplicateRef is the issue a duplicate repeats (connect.Issue.DuplicateOf,
// "<integration id>/<key>") as the viewer may see it, nil when it names
// none they see. withTitle reads its title too (one lookup, for the issue
// page).
func duplicateRef(ctx context.Context, rec registry.Repo, visible []issues.Source, of string, withTitle bool) *views.IssueRef {
	id, key, ok := strings.Cut(of, "/")
	if !ok {
		return nil
	}
	m := issues.NewMap(visible)
	ref, ok := m.Canonical(id, key)
	if !ok {
		return nil
	}
	out := &views.IssueRef{Ref: ref, URL: issues.IssuePath(rec, ref)}
	if src, ok := m.Source(id); ok && withTitle {
		if found, err := src.Tracker.Lookup(ctx, src.In, []string{key}); err == nil {
			out.Title = found[key].Title
		}
	}
	return out
}

// attachAssigneeAvatars gives each assignee their account's picture, in
// one read for the rows: a tracker edited here (GitStack's) assigns
// GitStack accounts, and the only trackers whose issues carry assignees
// here are those.
func attachAssigneeAvatars(ctx context.Context, d issuePageDeps, rows []views.IssueRow) {
	if d.Avatars == nil {
		return
	}
	var handles []string
	for _, r := range rows {
		for _, a := range r.Assignees {
			if !slices.Contains(handles, a.Handle) {
				handles = append(handles, a.Handle)
			}
		}
	}
	if len(handles) == 0 {
		return
	}
	pics := d.Avatars(ctx, handles)
	for i := range rows {
		for j, a := range rows[i].Assignees {
			rows[i].Assignees[j].AvatarURL = pics[strings.ToLower(a.Handle)]
		}
	}
}

func hasSourceKind(srcs []issues.Source, kind string) bool {
	for _, src := range srcs {
		if src.In.Kind == kind || src.In.ID == kind {
			return true
		}
	}
	return false
}

func containsRef(refs []issues.Ref, id, key string) bool {
	for _, r := range refs {
		if r.IntegrationID == id && r.Key == key {
			return true
		}
	}
	return false
}

// issueListFilters adds the quick views and the filter menus over the
// list: for a writer Mine (assigned to them), Unassigned and Assignee, for
// anyone else signed in Created by me, and for everyone Label and, with
// more than one source, Source. Each is a link to the view it picks, so it
// lives in the URL; a picked one links back to the view without it. lq is
// the page's query, whose state the quick views count in.
func issueListFilters(ctx context.Context, d issuePageDeps, rec registry.Repo, visible []issues.Source, viewer issueViewer, q issuesQuery, lq issues.ListQuery, base string, data *views.IssueListData) {
	link := func(set func(*issuesQuery)) string {
		fq := q
		fq.Cursor = ""
		set(&fq)
		return issuesListURL(base, fq)
	}
	count := func(set func(*issues.ListQuery)) int {
		cq := lq
		cq.Cursor, cq.CountOnly = "", true
		cq.Assignee, cq.Unassigned, cq.Author = "", false, ""
		set(&cq)
		p, err := issues.ListSources(ctx, visible, cq)
		if err != nil {
			return 0
		}
		switch q.State {
		case views.IssuesStateClosed:
			return p.Counts.Closed
		case views.IssuesStateAll:
			return p.Counts.Open + p.Counts.Closed
		}
		return p.Counts.Open
	}
	quick := func(key, label string, active bool, set func(*issuesQuery), on func(*issues.ListQuery)) {
		data.Quick = append(data.Quick, views.IssueQuickView{
			Key: key, Label: label, Active: active, Count: count(on),
			URL: link(func(fq *issuesQuery) {
				if active {
					fq.Assignee, fq.Author = "", ""
					return
				}
				set(fq)
			}),
		})
	}
	me := viewer.Handle
	switch {
	case me != "" && viewer.CanWrite:
		quick("mine", "Mine", strings.EqualFold(q.Assignee, me),
			func(fq *issuesQuery) { fq.Assignee, fq.Author = me, "" },
			func(cq *issues.ListQuery) { cq.Assignee = me })
		quick("unassigned", "Unassigned", strings.EqualFold(q.Assignee, issuesNoAssignee),
			func(fq *issuesQuery) { fq.Assignee, fq.Author = issuesNoAssignee, "" },
			func(cq *issues.ListQuery) { cq.Unassigned = true })
	case me != "":
		quick("created", "Created by me", strings.EqualFold(q.Author, me),
			func(fq *issuesQuery) { fq.Author, fq.Assignee = me, "" },
			func(cq *issues.ListQuery) { cq.Author = me })
	}

	var labels []views.IssueLabel
	var people []views.IssuePerson
	if d.FilterChoices != nil {
		labels, people = d.FilterChoices(ctx, rec, visible, viewer.CanWrite)
	}
	if len(labels) > 0 || q.Label != "" {
		m := views.IssueFilterMenu{Key: "label", Label: "Label", Filter: "Filter labels", Value: q.Label,
			ClearURL: link(func(fq *issuesQuery) { fq.Label = "" })}
		for _, l := range labels {
			m.Choices = append(m.Choices, views.IssueFilterChoice{Label: l.Name, Tint: l.Tint, Active: strings.EqualFold(l.Name, q.Label),
				URL: link(func(fq *issuesQuery) { fq.Label = l.Name })})
			if strings.EqualFold(l.Name, q.Label) {
				m.ValueTint = l.Tint
			}
		}
		data.Menus = append(data.Menus, m)
	}
	if viewer.CanWrite && (len(people) > 0 || q.Assignee != "") {
		m := views.IssueFilterMenu{Key: "assignee", Label: "Assignee", Filter: "Filter people", Person: true,
			ClearURL: link(func(fq *issuesQuery) { fq.Assignee = "" })}
		if q.Assignee != "" && !strings.EqualFold(q.Assignee, issuesNoAssignee) && !strings.EqualFold(q.Assignee, me) {
			m.Value = q.Assignee
		}
		for _, p := range people {
			on := strings.EqualFold(p.Handle, q.Assignee)
			m.Choices = append(m.Choices, views.IssueFilterChoice{Label: p.Handle, AvatarURL: p.AvatarURL, Active: on,
				URL: link(func(fq *issuesQuery) { fq.Assignee, fq.Author = p.Handle, "" })})
			if on {
				m.ValueAvatarURL = p.AvatarURL
			}
		}
		data.Menus = append(data.Menus, m)
	}
	if len(visible) > 1 {
		m := views.IssueFilterMenu{Key: "source", Label: "Source", ClearURL: link(func(fq *issuesQuery) { fq.Source = "" })}
		for _, src := range visible {
			key := issues.SourceKey(src, visible)
			on := q.Source == key
			m.Choices = append(m.Choices, views.IssueFilterChoice{Label: src.Label(), Kind: src.In.Kind, Active: on,
				URL: link(func(fq *issuesQuery) { fq.Source = key })})
			if on {
				m.Value = src.Label()
			}
		}
		data.Menus = append(data.Menus, m)
	}
	data.Filtered = q.filtered()
	data.ClearURL = link(func(fq *issuesQuery) { *fq = issuesQuery{State: q.State} })
	data.Hidden = issueListHidden(q)
}

// issueListHidden is the view's filters the search form carries along, so
// a search keeps them.
func issueListHidden(q issuesQuery) []views.IssueHiddenField {
	var out []views.IssueHiddenField
	add := func(name, value string) {
		if value != "" {
			out = append(out, views.IssueHiddenField{Name: name, Value: value})
		}
	}
	if q.State != views.IssuesStateOpen {
		add("state", q.State)
	}
	add("source", q.Source)
	add("label", q.Label)
	add("assignee", q.Assignee)
	add("author", q.Author)
	return out
}

// issuesEmptyMessage says why a list shows nothing.
func issuesEmptyMessage(q issuesQuery) string {
	which := map[string]string{
		views.IssuesStateOpen:   "open issues",
		views.IssuesStateLinked: "open issues in a stack",
		views.IssuesStateClosed: "closed issues",
		views.IssuesStateAll:    "issues",
	}[q.State]
	if q.Q != "" {
		return "No " + which + " match " + q.Q + "."
	}
	return "No " + which + "."
}

// issuesNoMatch says what a filtered list that shows nothing looked for,
// in words: "No open issues with [flaky] assigned to you".
func issuesNoMatch(q issuesQuery, viewer issueViewer, menus []views.IssueFilterMenu) views.IssueNoMatch {
	which := map[string]string{
		views.IssuesStateOpen:   "open issues",
		views.IssuesStateLinked: "open issues in a stack",
		views.IssuesStateClosed: "closed issues",
		views.IssuesStateAll:    "issues",
	}[q.State]
	out := views.IssueNoMatch{Lead: "No " + which}
	if q.Label != "" {
		out.Lead += " with"
		out.Label = &views.IssueLabel{Name: q.Label}
		for _, m := range menus {
			if m.Key == "label" {
				out.Label.Tint = m.ValueTint
			}
		}
	}
	var tail []string
	me := func(who string) string {
		if viewer.Handle != "" && strings.EqualFold(who, viewer.Handle) {
			return "you"
		}
		return who
	}
	switch {
	case strings.EqualFold(q.Assignee, issuesNoAssignee):
		tail = append(tail, "without an assignee")
	case q.Assignee != "":
		tail = append(tail, "assigned to "+me(q.Assignee))
	}
	if q.Author != "" {
		tail = append(tail, "opened by "+me(q.Author))
	}
	if q.Source != "" {
		tail = append(tail, "from "+q.Source)
		for _, m := range menus {
			if m.Key == "source" && m.Value != "" {
				tail[len(tail)-1] = "from " + m.Value
			}
		}
	}
	if q.Q != "" {
		tail = append(tail, "matching "+q.Q)
	}
	out.Tail = strings.Join(tail, ", ")
	return out
}

// shellRef is a reference as a shell takes it: "#12" quoted, since "#"
// starts a comment.
func shellRef(ref string) string {
	if strings.HasPrefix(ref, "#") {
		return "'" + ref + "'"
	}
	return ref
}

// issueSourceDownError is an outside tracker that did not answer for an
// issue page.
type issueSourceDownError struct{ Label string }

func (e *issueSourceDownError) Error() string { return e.Label + " is unavailable" }

// errIssueNotFound is an issue page whose reference the viewer can't
// see: no tracker answers to it, its tracker is hidden from them, or it
// has no such issue.
var errIssueNotFound = errors.New("no such issue")

// buildIssueDetailData is the issue page seg names (issues.IssuePath).
func buildIssueDetailData(ctx context.Context, d issuePageDeps, rec registry.Repo, csrf, seg string, viewer issueViewer) (views.IssueDetailData, error) {
	ns, name := rec.Namespace, rec.Name
	visible, err := visibleIssueSources(ctx, d, rec, viewer)
	if err != nil {
		return views.IssueDetailData{}, err
	}
	src, key, err := issues.NewMap(visible).ResolvePath(seg)
	if err != nil {
		return views.IssueDetailData{}, errIssueNotFound
	}
	_, pages := src.Tracker.(connect.Pages)
	elsewhere := !pages
	issue, comments, err := src.Get(ctx, key)
	if errors.Is(err, connect.ErrNoIssue) {
		return views.IssueDetailData{}, errIssueNotFound
	}
	if err != nil && elsewhere {
		log.WarnContext(ctx, "issue page: outside tracker", "repo", rec.QualifiedName(), "integration", src.In.ID, "err", err)
		return views.IssueDetailData{}, &issueSourceDownError{Label: src.Label()}
	}
	if err != nil {
		return views.IssueDetailData{}, err
	}
	var link *views.IssueLinkedReview
	if links, ok := readIssueStacks(ctx, d.Stacks, ns, name); ok {
		if l, ok := links[issueLinkKey(src.In.ID, key)]; ok {
			link = &l
		}
	}
	row := issueRow(rec, src, issue, link, d.Now, d.PublicURL)
	rows := []views.IssueRow{row}
	attachIssueStacks(ctx, d, rows)
	row = rows[0]
	open := issues.OpenToReaders(src)
	own := viewer.Handle != "" && strings.EqualFold(viewer.Handle, issue.Author)
	data := views.IssueDetailData{
		Namespace: ns, Name: name, CSRF: csrf, CanWrite: viewer.CanWrite, Viewer: viewer.Handle, ViewerAvatarURL: viewer.AvatarURL,
		Elsewhere:  elsewhere,
		ListURL:    "/" + ns + "/" + name + "/issues",
		APIPath:    "/api/v1/repos/" + ns + "/" + name + "/issues/" + url.PathEscape(strings.TrimPrefix(row.Ref, "#")),
		IssuesAPI:  "/api/v1/repos/" + ns + "/" + name + "/issues",
		CanComment: !elsewhere && viewer.Handle != "" && (viewer.CanWrite || open),
		CanClose:   !elsewhere && (viewer.CanWrite || (open && own)),
		Issue:      row,
	}
	linkRefs := issueRefResolver(ctx, d, rec, visible)
	data.BodyHTML = markdown.LinkRefs(renderIssueMarkdown(ns+"/"+name+"/"+src.In.ID+"/"+key, issue.Body), linkRefs)
	if _, ok := src.Tracker.(connect.DuplicateCloser); ok {
		data.CanDuplicate = data.CanClose
	}
	if _, ok := src.Tracker.(connect.Editor); ok && viewer.Handle != "" && (viewer.CanWrite || (open && own)) {
		data.CanEdit, data.Body = true, issue.Body
	}
	if r := duplicateRef(ctx, rec, visible, issue.DuplicateOf, true); r != nil {
		data.Issue.DuplicateOf = r
	}
	if _, own := src.Tracker.(connect.BuiltinTracker); own && viewer.ULID != "" && d.Subscribed != nil {
		data.CanSubscribe = true
		data.SubscriptionAPI = data.APIPath + "/subscription"
		data.Subscribed, _ = d.Subscribed(ctx, src.In.ID, key, viewer.ULID)
	}
	if viewer.CanWrite && issue.State == connect.StateOpen && link == nil {
		data.StartCommand = "gs issue start " + shellRef(row.Ref)
	}
	if viewer.Handle == "" && open {
		data.SignInURL = "/login?next=" + url.QueryEscape(row.URL)
	}
	if _, ok := src.Tracker.(connect.Editor); ok {
		if viewer.CanWrite {
			data.Editable = true
			if d.TagChoices != nil {
				data.RepoLabels, data.Assignable = d.TagChoices(ctx, rec, src)
			}
		}
		rows := []views.IssueRow{data.Issue}
		attachAssigneeAvatars(ctx, d, rows)
		data.Issue = rows[0]
	}
	if !issue.CreatedAt.IsZero() {
		data.Created, data.CreatedTitle = agoLabel(issue.CreatedAt, d.Now), issueExact(issue.CreatedAt)
	}
	_, commentEditor := src.Tracker.(connect.CommentEditor)
	for _, c := range comments {
		mine := viewer.Handle != "" && strings.EqualFold(viewer.Handle, c.Author)
		cr := views.IssueCommentRow{
			ID:              c.ID,
			Edited:          c.Edited,
			APIPath:         data.APIPath + "/comments/" + url.PathEscape(c.ID),
			CanEdit:         commentEditor && mine,
			CanDelete:       commentEditor && (mine || viewer.CanWrite),
			Author:          c.Author,
			AuthorAvatarURL: c.AuthorAvatarURL,
			BodyHTML:        markdown.LinkRefs(renderIssueMarkdown("issue-comment:"+src.In.ID+"/"+c.ID, c.Body), linkRefs),
			ViaGitStack:     c.ViaGitStack,
		}
		if !c.CreatedAt.IsZero() {
			cr.When, cr.WhenTitle, cr.At = agoLabel(c.CreatedAt, d.Now), issueExact(c.CreatedAt), c.CreatedAt
		}
		if cr.CanEdit {
			cr.Body = c.Body
		}
		data.Comments = append(data.Comments, cr)
	}
	if d.History != nil {
		events, stacks := d.History(ctx, rec, src, key)
		data.Events = issueEventRows(ctx, d, rec, visible, src, issue, events, stacks)
	}
	return data, nil
}
