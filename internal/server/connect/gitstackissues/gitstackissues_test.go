package gitstackissues_test

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/connect/trackertest"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

// people is a fixed set of accounts.
type people map[string]*users.User

func (p people) ByULIDs(_ context.Context, ids []string) (map[string]*users.User, error) {
	out := map[string]*users.User{}
	for _, id := range ids {
		if u, ok := p[id]; ok {
			out[id] = u
		}
	}
	return out, nil
}

func (p people) ByHandle(_ context.Context, h string) (*users.User, bool) {
	for _, u := range p {
		if u.Handle == h {
			return u, true
		}
	}
	return nil, false
}

var (
	alice = &users.User{ULID: "01HAAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice"}
	bob   = &users.User{ULID: "01HBBBBBBBBBBBBBBBBBBBBBBB", Handle: "bob", GitHubAvatarURL: "https://avatars.example/bob"}
	team  = people{alice.ULID: alice, bob.ULID: bob}
)

// clock moves a millisecond on each read, so each write is newer than the
// one before.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(time.Millisecond)
	return c.at
}

func newRepo(t *testing.T, sqlDB *sql.DB) registry.Repo {
	t.Helper()
	rec := registry.Repo{ID: "01REPO00000000000000000000", Namespace: "acme", Name: "web"}
	if err := db.New(sqlDB).InsertRepo(context.Background(), db.InsertRepoParams{
		ID: rec.ID, Namespace: rec.Namespace, Name: rec.Name, OwnerULID: alice.ULID, CreatedAt: "t", Visibility: "public", DefaultBranch: "main",
	}); err != nil {
		t.Fatal(err)
	}
	return rec
}

func newTracker(t *testing.T) (*gitstackissues.Tracker, connect.Integration) {
	sqlDB := dbtest.Open(t)
	rec := newRepo(t, sqlDB)
	c := &clock{at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	tr := gitstackissues.New(sqlDB, sqlDB, team, "https://gitstack.test").WithClock(c.now)
	in := connect.Integration{ID: "01INT000000000000000000000", Kind: gitstackissues.Kind, Repo: rec, Settings: map[string]string{"prefixes": "I"}}
	return tr, in
}

// service is the tracker's own tables, driven through the tracker.
type service struct {
	tr *gitstackissues.Tracker
	in connect.Integration
}

func (s service) Add(t *testing.T, title string, state connect.State) string {
	t.Helper()
	ctx := context.Background()
	iss, err := s.tr.Create(ctx, s.in, connect.NewIssue{Title: title}, connect.Actor{Handle: "alice", ULID: alice.ULID})
	if err != nil {
		t.Fatal(err)
	}
	if state == connect.StateClosed {
		if err := s.tr.SetState(ctx, s.in, iss.Key, connect.StateClosed, connect.ReasonCompleted, connect.Actor{ULID: alice.ULID}); err != nil {
			t.Fatal(err)
		}
	}
	return iss.Key
}

func (s service) State(t *testing.T, key string) connect.State {
	t.Helper()
	iss, _, err := s.tr.Get(context.Background(), s.in, key)
	if err != nil {
		t.Fatal(err)
	}
	return iss.State
}

func (s service) Comments(t *testing.T, key string) int {
	t.Helper()
	_, cs, err := s.tr.Get(context.Background(), s.in, key)
	if err != nil {
		t.Fatal(err)
	}
	return len(cs)
}

func TestConformance(t *testing.T) {
	trackertest.Run(t, func(t *testing.T) trackertest.Fixture {
		tr, in := newTracker(t)
		return trackertest.Fixture{
			Tracker: tr, In: in, Service: service{tr, in}, Missing: "999",
			GoodKeys: []string{"1", "12", "4096"}, BadKeys: []string{"", "0", "012", "-1", "I12", "12a", "#12"},
		}
	})
}

// TestCreateLabelsAssigneesAndClose files an issue with labels and an
// assignee, edits both, comments, closes it as a stack would and reopens
// it.
func TestCreateLabelsAssigneesAndClose(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	actor := connect.Actor{Handle: "alice", ULID: alice.ULID}
	iss, err := tr.Create(ctx, in, connect.NewIssue{Title: "Flaky login", Body: "it fails", Labels: []string{"bug", "bug", " "}, Assignees: []string{"bob"}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if iss.Key != "1" || iss.Author != "alice" || len(iss.Labels) != 1 || iss.Labels[0].Name != "bug" || iss.Labels[0].Color != "d73a4a" ||
		len(iss.Assignees) != 1 || iss.Assignees[0] != "bob" || iss.URL != "https://gitstack.test/acme/web/issues/I1" {
		t.Fatalf("created %+v", iss)
	}
	if _, err := tr.Create(ctx, in, connect.NewIssue{Title: "x", Assignees: []string{"nobody"}}, actor); !errors.As(err, new(*gitstackissues.UnknownAccountError)) {
		t.Errorf("create assigning nobody = %v, want UnknownAccountError", err)
	}
	if _, err := tr.Create(ctx, in, connect.NewIssue{Title: "x"}, connect.Actor{}); !errors.Is(err, gitstackissues.ErrNoActor) {
		t.Errorf("create with no actor = %v", err)
	}
	title := "Login fails on Safari"
	got, err := tr.Edit(ctx, in, "1", connect.IssueEdit{Title: &title, AddLabels: []string{"safari"}, RemoveLabels: []string{"bug"},
		AddAssignees: []string{"alice"}, RemoveAssignees: []string{"bob"}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != title || len(got.Labels) != 1 || got.Labels[0].Name != "safari" || len(got.Assignees) != 1 || got.Assignees[0] != "alice" {
		t.Fatalf("edited %+v", got)
	}
	labels, err := tr.Labels(ctx, in)
	if err != nil || len(labels) != 2 {
		t.Errorf("repo labels = %+v, %v; want bug and safari", labels, err)
	}
	p, err := tr.List(ctx, in, connect.IssueQuery{Label: "SAFARI"})
	if err != nil || len(p.Issues) != 1 || p.Issues[0].Key != "1" {
		t.Errorf("label filter = %+v, %v", p.Issues, err)
	}
	if err := tr.Comment(ctx, in, "1", "on it", connect.Actor{ULID: bob.ULID}); err != nil {
		t.Fatal(err)
	}
	if p, _ := tr.List(ctx, in, connect.IssueQuery{}); len(p.Issues) != 1 || p.Issues[0].Comments != 1 {
		t.Errorf("list comments = %+v", p.Issues)
	}
	if err := tr.Close(ctx, in, "1", connect.Done{Branch: "fix-login", By: connect.Actor{ULID: bob.ULID}}); err != nil {
		t.Fatal(err)
	}
	after, comments, err := tr.Get(ctx, in, "1")
	if err != nil || after.State != connect.StateClosed || after.Reason != connect.ReasonCompleted || after.ClosedAt.IsZero() ||
		len(comments) != 1 || comments[0].Author != "bob" || comments[0].AuthorAvatarURL != bob.GitHubAvatarURL {
		t.Errorf("closed by a stack = %+v %+v %v", after, comments, err)
	}
	if err := tr.SetState(ctx, in, "1", connect.StateOpen, "", actor); err != nil {
		t.Fatal(err)
	}
	if after, _, _ := tr.Get(ctx, in, "1"); after.State != connect.StateOpen || after.Reason != "" || !after.ClosedAt.IsZero() {
		t.Errorf("reopened = %+v", after)
	}
	if byBob, err := tr.Create(ctx, in, connect.NewIssue{Title: "by bob"}, connect.Actor{Handle: "bob", ULID: bob.ULID}); err != nil || byBob.AuthorAvatarURL != bob.GitHubAvatarURL {
		t.Errorf("bob's issue = %+v, %v; want his avatar", byBob, err)
	}
}

// A label's color is set by its name; a word that is not six hex digits
// and a label the repo lacks are refused.
func TestSetLabelColor(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	if _, err := tr.Create(ctx, in, connect.NewIssue{Title: "x", Labels: []string{"bug"}}, connect.Actor{Handle: "alice", ULID: alice.ULID}); err != nil {
		t.Fatal(err)
	}
	if err := tr.SetLabelColor(ctx, in, "bug", "#0E8A16"); err != nil {
		t.Fatal(err)
	}
	if labels, err := tr.Labels(ctx, in); err != nil || len(labels) != 1 || labels[0].Color != "0e8a16" {
		t.Errorf("labels = %+v, %v", labels, err)
	}
	if iss, _, err := tr.Get(ctx, in, "1"); err != nil || iss.Labels[0].Color != "0e8a16" {
		t.Errorf("issue labels = %+v, %v", iss.Labels, err)
	}
	if err := tr.SetLabelColor(ctx, in, "docs", "0e8a16"); !errors.Is(err, connect.ErrNoLabel) {
		t.Errorf("unknown label = %v", err)
	}
	if err := tr.SetLabelColor(ctx, in, "bug", "green!"); err == nil {
		t.Error("a word for a color was taken")
	}
}

// A label the repo first uses takes the color the create names for it (as
// a repo's other tracker colors it), whatever the case; a bad one, or
// none, leaves it the color its name picks. A label the repo has keeps
// its own.
func TestNewLabelTakesGivenColor(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	actor := connect.Actor{Handle: "alice", ULID: alice.ULID}
	iss, err := tr.Create(ctx, in, connect.NewIssue{Title: "x", Labels: []string{"later", "odd", "bug"},
		LabelColors: map[string]string{"LATER": "#FBCA04", "odd": "nope"}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, l := range iss.Labels {
		got[l.Name] = l.Color
	}
	if got["later"] != "fbca04" || got["odd"] != gitstackissues.LabelColor("odd") || got["bug"] != "d73a4a" {
		t.Fatalf("labels = %v", got)
	}
	edited, err := tr.Edit(ctx, in, iss.Key, connect.IssueEdit{RemoveLabels: []string{"later"}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	edited, err = tr.Edit(ctx, in, edited.Key, connect.IssueEdit{AddLabels: []string{"later"}, LabelColors: map[string]string{"later": "000000"}}, actor)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range edited.Labels {
		if l.Name == "later" && l.Color != "fbca04" {
			t.Errorf("an existing label's color changed to %q", l.Color)
		}
	}
}

// The list keeps an author's issues, an assignee's, or the ones no one is
// on, counting each state under the same filter; a handle with no account
// matches nothing.
func TestListFiltersAuthorAndAssignee(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	asAlice := connect.Actor{Handle: "alice", ULID: alice.ULID}
	asBob := connect.Actor{Handle: "bob", ULID: bob.ULID}
	for _, n := range []struct {
		title     string
		by        connect.Actor
		assignees []string
	}{
		{"alice's, on bob", asAlice, []string{"bob"}},
		{"alice's, no one", asAlice, nil},
		{"bob's, on both", asBob, []string{"alice", "bob"}},
	} {
		if _, err := tr.Create(ctx, in, connect.NewIssue{Title: n.title, Assignees: n.assignees}, n.by); err != nil {
			t.Fatal(err)
		}
	}
	titles := func(q connect.IssueQuery) ([]string, int) {
		t.Helper()
		p, err := tr.List(ctx, in, q)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, iss := range p.Issues {
			out = append(out, iss.Title)
		}
		return out, p.Counts.Open
	}
	for _, c := range []struct {
		q    connect.IssueQuery
		want []string
	}{
		{connect.IssueQuery{Author: "alice"}, []string{"alice's, no one", "alice's, on bob"}},
		{connect.IssueQuery{Author: "@alice"}, []string{"alice's, no one", "alice's, on bob"}},
		{connect.IssueQuery{Assignee: "bob"}, []string{"bob's, on both", "alice's, on bob"}},
		{connect.IssueQuery{Assignee: "alice", Author: "bob"}, []string{"bob's, on both"}},
		{connect.IssueQuery{Unassigned: true}, []string{"alice's, no one"}},
		{connect.IssueQuery{Assignee: "nobody"}, nil},
	} {
		got, open := titles(c.q)
		if len(got) != len(c.want) || open != len(c.want) {
			t.Errorf("%+v = %q (open %d), want %q", c.q, got, open, c.want)
			continue
		}
		for i := range got {
			if got[i] != c.want[i] {
				t.Errorf("%+v = %q, want %q", c.q, got, c.want)
			}
		}
	}
}

// An issue closes as a duplicate of another, keeping the issue it repeats
// as it was given; a reopen clears it, and SetState refuses the reason.
func TestCloseAsDuplicate(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	s := service{tr, in}
	first, dup := s.Add(t, "Conversions drift by a cent on JPY", connect.StateOpen), s.Add(t, "Partial refunds round the wrong way", connect.StateOpen)
	actor := connect.Actor{Handle: "alice", ULID: alice.ULID}
	if err := tr.SetState(ctx, in, dup, connect.StateClosed, connect.ReasonDuplicate, actor); err == nil {
		t.Error("SetState took the duplicate reason")
	}
	if err := tr.CloseAsDuplicate(ctx, in, dup, "", actor); err == nil {
		t.Error("a duplicate of nothing closed")
	}
	if err := tr.CloseAsDuplicate(ctx, in, dup, in.ID+"/"+first, actor); err != nil {
		t.Fatal(err)
	}
	got, _, err := tr.Get(ctx, in, dup)
	if err != nil || got.State != connect.StateClosed || got.Reason != connect.ReasonDuplicate || got.DuplicateOf != in.ID+"/"+first {
		t.Fatalf("closed as duplicate = %+v, %v", got, err)
	}
	p, _ := tr.List(ctx, in, connect.IssueQuery{State: connect.StateClosed})
	if len(p.Issues) != 1 || p.Issues[0].DuplicateOf != in.ID+"/"+first {
		t.Errorf("list = %+v", p.Issues)
	}
	if err := tr.SetState(ctx, in, dup, connect.StateOpen, "", actor); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := tr.Get(ctx, in, dup); got.Reason != "" || got.DuplicateOf != "" {
		t.Errorf("reopened = %+v", got)
	}
	if err := tr.CloseAsDuplicate(ctx, in, "99", in.ID+"/"+first, actor); !errors.Is(err, connect.ErrNoIssue) {
		t.Errorf("missing issue = %v", err)
	}
}

// A comment is edited, reading as edited after, and deleted, leaving the
// issue and its count; a comment the issue lacks is ErrNoComment.
func TestEditAndDeleteComment(t *testing.T) {
	ctx := context.Background()
	tr, in := newTracker(t)
	key := service{tr, in}.Add(t, "Flaky login", connect.StateOpen)
	actor := connect.Actor{Handle: "bob", ULID: bob.ULID}
	if err := tr.Comment(ctx, in, key, "on it", actor); err != nil {
		t.Fatal(err)
	}
	_, cs, _ := tr.Get(ctx, in, key)
	if len(cs) != 1 || cs[0].Edited {
		t.Fatalf("comments = %+v", cs)
	}
	if err := tr.EditComment(ctx, in, key, cs[0].ID, "on it, today", actor); err != nil {
		t.Fatal(err)
	}
	if _, cs, _ := tr.Get(ctx, in, key); cs[0].Body != "on it, today" || !cs[0].Edited {
		t.Errorf("edited = %+v", cs)
	}
	if err := tr.EditComment(ctx, in, key, "nope", "x", actor); !errors.Is(err, connect.ErrNoComment) {
		t.Errorf("edit a missing comment = %v", err)
	}
	if err := tr.DeleteComment(ctx, in, key, cs[0].ID, actor); err != nil {
		t.Fatal(err)
	}
	iss, cs2, _ := tr.Get(ctx, in, key)
	p, _ := tr.List(ctx, in, connect.IssueQuery{})
	if len(cs2) != 0 || iss.Comments != 0 || p.Issues[0].Comments != 0 {
		t.Errorf("after delete: %d comments, count %d, list count %d", len(cs2), iss.Comments, p.Issues[0].Comments)
	}
	if err := tr.DeleteComment(ctx, in, key, cs[0].ID, actor); !errors.Is(err, connect.ErrNoComment) {
		t.Errorf("delete twice = %v", err)
	}
}
