package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

// A GitHub push to a branch whose name starts with "@" is never synced or
// followed onto the forge: the name collides with a lane key.
func TestReceiverIgnoresLaneShapedBranches(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	called := false
	r.WithBranchSync(func(context.Context, string, string, string, string) { called = true })
	body := `{"ref":"refs/heads/@01HPABCDEFGHJKMNPQRSTVWXYZ/fix","after":"abc123","deleted":false,"repository":{"id":42}}`
	if status, err := r.Handle(context.Background(), "push", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if called {
		t.Fatal("an @-branch push was synced")
	}
}

// A GitHub push to a gh-pr/<n> branch is never synced onto the forge: only
// the materializer writes the forge's pull request branches.
func TestReceiverIgnoresPullRequestBranches(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	called := false
	r.WithBranchSync(func(context.Context, string, string, string, string) { called = true })
	body := `{"ref":"refs/heads/gh-pr/3","after":"abc123","deleted":false,"repository":{"id":42}}`
	if status, err := r.Handle(context.Background(), "push", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if called {
		t.Fatal("a gh-pr/ branch push was synced")
	}
}
