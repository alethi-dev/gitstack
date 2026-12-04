package policy

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// prAccounts is a users.Store whose All lists the accounts; it counts the
// reads.
type prAccounts struct {
	users.Store
	all   []users.User
	err   error
	reads *int
}

func (s prAccounts) All(ctx context.Context) ([]users.User, error) {
	*s.reads++
	return s.all, s.err
}

// TestPRAuthorsLookup: the accounts whose linked GitHub login is the PR
// author, compared without case; never a handle that happens to match;
// nothing for a native review; one read of the accounts per PRAuthors.
func TestPRAuthorsLookup(t *testing.T) {
	reads := 0
	us := prAccounts{reads: &reads, all: []users.User{
		{ULID: "linked", Handle: "someone", GitHubLogin: "Octo-Dev"},
		{ULID: "stale", Handle: "stale", GitHubLogin: "octo-dev"},
		{ULID: "handle-only", Handle: "octo-dev"},
		{ULID: "other", Handle: "other", GitHubLogin: "other"},
	}}
	p := NewPRAuthors(us)
	pr := &store.Review{ReviewID: "R1", AuthorULID: "bot", OriginAuthor: "octo-DEV"}
	got, err := p.Lookup(context.Background(), pr)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"linked", "stale"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Lookup = %v; want %v", got, want)
	}
	if got, _ := p.Lookup(context.Background(), &store.Review{ReviewID: "R2", AuthorULID: "author"}); got != nil {
		t.Errorf("native review: Lookup = %v; want none", got)
	}
	if got, _ := p.Lookup(context.Background(), &store.Review{ReviewID: "R3", AuthorULID: "bot", OriginAuthor: "nobody"}); got != nil {
		t.Errorf("PR author with no account: Lookup = %v; want none", got)
	}
	if reads != 1 {
		t.Errorf("accounts read %d times; want once", reads)
	}
	if got, err := (*PRAuthors)(nil).Lookup(context.Background(), pr); got != nil || err != nil {
		t.Errorf("nil PRAuthors: Lookup = %v, %v; want none", got, err)
	}

	failing := NewPRAuthors(prAccounts{reads: &reads, err: errors.New("db down")})
	if _, err := failing.Lookup(context.Background(), pr); err == nil {
		t.Error("failed read: Lookup err = nil; want the error")
	}
	if got := failing.Of(t.Context(), pr); got != nil {
		t.Errorf("failed read: Of = %v; want none", got)
	}
}

// TestIsPRAuthor: the GitHub user id matches after a rename; the login
// still matches, without case, when the ids differ or none was recorded.
func TestIsPRAuthor(t *testing.T) {
	withID := &store.Review{OriginAuthor: "octo", OriginAuthorID: 42}
	noID := &store.Review{OriginAuthor: "octo"}
	for _, tt := range []struct {
		name  string
		rev   *store.Review
		id    int64
		login string
		want  bool
	}{
		{"id matches after a rename", withID, 42, "octo-renamed", true},
		{"id matches, no login linked", withID, 42, "", true},
		{"ids differ, login matches", withID, 7, "OCTO", true},
		{"no id on the user, login matches", withID, 0, "octo", true},
		{"no id recorded, login matches", noID, 42, "Octo", true},
		{"no id recorded, login differs", noID, 42, "other", false},
		{"ids differ, login differs", withID, 7, "other", false},
		{"no id recorded, user has none either", noID, 0, "", false},
		{"native review", &store.Review{AuthorULID: "u"}, 0, "", false},
		{"nil review", nil, 42, "octo", false},
	} {
		if got := IsPRAuthor(tt.rev, tt.id, tt.login); got != tt.want {
			t.Errorf("%s: IsPRAuthor = %v; want %v", tt.name, got, tt.want)
		}
	}
}

// TestPRAuthorsLookupByID: an account whose GitHub login changed since
// the PR was written is still found by its GitHub user id.
func TestPRAuthorsLookupByID(t *testing.T) {
	reads := 0
	us := prAccounts{reads: &reads, all: []users.User{
		{ULID: "renamed", Handle: "someone", GitHubID: 42, GitHubLogin: "octo-new"},
		{ULID: "other", Handle: "other", GitHubID: 7, GitHubLogin: "other"},
	}}
	got, err := NewPRAuthors(us).Lookup(context.Background(), &store.Review{ReviewID: "R1", AuthorULID: "bot", OriginAuthor: "octo", OriginAuthorID: 42})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"renamed"}; !reflect.DeepEqual(got, want) {
		t.Errorf("Lookup = %v; want %v", got, want)
	}
}

func TestReviewAuthors(t *testing.T) {
	rev := &store.Review{AuthorULID: "bot", OriginAuthor: "octo"}
	if got, want := ReviewAuthors(rev, []string{"u1", "bot", "", "u1"}), []string{"bot", "u1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("ReviewAuthors = %v; want %v", got, want)
	}
	if got := ReviewAuthors(nil, nil); got != nil {
		t.Errorf("ReviewAuthors(nil) = %v; want none", got)
	}
}

// TestEvaluateApprovalsPRAuthor: on a review mirrored from (or ejected
// from) a pull request, the accounts linked to the PR's author are its
// author for every part of the verdict: their LGTM does not count, they
// are not waited on as a requested reviewer, they cannot give the owner
// LGTM, and they are not counted as someone who could still approve.
func TestEvaluateApprovalsPRAuthor(t *testing.T) {
	withApprovals := func(a Approvals) File { f := DefaultFile(); f.Approvals = a; f.HasApprovals = true; return f }
	one := withApprovals(Approvals{MinLGTMs: 1, OwnersBypass: false})
	strict := withApprovals(Approvals{MinLGTMs: 0, RequireRequestedReviewers: true, OwnersBypass: false})
	pr := &store.Review{ReviewID: "R1", AuthorULID: "bot", OriginAuthor: "octo"}

	t.Run("PR author's LGTM does not count", func(t *testing.T) {
		in := ApprovalInput{Repo: approvalsRepo, Review: pr, LGTMs: lgtms("w1"), PRAuthors: []string{"w1"}}
		st, err := EvaluateApprovals(one, in, nil)
		if err != nil {
			t.Fatal(err)
		}
		if st.Code != CodeNoLGTM || st.LGTMs != 0 {
			t.Errorf("code %q, lgtms %d; want no_lgtm with 0", st.Code, st.LGTMs)
		}
		// Without the PR author's accounts the LGTM counts, as it did before.
		in.PRAuthors = nil
		if st, _ := EvaluateApprovals(one, in, nil); !st.Approved() || st.LGTMs != 1 {
			t.Errorf("no PR author accounts: code %q, lgtms %d; want approved with 1", st.Code, st.LGTMs)
		}
	})

	t.Run("another writer's LGTM still counts", func(t *testing.T) {
		st, _ := EvaluateApprovals(one, ApprovalInput{Repo: approvalsRepo, Review: pr, LGTMs: lgtms("w1", "w2"), PRAuthors: []string{"w1"}}, nil)
		if !st.Approved() || st.LGTMs != 1 {
			t.Errorf("code %q, lgtms %d; want approved with 1", st.Code, st.LGTMs)
		}
	})

	t.Run("PR author is not waited on", func(t *testing.T) {
		rev := *pr
		rev.ReviewerULIDs = []string{"w1", "w2"}
		st, _ := EvaluateApprovals(strict, ApprovalInput{Repo: approvalsRepo, Review: &rev, ResolveUser: resolveTest, PRAuthors: []string{"w1"}}, nil)
		if !reflect.DeepEqual(st.Waiting, []string{"dev2"}) {
			t.Errorf("waiting = %v; want [dev2]", st.Waiting)
		}
	})

	t.Run("PR author cannot give the owner LGTM", func(t *testing.T) {
		in := ApprovalInput{Repo: approvalsRepo, Review: pr, LGTMs: lgtms("owner"), TouchesPolicy: touches(true), PRAuthors: []string{"owner"}}
		st, _ := EvaluateApprovals(DefaultFile(), in, nil)
		if st.Code != CodeOwnersApproval || !st.OwnerLGTMNeeded || st.Unmeetable {
			t.Errorf("code %q, owner needed %v, unmeetable %v; want owners_approval_required, boss can still approve", st.Code, st.OwnerLGTMNeeded, st.Unmeetable)
		}
	})

	t.Run("unmeetable when only the PR author could approve", func(t *testing.T) {
		solo := &registry.Repo{OwnerULID: "owner", WriteCollabs: []string{"w1"}}
		st, _ := EvaluateApprovals(withApprovals(Approvals{MinLGTMs: 2}), ApprovalInput{Repo: solo, Review: pr, PRAuthors: []string{"w1"}}, nil)
		if !st.Unmeetable {
			t.Error("unmeetable = false; want true: only the owner is left to approve and 2 are needed")
		}
		st, _ = EvaluateApprovals(DefaultFile(), ApprovalInput{Repo: solo, Review: pr, TouchesPolicy: touches(true), PRAuthors: []string{"owner"}}, nil)
		if !st.Unmeetable {
			t.Error("owner LGTM: unmeetable = false; want true: the only owner wrote the PR")
		}
	})
}
