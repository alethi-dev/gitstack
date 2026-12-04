package server

import (
	"context"
	"errors"
	"fmt"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubissues"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// fakeIssueReader is a minimal githubinbound.Reader for the data-builder
// tests. Its list honors a query's state and number set, and records the
// queries it was asked.
type fakeIssueReader struct {
	issue    githubinbound.Issue
	comments []githubinbound.IssueComment
	issues   []githubinbound.Issue
	asked    *[]githubinbound.IssueQuery
}

// matches reports whether q (state aside) keeps i.
func fakeIssueMatches(i githubinbound.Issue, q githubinbound.IssueQuery) bool {
	return !q.OnlyNumbers || slices.Contains(q.Numbers, i.Number)
}

func (f fakeIssueReader) GetIssue(context.Context, string, string, int) (githubinbound.Issue, bool, error) {
	return f.issue, true, nil
}
func (f fakeIssueReader) ListComments(context.Context, string, string, int) ([]githubinbound.IssueComment, error) {
	return f.comments, nil
}
func (f fakeIssueReader) ListIssues(_ context.Context, _, _ string, q githubinbound.IssueQuery) ([]githubinbound.Issue, error) {
	if f.asked != nil {
		*f.asked = append(*f.asked, q)
	}
	var out []githubinbound.Issue
	for _, i := range f.issues {
		if (q.State == "" || i.State == q.State) && fakeIssueMatches(i, q) {
			out = append(out, i)
		}
	}
	return out, nil
}
func (f fakeIssueReader) CountIssues(_ context.Context, _, _ string, q githubinbound.IssueQuery) (githubinbound.IssueCounts, error) {
	var c githubinbound.IssueCounts
	for _, i := range f.issues {
		if !fakeIssueMatches(i, q) {
			continue
		}
		if i.State == "open" {
			c.Open++
		} else {
			c.Closed++
		}
	}
	return c, nil
}
func (f fakeIssueReader) ListPullRequests(context.Context, string, string, string) ([]githubinbound.PullRequest, error) {
	return nil, nil
}
func (f fakeIssueReader) GetPullRequest(context.Context, string, string, int) (githubinbound.PullRequest, bool, error) {
	return githubinbound.PullRequest{}, false, nil
}
func (f fakeIssueReader) GetPullRequestByReviewID(context.Context, string, string, string) (githubinbound.PullRequest, bool, error) {
	return githubinbound.PullRequest{}, false, nil
}
func (f fakeIssueReader) ListPRReviews(context.Context, string, string, int) ([]githubinbound.PRReview, error) {
	return nil, nil
}
func (f fakeIssueReader) ListPRReviewComments(context.Context, string, string, int) ([]githubinbound.PRReviewComment, error) {
	return nil, nil
}

func (f fakeIssueReader) PRQueueActivity(context.Context, string, string, int64, string) ([]githubinbound.PRQueueActivity, error) {
	return nil, nil
}

// fakeTrackers is a repo's sources, fixed.
type fakeTrackers []issues.Source

func (f fakeTrackers) Sources(context.Context, registry.Repo) ([]issues.Source, error) { return f, nil }

// githubSource is rec's GitHub tracker over reader, answering to "#".
func githubSource(rec registry.Repo, reader fakeIssueReader) issues.Source {
	return issues.Source{Tracker: githubissues.Tracker{Issues: reader},
		In: connect.Integration{ID: "01GH", Kind: "github", Repo: rec, Settings: map[string]string{"prefixes": "#"}}}
}

// Issue and comment bodies must render through the shared sanitized markdown
// engine (goldmark + bluemonday) — formatting preserved, dangerous HTML stripped.
func TestBuildIssueDetailRendersSanitizedMarkdown(t *testing.T) {
	t.Parallel()
	reader := fakeIssueReader{
		issue: githubinbound.Issue{Number: 7, Title: "Bug", State: "open", Body: "**bold** and a [link](https://example.com)"},
		comments: []githubinbound.IssueComment{
			{GitHubID: 1, Body: "danger <script>alert(1)</script> and `code`", Origin: "github"},
		},
	}
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	deps := issuePageDeps{Trackers: fakeTrackers{githubSource(rec, reader)}, Now: time.Now()}
	data, err := buildIssueDetailData(context.Background(), deps, rec, "csrf", "7", issueViewer{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !strings.Contains(data.BodyHTML, "<strong>bold</strong>") {
		t.Fatalf("issue body not rendered as markdown: %q", data.BodyHTML)
	}
	if !strings.Contains(data.BodyHTML, "<a") || !strings.Contains(data.BodyHTML, "https://example.com") {
		t.Fatalf("issue body link not rendered: %q", data.BodyHTML)
	}
	if len(data.Comments) != 1 {
		t.Fatalf("expected 1 comment, got %+v", data.Comments)
	}
	if strings.Contains(data.Comments[0].BodyHTML, "<script>") {
		t.Fatalf("comment <script> not sanitized: %q", data.Comments[0].BodyHTML)
	}
	if !strings.Contains(data.Comments[0].BodyHTML, "<code>") {
		t.Fatalf("comment inline code not rendered: %q", data.Comments[0].BodyHTML)
	}
	if data.CanComment || data.CanClose || data.SignInURL != "" || data.APIPath != "/api/v1/repos/acme/site/issues/7" {
		t.Fatalf("a signed-out reader of a GitHub issue: comment %v close %v sign-in %q api %q", data.CanComment, data.CanClose, data.SignInURL, data.APIPath)
	}
	if _, err := buildIssueDetailData(context.Background(), deps, rec, "csrf", "I7", issueViewer{}); !errors.Is(err, errIssueNotFound) {
		t.Fatalf("an unknown prefix = %v, want not found", err)
	}
}

// An empty body renders to empty HTML (no wrapper noise).
func TestRenderIssueMarkdownEmpty(t *testing.T) {
	t.Parallel()
	if got := renderIssueMarkdown("x", ""); got != "" {
		t.Fatalf("empty body should render empty, got %q", got)
	}
}

// fakeIssueStacks is an IssueStackLinks with fixed links.
type fakeIssueStacks map[string]views.IssueLinkedReview

func (f fakeIssueStacks) IssueStacks(context.Context, string, string) (map[string]views.IssueLinkedReview, error) {
	return f, nil
}

func listFixture() []githubinbound.Issue {
	return []githubinbound.Issue{
		{Number: 14, Title: "Customer emails are not unique", State: "open", CreatedAt: "2026-11-24T10:20:00Z", UpdatedAt: "2026-11-24T10:20:00Z",
			Labels: []githubinbound.Label{{Name: "bug", Color: "d73a4a"}, {Name: "customers"}}, HTMLURL: "https://github.com/acme/acme-pay/issues/14"},
		{Number: 12, Title: "Login form drops the CSRF token", State: "open", CommentsCount: 4, CreatedAt: "2026-11-22T09:12:00Z", UpdatedAt: "2026-11-24T08:40:00Z"},
		{Number: 7, Title: "Support paying invoices by fax", State: "closed", StateReason: "not_planned", CreatedAt: "2026-11-01T16:20:00Z", UpdatedAt: "2026-11-02T10:00:00Z", ClosedAt: "2026-11-02T10:00:00Z"},
	}
}

// With no stack source the list has Open, Closed and All tabs with their
// counts, no Linked review column, no source filter for one source, and
// an unknown state reads as Open.
func TestBuildIssueListWithoutStackLinks(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 24, 11, 0, 0, 0, time.UTC)
	rec := registry.Repo{Namespace: "demo", Name: "acme-pay", GitHubLink: registry.GitHubLink{Owner: "acme", Repo: "acme-pay"}}
	deps := issuePageDeps{Trackers: fakeTrackers{githubSource(rec, fakeIssueReader{issues: listFixture()})}, Now: now}
	for _, state := range []string{"", "open", "bogus", "linked"} {
		data, err := buildIssueListData(context.Background(), deps, rec, "", url.Values{"state": {state}}, issueViewer{})
		if err != nil {
			t.Fatalf("%q: build: %v", state, err)
		}
		if data.State != views.IssuesStateOpen || data.ShowLinks || len(data.Sources) != 0 {
			t.Fatalf("%q: state=%q showLinks=%v sources=%d, want open without links or a filter", state, data.State, data.ShowLinks, len(data.Sources))
		}
		var tabs []string
		for _, tab := range data.Tabs {
			tabs = append(tabs, tab.Label+"="+strconv.Itoa(tab.Count))
		}
		if got := strings.Join(tabs, " "); got != "Open=2 Closed=1 All=3" {
			t.Errorf("%q: tabs = %s", state, got)
		}
		if len(data.Issues) != 2 || data.Issues[0].Ref != "#14" {
			t.Fatalf("%q: issues = %+v", state, data.Issues)
		}
	}
	data, _ := buildIssueListData(context.Background(), deps, rec, "", nil, issueViewer{})
	row := data.Issues[0]
	if row.Updated != "40m ago" || row.UpdatedTitle != "2026-11-24 10:20 UTC" || row.Opened != "Nov 24" || row.URL != "/demo/acme-pay/issues/14" {
		t.Errorf("row = %q %q %q %q", row.Updated, row.UpdatedTitle, row.Opened, row.URL)
	}
	if row.Source != (views.IssueSource{Kind: "github", Label: "GitHub", Ref: "acme/acme-pay#14", URL: "https://github.com/acme/acme-pay/issues/14"}) {
		t.Errorf("source = %+v", row.Source)
	}
	if len(row.Labels) != 2 || row.Labels[0].Tint == "" || row.Labels[1].Tint != "" {
		t.Errorf("labels = %+v, want a tinted bug and a neutral customers", row.Labels)
	}
	if data.IDWidth != 3 || data.NewIssueURL != "" {
		t.Errorf("IDWidth = %d (want 3, #14), new issue %q (want none signed out)", data.IDWidth, data.NewIssueURL)
	}
}

// With a stack source, the In a stack tab counts the open issues a stack
// names, lists only them, and rows carry their link.
func TestBuildIssueListWithStackLinks(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "demo", Name: "acme-pay"}
	stacks := fakeIssueStacks{"01GH/12": {ReviewID: "R24", Title: "auth: login UI", URL: "/demo/acme-pay/reviews/R24"}, "01GH/7": {ReviewID: "R19", Landed: true}}
	deps := issuePageDeps{Trackers: fakeTrackers{githubSource(rec, fakeIssueReader{issues: listFixture()})}, Stacks: stacks, Now: time.Now()}
	data, err := buildIssueListData(context.Background(), deps, rec, "", url.Values{"state": {"linked"}}, issueViewer{})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if !data.ShowLinks || data.State != views.IssuesStateLinked {
		t.Fatalf("showLinks=%v state=%q", data.ShowLinks, data.State)
	}
	var tabs []string
	for _, tab := range data.Tabs {
		tabs = append(tabs, tab.Label+"="+strconv.Itoa(tab.Count))
	}
	if got := strings.Join(tabs, " "); got != "Open=2 In a stack=1 Closed=1 All=3" {
		t.Errorf("tabs = %s", got)
	}
	if len(data.Issues) != 1 || data.Issues[0].Ref != "#12" || data.Issues[0].Link == nil || data.Issues[0].Link.ReviewID != "R24" {
		t.Fatalf("issues = %+v", data.Issues)
	}
}

func TestParseIssueSearch(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "demo", Name: "acme-pay"}
	m := issues.NewMap([]issues.Source{githubSource(rec, fakeIssueReader{})})
	for in, want := range map[string]issueSearch{
		"":                              {},
		"csrf token":                    {Title: "csrf token"},
		"label:bug":                     {Label: "bug"},
		"label:billing refund":          {Label: "billing", Title: "refund"},
		`label:"needs design" webhooks`: {Label: "needs design", Title: "webhooks"},
		"#12":                           {Refs: []issues.Ref{{IntegrationID: "01GH", Kind: "github", Key: "12"}}},
		"12 apples":                     {Title: "12 apples"},
		"I12":                           {Title: "I12"},
		"assignee:@robin author:maya x": {Assignee: "robin", Author: "maya", Title: "x"},
	} {
		got := parseIssueSearch(in, m)
		if got.Title != want.Title || got.Label != want.Label || got.Assignee != want.Assignee || got.Author != want.Author || !slices.Equal(got.Refs, want.Refs) {
			t.Errorf("parseIssueSearch(%q) = %+v, want %+v", in, got, want)
		}
	}
}

// Label colors keep their hue with the chroma capped (the values the
// canvas Labels board drew with); greys and missing or
// malformed colors are neutral.
func TestLabelTint(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"d73a4a":  "--lh: 20; --lc: 0.14",
		"#0e8a16": "--lh: 143; --lc: 0.14",
		"a2eeef":  "--lh: 197; --lc: 0.07",
		"ededed":  "",
		"000000":  "",
		"":        "",
		"zzz":     "",
	} {
		if got := labelTint(in); got != want {
			t.Errorf("labelTint(%q) = %q, want %q", in, got, want)
		}
	}
}

// The issue page and the list show each person's picture: a GitHub
// issue's and comment's author by the avatar GitHub gave, and the viewer
// by their account's.
func TestIssuePagesCarryAvatars(t *testing.T) {
	t.Parallel()
	reader := fakeIssueReader{
		issue: githubinbound.Issue{Number: 7, Title: "Bug", State: "open", AuthorLogin: "octo", AuthorAvatarURL: "https://avatars.example/octo"},
		comments: []githubinbound.IssueComment{
			{GitHubID: 1, Body: "me too", AuthorLogin: "robin", AuthorAvatarURL: "https://avatars.example/robin", Origin: "github"},
		},
	}
	reader.issues = []githubinbound.Issue{reader.issue}
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	deps := issuePageDeps{Trackers: fakeTrackers{githubSource(rec, reader)}, Now: time.Now()}
	viewer := issueViewer{Handle: "dev", AvatarURL: "https://avatars.example/dev"}
	data, err := buildIssueDetailData(context.Background(), deps, rec, "csrf", "7", viewer)
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	if got := data.Issue.AuthorAvatarURL; got != "https://avatars.example/octo" {
		t.Errorf("author avatar = %q", got)
	}
	if len(data.Comments) != 1 || data.Comments[0].AuthorAvatarURL != "https://avatars.example/robin" {
		t.Errorf("comment avatars = %+v", data.Comments)
	}
	if data.ViewerAvatarURL != "https://avatars.example/dev" {
		t.Errorf("viewer avatar = %q", data.ViewerAvatarURL)
	}
	list, err := buildIssueListData(context.Background(), deps, rec, "csrf", url.Values{}, viewer)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	if len(list.Issues) != 1 || list.Issues[0].AuthorAvatarURL != "https://avatars.example/octo" {
		t.Errorf("list rows = %+v", list.Issues)
	}
}

// ownTracker is a tracker edited here, with one issue, I1.
type ownTracker struct {
	connect.Tracker
	issue connect.Issue
}

func (o ownTracker) Label() string                                 { return "GitStack" }
func (o ownTracker) Kind() string                                  { return "gitstack" }
func (o ownTracker) ValidKey(_ connect.Integration, k string) bool { return k == "1" }
func (o ownTracker) Get(context.Context, connect.Integration, string) (connect.Issue, []connect.IssueComment, error) {
	return o.issue, nil, nil
}
func (o ownTracker) Comment(context.Context, connect.Integration, string, string, connect.Actor) error {
	return nil
}
func (o ownTracker) SetState(context.Context, connect.Integration, string, connect.State, string, connect.Actor) error {
	return nil
}
func (o ownTracker) Edit(context.Context, connect.Integration, string, connect.IssueEdit, connect.Actor) (connect.Issue, error) {
	return o.issue, nil
}
func (o ownTracker) Labels(context.Context, connect.Integration) ([]connect.Label, error) {
	return nil, nil
}

// An issue edited here assigns accounts, so its assignees show their
// accounts' pictures to every viewer, a reader signed out included.
func TestIssueAssigneesCarryAvatars(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	src := issues.Source{Tracker: ownTracker{issue: connect.Issue{Key: "1", Title: "x", State: connect.StateOpen, Assignees: []string{"Dev2"}}},
		In: connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}}
	deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: time.Now(), Avatars: func(_ context.Context, hs []string) map[string]string {
		out := map[string]string{}
		for _, h := range hs {
			out[strings.ToLower(h)] = "https://avatars.example/" + strings.ToLower(h)
		}
		return out
	}}
	data, err := buildIssueDetailData(context.Background(), deps, rec, "", "I1", issueViewer{})
	if err != nil {
		t.Fatal(err)
	}
	if data.Editable || len(data.Issue.Assignees) != 1 || data.Issue.Assignees[0].AvatarURL != "https://avatars.example/dev2" {
		t.Fatalf("assignees = %+v (editable %v)", data.Issue.Assignees, data.Editable)
	}
}

// listingTracker is an ownTracker whose list records each query it was
// asked and answers its issue.
type listingTracker struct {
	ownTracker
	asked *[]connect.IssueQuery
}

func (l listingTracker) List(_ context.Context, _ connect.Integration, q connect.IssueQuery) (connect.IssuePage, error) {
	*l.asked = append(*l.asked, q)
	return connect.IssuePage{Issues: []connect.Issue{l.issue}, Counts: &connect.IssueCounts{Open: 1}}, nil
}

// The filters live in the URL: an assignee and a label reach the tracker
// that keeps assignees, the GitHub source the assignee view leaves out is
// named, Mine reads as picked and links back to the view without it, the
// search form carries the filters, and readers and visitors get the views
// that fit them.
func TestBuildIssueListFilters(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "demo", Name: "acme-pay"}
	var asked []connect.IssueQuery
	own := issues.Source{Tracker: listingTracker{ownTracker{issue: connect.Issue{Key: "1", Title: "x", State: connect.StateOpen}}, &asked},
		In: connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}}
	deps := issuePageDeps{Trackers: fakeTrackers{own, githubSource(rec, fakeIssueReader{issues: listFixture()})}, Now: time.Now(),
		FilterChoices: func(context.Context, registry.Repo, []issues.Source, bool) ([]views.IssueLabel, []views.IssuePerson) {
			return []views.IssueLabel{{Name: "bug", Tint: "--lh: 20; --lc: 0.14"}}, []views.IssuePerson{{Handle: "robin"}, {Handle: "maya"}}
		}}
	writer := issueViewer{CanWrite: true, Handle: "robin"}
	data, err := buildIssueListData(context.Background(), deps, rec, "", url.Values{"assignee": {"robin"}, "label": {"bug"}}, writer)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) == 0 || asked[0].Assignee != "robin" || asked[0].Label != "bug" {
		t.Fatalf("tracker asked %+v", asked)
	}
	if !slices.Equal(data.Unassignable, []string{"GitHub"}) || !data.Filtered || data.ClearURL != "/demo/acme-pay/issues" {
		t.Errorf("unassignable %q filtered %v clear %q", data.Unassignable, data.Filtered, data.ClearURL)
	}
	if len(data.Quick) != 2 || data.Quick[0].Key != "mine" || !data.Quick[0].Active || data.Quick[0].URL != "/demo/acme-pay/issues?label=bug" ||
		data.Quick[1].URL != "/demo/acme-pay/issues?assignee=none&label=bug" {
		t.Errorf("quick views = %+v", data.Quick)
	}
	var menus []string
	for _, m := range data.Menus {
		menus = append(menus, m.Key+"="+m.Value)
	}
	if got := strings.Join(menus, " "); got != "label=bug assignee= source=" {
		t.Errorf("menus = %s", got)
	}
	if data.Menus[0].ValueTint == "" || data.Menus[0].ClearURL != "/demo/acme-pay/issues?assignee=robin" {
		t.Errorf("label menu = %+v", data.Menus[0])
	}
	if got := fmt.Sprint(data.Hidden); got != "[{label bug} {assignee robin}]" {
		t.Errorf("hidden = %s", got)
	}

	asked = nil
	reader, err := buildIssueListData(context.Background(), deps, rec, "", url.Values{"author": {"maya"}}, issueViewer{Handle: "maya"})
	if err != nil {
		t.Fatal(err)
	}
	if len(reader.Quick) != 1 || reader.Quick[0].Label != "Created by me" || !reader.Quick[0].Active || len(reader.Unassignable) != 0 {
		t.Errorf("reader quick = %+v, unassignable %q", reader.Quick, reader.Unassignable)
	}
	for _, m := range reader.Menus {
		if m.Key == "assignee" {
			t.Error("a reader got the Assignee menu")
		}
	}
	if asked[0].Author != "maya" {
		t.Errorf("reader's author filter not asked: %+v", asked[0])
	}
	visitor, _ := buildIssueListData(context.Background(), deps, rec, "", nil, issueViewer{})
	if len(visitor.Quick) != 0 || visitor.Filtered {
		t.Errorf("visitor quick = %+v filtered %v", visitor.Quick, visitor.Filtered)
	}
}

// A filtered list that shows nothing says what it looked for, and a repo
// with no issues at all is told apart from a tab with none.
func TestIssuesNoMatchWords(t *testing.T) {
	t.Parallel()
	menus := []views.IssueFilterMenu{{Key: "label", ValueTint: "--lh: 90; --lc: 0.12"}, {Key: "source", Value: "GitHub"}}
	me := issueViewer{Handle: "robin", CanWrite: true}
	for _, c := range []struct {
		q    issuesQuery
		want string
	}{
		{issuesQuery{State: "open", Label: "flaky", Assignee: "robin"}, "No open issues with [flaky] assigned to you"},
		{issuesQuery{State: "closed", Assignee: "none"}, "No closed issues without an assignee"},
		{issuesQuery{State: "all", Author: "maya", Source: "github", Q: "csrf"}, "No issues opened by maya, from GitHub, matching csrf"},
	} {
		m := issuesNoMatch(c.q, me, menus)
		got := m.Lead
		if m.Label != nil {
			got += " [" + m.Label.Name + "]"
			if m.Label.Tint == "" {
				t.Errorf("%+v: label chip has no tint", c.q)
			}
		}
		if m.Tail != "" {
			got += " " + m.Tail
		}
		if got != c.want {
			t.Errorf("%+v = %q, want %q", c.q, got, c.want)
		}
	}
}

// The issue's author edits its title and text in place where the tracker
// takes readers' writes, as a writer does; anyone else does not, and a
// tracker edited elsewhere offers no editing.
func TestIssueDetailCanEdit(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "acme", Name: "site", Visibility: registry.VisibilityPublic}
	own := issues.Source{Tracker: openOwnTracker{ownTracker{issue: connect.Issue{Key: "1", Title: "x", Body: "text", Author: "maya", State: connect.StateOpen}}},
		In: connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}}
	deps := issuePageDeps{Trackers: fakeTrackers{own}, Now: time.Now()}
	for _, c := range []struct {
		viewer issueViewer
		want   bool
	}{
		{issueViewer{Handle: "maya"}, true},
		{issueViewer{Handle: "robin", CanWrite: true}, true},
		{issueViewer{Handle: "theo"}, false},
		{issueViewer{}, false},
	} {
		data, err := buildIssueDetailData(context.Background(), deps, rec, "", "I1", c.viewer)
		if err != nil {
			t.Fatal(err)
		}
		if data.CanEdit != c.want || (c.want && data.Body != "text") {
			t.Errorf("%+v: can edit %v (body %q), want %v", c.viewer, data.CanEdit, data.Body, c.want)
		}
	}
}

// openOwnTracker is an ownTracker that takes readers' writes, as
// GitStack's does, and is public with its repo.
type openOwnTracker struct{ ownTracker }

func (openOwnTracker) OpenToReaders() bool                      { return true }
func (openOwnTracker) PublicByDefault(connect.Integration) bool { return true }

// commentedTracker is an openOwnTracker with comments it edits here.
type commentedTracker struct {
	openOwnTracker
	comments []connect.IssueComment
}

func (c commentedTracker) Get(context.Context, connect.Integration, string) (connect.Issue, []connect.IssueComment, error) {
	return c.issue, c.comments, nil
}
func (commentedTracker) EditComment(context.Context, connect.Integration, string, string, string, connect.Actor) error {
	return nil
}
func (commentedTracker) DeleteComment(context.Context, connect.Integration, string, string, connect.Actor) error {
	return nil
}

// A comment's author edits and deletes it; a writer deletes anyone's; a
// reader touches no one else's.
func TestIssueDetailCommentPermissions(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "acme", Name: "site", Visibility: registry.VisibilityPublic}
	tr := commentedTracker{openOwnTracker: openOwnTracker{ownTracker{issue: connect.Issue{Key: "1", Title: "x", Author: "maya", State: connect.StateOpen}}},
		comments: []connect.IssueComment{{ID: "01C", Author: "Maya", Body: "mine"}}}
	src := issues.Source{Tracker: tr, In: connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}}
	deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: time.Now()}
	for _, c := range []struct {
		viewer       issueViewer
		edit, delete bool
	}{
		{issueViewer{Handle: "maya"}, true, true},
		{issueViewer{Handle: "robin", CanWrite: true}, false, true},
		{issueViewer{Handle: "theo"}, false, false},
	} {
		data, err := buildIssueDetailData(context.Background(), deps, rec, "", "I1", c.viewer)
		if err != nil {
			t.Fatal(err)
		}
		cm := data.Comments[0]
		if cm.CanEdit != c.edit || cm.CanDelete != c.delete || cm.APIPath != "/api/v1/repos/acme/site/issues/I1/comments/01C" || (c.edit && cm.Body != "mine") {
			t.Errorf("%+v: comment %+v", c.viewer, cm)
		}
	}
}
