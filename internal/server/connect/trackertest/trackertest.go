// Package trackertest is the conformance suite every issue tracker runs
// (docs/design/2026-11-24-issue-trackers.md, Adding a tracker): the same
// cases against each connect.Tracker, over a fake of its service, as
// fakebuildkite is for Buildkite. A tracker's own tests call Run with a
// Fixture that builds the tracker and its fake.
package trackertest

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// Service is a tracker's fake service, as the suite drives and reads it.
type Service interface {
	// Add files an issue at the service in state and returns its key.
	// Each call's issue is updated after the one before it, so a list
	// newest first names them last-added first.
	Add(t *testing.T, title string, state connect.State) string
	// State reads key's state at the service.
	State(t *testing.T, key string) connect.State
	// Comments counts key's comments at the service.
	Comments(t *testing.T, key string) int
}

// Fixture is one tracker under test, with its fake service.
type Fixture struct {
	Tracker connect.Tracker
	In      connect.Integration
	Service Service
	// Missing is a well-formed key the service has no issue for.
	Missing string
	// GoodKeys are keys ValidKey must accept, BadKeys keys it must
	// refuse.
	GoodKeys, BadKeys []string
}

// Run runs every case against a fresh fixture each.
func Run(t *testing.T, newFixture func(t *testing.T) Fixture) {
	cases := []struct {
		name string
		run  func(t *testing.T, f Fixture)
	}{
		{"keys", keys},
		{"lookup a missing issue", lookupMissing},
		{"link twice", linkTwice},
		{"close an open issue, then again", closeOpen},
		{"close an already-closed issue", closeClosed},
		{"list paging", listPaging},
		{"list only keys", listOnlyKeys},
		{"pages", pages},
		{"create", create},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) { c.run(t, newFixture(t)) })
	}
}

func keys(t *testing.T, f Fixture) {
	for _, k := range f.GoodKeys {
		if !f.Tracker.ValidKey(f.In, k) {
			t.Errorf("ValidKey(%q) = false, want true", k)
		}
	}
	for _, k := range f.BadKeys {
		if f.Tracker.ValidKey(f.In, k) {
			t.Errorf("ValidKey(%q) = true, want false", k)
		}
	}
	if k := f.Service.Add(t, "a filed issue", connect.StateOpen); !f.Tracker.ValidKey(f.In, k) {
		t.Errorf("ValidKey(%q) = false for a key the service gave", k)
	}
	if !f.Tracker.ValidKey(f.In, f.Missing) {
		t.Errorf("ValidKey(%q) = false for the fixture's missing key", f.Missing)
	}
}

func lookupMissing(t *testing.T, f Fixture) {
	k := f.Service.Add(t, "present", connect.StateOpen)
	got, err := f.Tracker.Lookup(context.Background(), f.In, []string{f.Missing, k})
	if err != nil {
		t.Fatalf("Lookup with a missing key: %v, want no error", err)
	}
	if _, ok := got[f.Missing]; ok {
		t.Errorf("Lookup named the missing key %q: %+v", f.Missing, got[f.Missing])
	}
	iss, ok := got[k]
	if !ok || iss.Key != k || iss.Title != "present" || iss.State != connect.StateOpen {
		t.Errorf("Lookup(%q) = %+v, %v; want the open issue \"present\"", k, iss, ok)
	}
}

func linkTwice(t *testing.T, f Fixture) {
	k := f.Service.Add(t, "linked", connect.StateOpen)
	s := connect.Stack{Branch: "fix-login"}
	for i := range 2 {
		if err := f.Tracker.Link(context.Background(), f.In, k, s); err != nil {
			t.Fatalf("Link #%d: %v", i+1, err)
		}
	}
	if st := f.Service.State(t, k); st != connect.StateOpen {
		t.Errorf("state after Link = %q, want open: Link never changes it", st)
	}
}

func done() connect.Done {
	return connect.Done{Branch: "fix-login", Landed: []connect.LandedReview{{ReviewID: "R4", CommitSHA: "0123456789abcdef"}}}
}

func closeOpen(t *testing.T, f Fixture) {
	k := f.Service.Add(t, "to close", connect.StateOpen)
	if err := f.Tracker.Close(context.Background(), f.In, k, done()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if st := f.Service.State(t, k); st != connect.StateClosed {
		t.Fatalf("state after Close = %q, want closed", st)
	}
	n := f.Service.Comments(t, k)
	if err := f.Tracker.Close(context.Background(), f.In, k, done()); err != nil {
		t.Fatalf("second Close: %v, want success", err)
	}
	if got := f.Service.Comments(t, k); got != n {
		t.Errorf("second Close changed the comments from %d to %d", n, got)
	}
}

func closeClosed(t *testing.T, f Fixture) {
	k := f.Service.Add(t, "closed by hand", connect.StateClosed)
	if err := f.Tracker.Close(context.Background(), f.In, k, done()); err != nil {
		t.Fatalf("Close of a closed issue: %v, want success", err)
	}
	if st := f.Service.State(t, k); st != connect.StateClosed {
		t.Errorf("state = %q, want closed", st)
	}
	if n := f.Service.Comments(t, k); n != 0 {
		t.Errorf("Close of a closed issue left %d comments, want none", n)
	}
}

func listPaging(t *testing.T, f Fixture) {
	var open []string
	for _, title := range []string{"one", "two", "three", "four", "five"} {
		open = append(open, f.Service.Add(t, title, connect.StateOpen))
	}
	closed := f.Service.Add(t, "done", connect.StateClosed)
	slices.Reverse(open) // newest update first
	var got []string
	q := connect.IssueQuery{State: connect.StateOpen, Limit: 2}
	for page := 0; ; page++ {
		if page > len(open) {
			t.Fatalf("list never ended; read %v", got)
		}
		p, err := f.Tracker.List(context.Background(), f.In, q)
		if err != nil {
			t.Fatalf("List page %d: %v", page+1, err)
		}
		if len(p.Issues) > 2 {
			t.Fatalf("page %d has %d issues, over the limit of 2", page+1, len(p.Issues))
		}
		if p.Counts != nil && (p.Counts.Open != len(open) || p.Counts.Closed != 1) {
			t.Errorf("counts = %+v, want %d open and 1 closed", *p.Counts, len(open))
		}
		for _, iss := range p.Issues {
			got = append(got, iss.Key)
		}
		if p.Next == "" {
			break
		}
		q.Cursor = p.Next
	}
	if !slices.Equal(got, open) {
		t.Errorf("paged open list = %v, want %v (newest update first, each once)", got, open)
	}
	if slices.Contains(got, closed) {
		t.Errorf("open list holds the closed issue %q", closed)
	}
}

func listOnlyKeys(t *testing.T, f Fixture) {
	a := f.Service.Add(t, "a", connect.StateOpen)
	b := f.Service.Add(t, "b", connect.StateOpen)
	p, err := f.Tracker.List(context.Background(), f.In, connect.IssueQuery{OnlyKeys: true, Keys: []string{b, f.Missing}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Issues) != 1 || p.Issues[0].Key != b {
		t.Errorf("only-keys list = %+v, want just %q (not %q)", p.Issues, b, a)
	}
	p, err = f.Tracker.List(context.Background(), f.In, connect.IssueQuery{OnlyKeys: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Issues) != 0 {
		t.Errorf("only-keys list with no keys = %+v, want none", p.Issues)
	}
}

func pages(t *testing.T, f Fixture) {
	pg, ok := f.Tracker.(connect.Pages)
	if !ok {
		t.Skip("the tracker renders no pages")
	}
	ctx := context.Background()
	k := f.Service.Add(t, "rendered", connect.StateOpen)
	iss, comments, err := pg.Get(ctx, f.In, k)
	if err != nil || iss.Key != k || iss.Title != "rendered" || len(comments) != 0 {
		t.Fatalf("Get(%q) = %+v, %v, %v", k, iss, comments, err)
	}
	if _, _, err := pg.Get(ctx, f.In, f.Missing); !errors.Is(err, connect.ErrNoIssue) {
		t.Errorf("Get of the missing key = %v, want ErrNoIssue", err)
	}
	actor := connect.Actor{Handle: "alice", ULID: "01HAAAAAAAAAAAAAAAAAAAAAAA"}
	if err := pg.Comment(ctx, f.In, k, "looking into it", actor); err != nil {
		t.Fatalf("Comment: %v", err)
	}
	if n := f.Service.Comments(t, k); n != 1 {
		t.Errorf("comments after Comment = %d, want 1", n)
	}
	if _, comments, err := pg.Get(ctx, f.In, k); err != nil || len(comments) != 1 || comments[0].Body != "looking into it" {
		t.Errorf("Get after Comment = %+v, %v", comments, err)
	}
	if err := pg.SetState(ctx, f.In, k, connect.StateClosed, connect.ReasonNotPlanned, actor); err != nil {
		t.Fatalf("SetState closed: %v", err)
	}
	if st := f.Service.State(t, k); st != connect.StateClosed {
		t.Errorf("state after SetState closed = %q", st)
	}
	if err := pg.SetState(ctx, f.In, k, connect.StateOpen, "", actor); err != nil {
		t.Fatalf("SetState open: %v", err)
	}
	if st := f.Service.State(t, k); st != connect.StateOpen {
		t.Errorf("state after SetState open = %q", st)
	}
}

func create(t *testing.T, f Fixture) {
	cr, ok := f.Tracker.(connect.Creator)
	if !ok {
		t.Skip("the tracker files no issues")
	}
	ctx := context.Background()
	actor := connect.Actor{Handle: "alice", ULID: "01HAAAAAAAAAAAAAAAAAAAAAAA"}
	iss, err := cr.Create(ctx, f.In, connect.NewIssue{Title: "filed here", Body: "steps"}, actor)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if !f.Tracker.ValidKey(f.In, iss.Key) || iss.Title != "filed here" || iss.State != connect.StateOpen {
		t.Fatalf("Create = %+v, want an open issue \"filed here\" with a valid key", iss)
	}
	got, err := f.Tracker.Lookup(ctx, f.In, []string{iss.Key})
	if err != nil || got[iss.Key].Title != "filed here" {
		t.Errorf("Lookup of the filed issue = %+v, %v", got, err)
	}
	again, err := cr.Create(ctx, f.In, connect.NewIssue{Title: "and another"}, actor)
	if err != nil || again.Key == iss.Key {
		t.Errorf("second Create = %+v, %v; want a new key", again, err)
	}
}
