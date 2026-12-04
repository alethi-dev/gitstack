package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// TestMaterializeRecordsPusher: each patchset synced from a pull request
// records who pushed it, when the webhook that reported the push names it
// and its head is the one fetched: the GitHub account, and the GitStack
// account linked to it (the server's when there is none). A push no
// webhook vouches for (the poller's, or one whose head moved on before the
// fetch) records no pusher, and a later webhook for exactly that push
// fills it in.
func TestMaterializeRecordsPusher(t *testing.T) {
	f := prFixture(t, 31)
	ctx := context.Background()
	f.m.cb.SetAccounts(testAccounts{{ULID: "01WES", Handle: "wes", GitHubID: 501, GitHubLogin: "wes-gh"}})
	f.st.pullRequests[0].AuthorLogin, f.st.pullRequests[0].AuthorID = "eve-gh", 77
	sync := func(push *gitserver.PullRequestPush) *store.Review {
		t.Helper()
		if _, err := f.m.prs.MaterializePR(ctx, registeredID("acme", "app"), 31, push); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 31)
		rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
		if err != nil {
			t.Fatalf("load review: %v", err)
		}
		return rev
	}
	advance := func(file, parent string) string {
		t.Helper()
		head := commitInBare(t, f.source, "refs/pull/31/head", file, file+"\n", parent)
		f.st.setPRHead("acme", "app", 31, head)
		return head
	}
	check := func(rev *store.Review, num int, ulid string, githubID int64) {
		t.Helper()
		if len(rev.Patchsets) < num {
			t.Fatalf("%d patchsets; want at least %d", len(rev.Patchsets), num)
		}
		if ps := rev.Patchsets[num-1]; ps.PushedByULID != ulid || ps.PushedByGitHubID != githubID {
			t.Fatalf("patchset %d pushed by %q (GitHub %d); want %q (%d)", num, ps.PushedByULID, ps.PushedByGitHubID, ulid, githubID)
		}
	}

	// Opened by its author, who has no GitStack account.
	rev := sync(&gitserver.PullRequestPush{SenderID: 77, Opened: true, After: f.head})
	check(rev, 1, refs.SystemULID, 77)

	// wes, a writer, pushes into the pull request on GitHub.
	h2 := advance("wes.txt", f.head)
	check(sync(&gitserver.PullRequestPush{SenderID: 501, Before: f.head, After: h2}), 2, "01WES", 501)

	// Two pushes land before the first one's webhook is handled: the head
	// fetched is not the one it reports, so the patchset has no pusher,
	// and the second push's webhook (from h3, not from h2) can't name it.
	h3 := advance("three.txt", h2)
	h4 := advance("four.txt", h3)
	rev = sync(&gitserver.PullRequestPush{SenderID: 77, Before: h2, After: h3})
	check(rev, 3, refs.SystemULID, 0)
	rev = sync(&gitserver.PullRequestPush{SenderID: 77, Before: h3, After: h4})
	if len(rev.Patchsets) != 3 {
		t.Fatalf("%d patchsets after the second webhook; want 3", len(rev.Patchsets))
	}
	check(rev, 3, refs.SystemULID, 0)

	// The poller syncs a push before its webhook is handled; the webhook
	// then names its pusher.
	h5 := advance("five.txt", h4)
	check(sync(nil), 4, refs.SystemULID, 0)
	rev = sync(&gitserver.PullRequestPush{SenderID: 501, Before: h4, After: h5})
	check(rev, 4, "01WES", 501)
	if len(rev.Patchsets) != 4 {
		t.Fatalf("%d patchsets; want 4", len(rev.Patchsets))
	}

	// A webhook never rewrites a pusher already recorded.
	check(sync(&gitserver.PullRequestPush{SenderID: 77, Before: h4, After: h5}), 4, "01WES", 501)
}

// TestMaterializeFirstHeadNeedsTheOpenedEvent: a pull request first seen
// on a later push (opened before GitStack watched it) may carry anyone's
// earlier pushes, so its first patchset records no pusher.
func TestMaterializeFirstHeadNeedsTheOpenedEvent(t *testing.T) {
	f := prFixture(t, 32)
	ctx := context.Background()
	f.m.cb.SetAccounts(testAccounts{{ULID: "01WES", Handle: "wes", GitHubID: 501}})
	if _, err := f.m.prs.MaterializePR(ctx, registeredID("acme", "app"), 32,
		&gitserver.PullRequestPush{SenderID: 501, Before: f.base, After: f.head}); err != nil {
		t.Fatalf("materialize: %v", err)
	}
	pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 32)
	rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	if ps := rev.Patchsets[0]; ps.PushedByULID != refs.SystemULID || ps.PushedByGitHubID != 0 {
		t.Fatalf("first patchset pushed by %q (GitHub %d); want no pusher", ps.PushedByULID, ps.PushedByGitHubID)
	}
}

// TestMaterializeNamesAnEarlierPatchsetsPusher: the poller syncs two
// pushes before either webhook is handled; each webhook, handled once the
// head has moved past its push, still names the pusher of the patchset
// whose exact move it reports.
func TestMaterializeNamesAnEarlierPatchsetsPusher(t *testing.T) {
	f := prFixture(t, 33)
	ctx := context.Background()
	f.m.cb.SetAccounts(testAccounts{{ULID: "01WES", Handle: "wes", GitHubID: 501, GitHubLogin: "wes-gh"}})
	f.st.pullRequests[0].AuthorLogin, f.st.pullRequests[0].AuthorID = "eve-gh", 77
	sync := func(push *gitserver.PullRequestPush) *store.Review {
		t.Helper()
		if _, err := f.m.prs.MaterializePR(ctx, registeredID("acme", "app"), 33, push); err != nil {
			t.Fatalf("materialize: %v", err)
		}
		pr, _, _ := f.st.GetPullRequest(ctx, "acme", "app", 33)
		rev, _, err := storetest.LoadReview(ctx, f.bare, pr.ReviewID)
		if err != nil {
			t.Fatalf("load review: %v", err)
		}
		return rev
	}
	advance := func(file, parent string) string {
		t.Helper()
		head := commitInBare(t, f.source, "refs/pull/33/head", file, file+"\n", parent)
		f.st.setPRHead("acme", "app", 33, head)
		return head
	}
	check := func(rev *store.Review, num int, ulid string, githubID int64) {
		t.Helper()
		if len(rev.Patchsets) != 3 {
			t.Fatalf("%d patchsets; want 3", len(rev.Patchsets))
		}
		if ps := rev.Patchsets[num-1]; ps.PushedByULID != ulid || ps.PushedByGitHubID != githubID {
			t.Fatalf("patchset %d pushed by %q (GitHub %d); want %q (%d)", num, ps.PushedByULID, ps.PushedByGitHubID, ulid, githubID)
		}
	}

	sync(&gitserver.PullRequestPush{SenderID: 77, Opened: true, After: f.head})
	h2 := advance("wes.txt", f.head)
	sync(nil)
	h3 := advance("three.txt", h2)
	rev := sync(nil)
	check(rev, 2, refs.SystemULID, 0)
	check(rev, 3, refs.SystemULID, 0)

	rev = sync(&gitserver.PullRequestPush{SenderID: 501, Before: f.head, After: h2})
	check(rev, 2, "01WES", 501)
	check(rev, 3, refs.SystemULID, 0)

	rev = sync(&gitserver.PullRequestPush{SenderID: 77, Before: h2, After: h3})
	check(rev, 3, refs.SystemULID, 77)
	check(rev, 2, "01WES", 501)
}
