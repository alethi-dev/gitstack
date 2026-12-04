package gitstackissues_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/issueevents"
)

// TestEventsRecordEachChange drives an issue through every change the
// timeline shows and checks the history it leaves: one event per change
// that changed something, in order, by whom.
func TestEventsRecordEachChange(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	rec := newRepo(t, sqlDB)
	c := &clock{at: time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)}
	tr := gitstackissues.New(sqlDB, sqlDB, team, "").WithClock(c.now)
	in := connect.Integration{ID: "01INT000000000000000000000", Kind: gitstackissues.Kind, Repo: rec, Settings: map[string]string{"prefixes": "I"}}
	al := connect.Actor{Handle: "alice", ULID: alice.ULID}
	bo := connect.Actor{Handle: "bob", ULID: bob.ULID}

	iss, err := tr.Create(ctx, in, connect.NewIssue{Title: "Flaky login", Labels: []string{"bug"}}, al)
	if err != nil {
		t.Fatal(err)
	}
	key := iss.Key
	title := "Login flakes on retry"
	steps := []func() error{
		// Adding bug again changes nothing and records nothing.
		func() error {
			_, err := tr.Edit(ctx, in, key, connect.IssueEdit{AddLabels: []string{"bug", "auth"}, RemoveLabels: []string{"nope"}}, bo)
			return err
		},
		func() error {
			_, err := tr.Edit(ctx, in, key, connect.IssueEdit{AddAssignees: []string{"bob"}}, bo)
			return err
		},
		func() error { _, err := tr.Edit(ctx, in, key, connect.IssueEdit{Title: &title}, al); return err },
		// The same title again is no change.
		func() error { _, err := tr.Edit(ctx, in, key, connect.IssueEdit{Title: &title}, al); return err },
		func() error { return tr.Comment(ctx, in, key, "seen it", bo) },
		func() error { return tr.SetState(ctx, in, key, connect.StateClosed, connect.ReasonNotPlanned, bo) },
		// A second close with the same reason records nothing.
		func() error { return tr.SetState(ctx, in, key, connect.StateClosed, connect.ReasonNotPlanned, bo) },
		func() error { return tr.SetState(ctx, in, key, connect.StateOpen, "", al) },
		func() error { return tr.CloseAsDuplicate(ctx, in, key, in.ID+"/9", al) },
		func() error { return tr.SetState(ctx, in, key, connect.StateOpen, "", al) },
		func() error {
			return tr.Close(ctx, in, key, connect.Done{Branch: "fix-login", By: al,
				Landed: []connect.LandedReview{{ReviewID: "R19", CommitSHA: "abc"}}})
		},
		// Closing a closed issue by a stack is left alone.
		func() error { return tr.Close(ctx, in, key, connect.Done{Branch: "other", By: al}) },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
	}

	events, err := issueevents.List(ctx, db.New(sqlDB), in.ID, key)
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		kind, actor string
		check       func(issueevents.Data) bool
	}
	wants := []want{
		{issueevents.Labeled, alice.ULID, func(d issueevents.Data) bool { return slices.Equal(d.Added, []string{"bug"}) }},
		{issueevents.Labeled, bob.ULID, func(d issueevents.Data) bool { return slices.Equal(d.Added, []string{"auth"}) && len(d.Removed) == 0 }},
		{issueevents.Assigned, bob.ULID, func(d issueevents.Data) bool { return slices.Equal(d.Added, []string{bob.ULID}) }},
		{issueevents.Retitled, alice.ULID, func(d issueevents.Data) bool { return d.From == "Flaky login" && d.To == title }},
		{issueevents.Commented, bob.ULID, func(d issueevents.Data) bool { return d.Comment != "" }},
		{issueevents.Closed, bob.ULID, func(d issueevents.Data) bool { return d.Reason == connect.ReasonNotPlanned }},
		{issueevents.Reopened, alice.ULID, func(issueevents.Data) bool { return true }},
		{issueevents.Closed, alice.ULID, func(d issueevents.Data) bool {
			return d.Reason == connect.ReasonDuplicate && d.DuplicateOf == in.ID+"/9"
		}},
		{issueevents.Reopened, alice.ULID, func(issueevents.Data) bool { return true }},
		{issueevents.Closed, alice.ULID, func(d issueevents.Data) bool {
			return d.Branch == "fix-login" && slices.Equal(d.Reviews, []string{"R19"})
		}},
	}
	if len(events) != len(wants) {
		for _, e := range events {
			t.Logf("%s by %s: %+v", e.Kind, e.ActorID, e.Data)
		}
		t.Fatalf("got %d events, want %d", len(events), len(wants))
	}
	for i, w := range wants {
		e := events[i]
		if e.Kind != w.kind || e.ActorID != w.actor || !w.check(e.Data) || e.Key != key || e.IntegrationID != in.ID {
			t.Errorf("event %d = %s by %s %+v, want %s by %s", i, e.Kind, e.ActorID, e.Data, w.kind, w.actor)
		}
		if i > 0 && !e.At.After(events[i-1].At) {
			t.Errorf("event %d at %v is not after %v", i, e.At, events[i-1].At)
		}
	}
}
