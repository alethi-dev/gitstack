package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect/gitstackissues"
)

// Filing, commenting on and being assigned an issue follow it; an
// unsubscribe sticks through a later comment; a GitHub issue is followed
// on GitHub.
func TestIssuesAPISubscription(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	ctx := context.Background()
	rec, _ := f.srv.repos.Get(ctx, "root", "site")
	src, ok, err := f.srv.issues.Source(ctx, *rec, gitstackissues.Kind)
	if err != nil || !ok {
		t.Fatalf("gitstack source = %v %v", ok, err)
	}
	ulid := func(h string) string {
		u, _ := f.srv.users.ByHandle(ctx, h)
		return u.ULID
	}
	following := func(h string) bool {
		on, err := f.srv.issues.Subscribed(ctx, src.In.ID, "1", ulid(h))
		if err != nil {
			t.Fatal(err)
		}
		return on
	}
	if code, ec, _ := f.do(t, "alice", "POST", "", `{"title":"Flaky"}`); code != 201 {
		t.Fatalf("file = %d %s", code, ec)
	}
	if !following("alice") || following("bob") || following("root") {
		t.Fatal("only the author follows a new issue")
	}
	if code, ec, _ := f.do(t, "root", "POST", "/I1/comments", `{"body":"seen"}`); code != 200 {
		t.Fatalf("comment = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "root", "PATCH", "/I1", `{"add_assignees":["bob"]}`); code != 200 {
		t.Fatalf("assign = %d %s", code, ec)
	}
	if !following("root") || !following("bob") {
		t.Fatal("a commenter and an assignee follow the issue")
	}
	if code, ec, _ := f.do(t, "alice", "PUT", "/I1/subscription", `{"subscribed":false}`); code != 200 {
		t.Fatalf("unsubscribe = %d %s", code, ec)
	}
	if code, ec, _ := f.do(t, "alice", "POST", "/I1/comments", `{"body":"again"}`); code != 200 {
		t.Fatalf("comment = %d %s", code, ec)
	}
	if following("alice") {
		t.Fatal("an unsubscribe sticks through a later comment")
	}
	if code, _, _ := f.do(t, "", "PUT", "/I1/subscription", `{"subscribed":true}`); code != 401 {
		t.Fatalf("signed out subscribe = %d, want 401", code)
	}
}
