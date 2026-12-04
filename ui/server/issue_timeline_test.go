package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// builtinTracker is an ownTracker that keeps its own history, as
// GitStack's does.
type builtinTracker struct{ ownTracker }

func (builtinTracker) DefaultPrefixes() []string { return []string{"I"} }

// The issue page interleaves the comments with the issue's events by time,
// in words: who labeled, assigned, retitled, linked, closed and reopened
// it, and the stack that landed and closed it.
func TestIssueTimelineInterleavesEvents(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	in := connect.Integration{ID: "01GS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": "I"}}
	tr := builtinTracker{ownTracker{issue: connect.Issue{Key: "1", Title: "Login drops the token", State: connect.StateOpen,
		Labels: []connect.Label{{Name: "bug", Color: "d73a4a"}}}}}
	comments := []connect.IssueComment{
		{ID: "c1", Author: "robin", Body: "Reproduced.", CreatedAt: t0.Add(2 * time.Hour)},
		{ID: "c2", Author: "priya", Body: "Thanks.", CreatedAt: t0.Add(5 * time.Hour)},
	}
	src := issues.Source{Tracker: commentingTracker{tr, comments}, In: in}
	events := []issueevents.Event{
		{Kind: issueevents.Labeled, ActorID: "P", Data: issueevents.Data{Added: []string{"bug", "auth"}}, At: t0.Add(time.Hour)},
		{Kind: issueevents.Commented, ActorID: "R", Data: issueevents.Data{Comment: "c1"}, At: t0.Add(2 * time.Hour)},
		{Kind: issueevents.Assigned, ActorID: "R", Data: issueevents.Data{Added: []string{"R"}}, At: t0.Add(3 * time.Hour)},
		{Kind: issueevents.Linked, ActorID: "R", Data: issueevents.Data{Branch: "add-auth", Review: "R24"}, At: t0.Add(4 * time.Hour)},
		{Kind: issueevents.Retitled, ActorID: "P", Data: issueevents.Data{From: "Login", To: "Login drops the token"}, At: t0.Add(6 * time.Hour)},
		{Kind: issueevents.Closed, ActorID: "P", Data: issueevents.Data{Reason: connect.ReasonDuplicate, DuplicateOf: "01GS/1"}, At: t0.Add(7 * time.Hour)},
		{Kind: issueevents.Reopened, ActorID: "P", At: t0.Add(8 * time.Hour)},
		{Kind: issueevents.Closed, ActorID: "R", Data: issueevents.Data{Reason: connect.ReasonCompleted, Branch: "add-auth", Reviews: []string{"R23", "R24"}}, At: t0.Add(9 * time.Hour)},
	}
	deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: t0.Add(10 * time.Hour),
		History: func(context.Context, registry.Repo, issues.Source, string) ([]issueevents.Event, []issues.LinkedStack) {
			return events, nil
		},
		People: func(_ context.Context, ids []string) map[string]views.IssuePerson {
			out := map[string]views.IssuePerson{}
			for _, id := range ids {
				out[id] = views.IssuePerson{Handle: map[string]string{"P": "priya", "R": "robin"}[id]}
			}
			return out
		},
	}
	data, err := buildIssueDetailData(context.Background(), deps, rec, "", "I1", issueViewer{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, it := range data.Timeline() {
		if it.Comment != nil {
			got = append(got, "comment "+it.Comment.Author)
			continue
		}
		e := it.Event
		line := e.Kind + " " + e.Actor
		switch e.Kind {
		case views.IssueEventLabeled:
			for _, l := range e.Added {
				line += " +" + l.Name
				if l.Name == "bug" && l.Tint == "" {
					t.Errorf("bug has no color")
				}
			}
		case views.IssueEventAssigned:
			if e.Self {
				line += " self"
			}
		case views.IssueEventLinked:
			line += " " + e.Branch + " " + e.Review.Ref
		case views.IssueEventClosed:
			line += " " + e.Reason
			if e.DuplicateOf != nil {
				line += " " + e.DuplicateOf.Ref
			}
		case views.IssueEventLanded:
			line += e.Review.Ref + " " + e.Review.URL
		}
		got = append(got, strings.TrimSpace(line))
	}
	want := []string{
		"labeled priya +bug +auth",
		"comment robin",
		"assigned robin self",
		"linked robin add-auth R24",
		"comment priya",
		"retitled priya",
		"closed priya duplicate I1",
		"reopened priya",
		"landed R24 /acme/site/reviews/R24",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("timeline:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// commentingTracker answers its issue with comments.
type commentingTracker struct {
	builtinTracker
	comments []connect.IssueComment
}

func (c commentingTracker) Get(context.Context, connect.Integration, string) (connect.Issue, []connect.IssueComment, error) {
	return c.issue, c.comments, nil
}

// A GitHub issue's timeline shows only what core knows of it: the stack
// that landed and closed it.
func TestIssueTimelineGitHubShowsClosingStack(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	reader := fakeIssueReader{issue: githubinbound.Issue{Number: 7, Title: "Bug", State: "closed"}}
	src := githubSource(rec, reader)
	closed := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: time.Now(),
		History: func(context.Context, registry.Repo, issues.Source, string) ([]issueevents.Event, []issues.LinkedStack) {
			return nil, []issues.LinkedStack{
				{Branch: "fix", State: issues.StackLanded, ReviewID: "R9", ClosedAt: closed},
				{Branch: "open-one", State: issues.StackOpen, ReviewID: "R10"},
			}
		}}
	data, err := buildIssueDetailData(context.Background(), deps, rec, "", "7", issueViewer{})
	if err != nil {
		t.Fatal(err)
	}
	if len(data.Events) != 1 || data.Events[0].Kind != views.IssueEventLanded || data.Events[0].Review.Ref != "R9" || data.Events[0].When == "" {
		t.Fatalf("events = %+v", data.Events)
	}
}

// References in an issue's text link to what they name, with the prefixes
// as they are now: renaming a prefix relinks text the render cache
// already holds.
func TestIssueTextLinksReferences(t *testing.T) {
	t.Parallel()
	rec := registry.Repo{Namespace: "acme", Name: "site"}
	body := "Same as I1, see R24 and @robin. Not `I1` or @nobody."
	page := func(prefixes string) string {
		in := connect.Integration{ID: "01GSREFS", Kind: "gitstack", Repo: rec, Settings: map[string]string{"prefixes": prefixes}}
		src := issues.Source{Tracker: builtinTracker{ownTracker{issue: connect.Issue{Key: "1", Title: "x", State: connect.StateOpen, Body: body}}}, In: in}
		deps := issuePageDeps{Trackers: fakeTrackers{src}, Now: time.Now(), Avatars: func(_ context.Context, hs []string) map[string]string {
			out := map[string]string{}
			for _, h := range hs {
				if strings.EqualFold(h, "robin") {
					out["robin"] = ""
				}
			}
			return out
		}}
		data, err := buildIssueDetailData(context.Background(), deps, rec, "", strings.Fields(prefixes)[0]+"1", issueViewer{})
		if err != nil {
			t.Fatal(err)
		}
		return data.BodyHTML
	}
	got := page("I")
	for _, want := range []string{`<a href="/acme/site/issues/I1" class="gs-ref">I1</a>`, `<a href="/acme/site/reviews/R24" class="gs-ref">R24</a>`,
		`<a href="/robin" class="gs-ref">@robin</a>`, "<code>I1</code>", "@nobody"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	// Renamed to T with I kept as an alias: I1 now links to its new name.
	if got := page("T I"); !strings.Contains(got, `<a href="/acme/site/issues/T1" class="gs-ref">I1</a>`) {
		t.Errorf("after the rename: %s", got)
	}
}
