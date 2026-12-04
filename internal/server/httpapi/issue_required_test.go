package httpapi

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// With require_fixes a stack that names no issue is refused
// issue_required, and one that names an issue goes on; without it the
// rule is off.
func TestIssueRequiredGate(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	ctx := context.Background()
	rec, _ := f.srv.repos.Get(ctx, "root", "site")
	bob, _ := f.srv.users.ByHandle(ctx, "bob")
	on := reviewpolicy.DefaultFile()
	on.RequireFixes = true
	if lerr := f.srv.issueRequiredErr(ctx, rec, reviewpolicy.File{}, bob, "feat", "R1"); lerr != nil {
		t.Fatalf("off = %+v", lerr)
	}
	lerr := f.srv.issueRequiredErr(ctx, rec, on, bob, "feat", "R1")
	if lerr == nil || lerr.Code != CodeIssueRequired || lerr.Status != 409 {
		t.Fatalf("no issue = %+v", lerr)
	}
	if code, _, _ := f.do(t, "bob", "POST", "", `{"title":"t"}`); code != 201 {
		t.Fatal(code)
	}
	f.srv.issues.LinkFixes(ctx, *rec, "feat", []string{"I1"}, issues.Pusher{})
	if lerr := f.srv.issueRequiredErr(ctx, rec, on, bob, "feat", "R1"); lerr != nil {
		t.Fatalf("a stack naming I1 = %+v", lerr)
	}
	if lerr := f.srv.issueRequiredErr(ctx, rec, on, bob, "other", "R2"); lerr == nil {
		t.Fatal("another stack passed on feat's link")
	}
}

// The owner bypass covers the issue rule as it covers approvals: a repo
// owner under owners_bypass (the default) lands a stack that names no
// issue, a site admin always does, and with owners_bypass = false an
// owner who is not a site admin is refused like anyone. Automerge (no
// lander) never bypasses.
func TestIssueRequiredOwnerBypass(t *testing.T) {
	t.Parallel()
	f := newIssuesFixture(t)
	ctx := context.Background()
	rec, _ := f.srv.repos.Get(ctx, "root", "site")
	root, _ := f.srv.users.ByHandle(ctx, "root")
	owner := &users.User{ULID: rec.OwnerULID, Handle: "root"} // the owner, not as a site admin
	on := reviewpolicy.DefaultFile()
	on.RequireFixes = true
	if lerr := f.srv.issueRequiredErr(ctx, rec, on, owner, "feat", "R1"); lerr != nil {
		t.Fatalf("owner under owners_bypass = %+v, want a land", lerr)
	}
	if lerr := f.srv.issueRequiredErr(ctx, rec, on, nil, "feat", "R1"); lerr == nil || lerr.Code != CodeIssueRequired {
		t.Fatalf("automerge = %+v, want issue_required", lerr)
	}
	strict := on
	strict.Approvals.OwnersBypass = false
	if lerr := f.srv.issueRequiredErr(ctx, rec, strict, owner, "feat", "R1"); lerr == nil || lerr.Code != CodeIssueRequired {
		t.Fatalf("owner without owners_bypass = %+v, want issue_required", lerr)
	}
	if lerr := f.srv.issueRequiredErr(ctx, rec, strict, root, "feat", "R1"); lerr != nil {
		t.Fatalf("site admin = %+v, want a land", lerr)
	}
}
