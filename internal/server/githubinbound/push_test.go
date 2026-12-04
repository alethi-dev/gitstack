package githubinbound_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

func TestReceiverDispatchesPushToBranchSync(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	type call struct{ ns, name, ref, after string }
	var got *call
	r.WithBranchSync(func(_ context.Context, ns, name, ref, after string) {
		got = &call{ns, name, ref, after}
	})
	body := `{"ref":"refs/heads/main","after":"abc123","deleted":false,"repository":{"id":42}}`
	status, err := r.Handle(context.Background(), "push", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if got == nil {
		t.Fatal("branchSync not called for a branch push")
	}
	if got.ns != "acme" || got.name != "site" || got.ref != "refs/heads/main" || got.after != "abc123" {
		t.Fatalf("branchSync got %+v", *got)
	}
}

func TestReceiverIgnoresBranchDeletionPush(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	called := false
	r.WithBranchSync(func(context.Context, string, string, string, string) { called = true })
	body := `{"ref":"refs/heads/feature","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`
	status, err := r.Handle(context.Background(), "push", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	if called {
		t.Fatal("branchSync should not fire on a branch deletion")
	}
}

// A tag push goes to the tag sync, never the branch sync: a create with
// the object GitHub's tag names, a delete with the zero object.
func TestReceiverDispatchesTagPushToTagSync(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	for _, tc := range []struct {
		name, body, after string
	}{
		{"create", `{"ref":"refs/tags/v1","after":"abc123","deleted":false,"repository":{"id":42}}`, "abc123"},
		{"delete", `{"ref":"refs/tags/v1","before":"abc123","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`, "0000000000000000000000000000000000000000"},
		// The bot's own push is the echo of GitStack's tag; the hook tells
		// it apart by the object, so it still runs.
		{"own echo", `{"ref":"refs/tags/v1","after":"abc123","deleted":false,"repository":{"id":42},"sender":{"login":"gitstack[bot]"}}`, "abc123"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
			r.WithOwnPushes("gitstack[bot]", func(context.Context, string, string, string, string) bool { return true })
			branch := false
			r.WithBranchSync(func(context.Context, string, string, string, string) { branch = true })
			var got []string
			r.WithTagSync(func(_ context.Context, ns, name, tag, after string) {
				got = append(got, ns+"/"+name, tag, after)
			})
			status, err := r.Handle(context.Background(), "push", []byte(tc.body), sign("topsecret", tc.body))
			if err != nil || status != 200 {
				t.Fatalf("status=%d err=%v", status, err)
			}
			if branch {
				t.Fatal("branchSync fired for a tag push")
			}
			if len(got) != 3 || got[0] != "acme/site" || got[1] != "v1" || got[2] != tc.after {
				t.Fatalf("tagSync got %v; want [acme/site v1 %s]", got, tc.after)
			}
		})
	}
}

// deletionPayload is a GitHub push delivery for a deleted branch: GitHub sends
// deleted=true, after=zero, and before=the tip the branch had when it went.
const deletionPayload = `{"ref":"refs/heads/feature","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`

func TestReceiverDispatchesBranchDeletionToBranchDelete(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	type call struct{ ns, name, ref, before string }
	var got []call
	r.WithBranchDelete(func(_ context.Context, ns, name, ref, before string) {
		got = append(got, call{ns, name, ref, before})
	})
	synced := false
	r.WithBranchSync(func(context.Context, string, string, string, string) { synced = true })

	status, err := r.Handle(context.Background(), "push", []byte(deletionPayload), sign("topsecret", deletionPayload))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	want := call{"acme", "site", "refs/heads/feature", "1111111111111111111111111111111111111111"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("branchDelete calls = %+v; want exactly [%+v]", got, want)
	}
	if synced {
		t.Fatal("branchSync fired for a deletion; it only follows pushes that add commits")
	}
}

// TestReceiverDropsDeletionsItCannotFollow: a deletion is only handed on when
// it names a branch and carries the tip GitHub deleted, because that tip is
// the forge-side compare-and-delete's expected value. A push for an unmirrored
// repo is dropped as every other event is.
func TestReceiverDropsDeletionsItCannotFollow(t *testing.T) {
	tests := []struct {
		name    string
		payload string
		resolve bool
	}{
		{
			name:    "tag deletion",
			payload: `{"ref":"refs/tags/v1","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`,
			resolve: true,
		},
		{
			name:    "no before sha",
			payload: `{"ref":"refs/heads/feature","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`,
			resolve: true,
		},
		{
			name:    "zero before sha",
			payload: `{"ref":"refs/heads/feature","before":"0000000000000000000000000000000000000000","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42}}`,
			resolve: true,
		},
		{
			name:    "unmirrored repo",
			payload: deletionPayload,
			resolve: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", tc.resolve }
			r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
			called := false
			r.WithBranchDelete(func(context.Context, string, string, string, string) { called = true })
			status, err := r.Handle(context.Background(), "push", []byte(tc.payload), sign("topsecret", tc.payload))
			if err != nil || status != 200 {
				t.Fatalf("status=%d err=%v; want 200, nil", status, err)
			}
			if called {
				t.Fatal("branchDelete fired; want the deletion dropped")
			}
		})
	}
}

// ownPushReceiver is a receiver that knows the server's App pushes as
// gitstack-test[bot] and records what reaches its branch hooks and which
// pushes it asked about. echo answers whether the forge already matches.
func ownPushReceiver(echo bool) (r *githubinbound.Receiver, synced, deleted *[]string, asked *[]string) {
	resolve := func(context.Context, int64, int64) (string, string, bool) { return "acme", "site", true }
	r = githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	synced, deleted, asked = &[]string{}, &[]string{}, &[]string{}
	r.WithBranchSync(func(_ context.Context, _, _, ref, after string) { *synced = append(*synced, ref+"@"+after) })
	r.WithBranchDelete(func(_ context.Context, _, _, ref, _ string) { *deleted = append(*deleted, ref) })
	r.WithOwnPushes("gitstack-test[bot]", func(_ context.Context, ns, name, ref, after string) bool {
		*asked = append(*asked, ns+"/"+name+" "+ref+"@"+after)
		return echo
	})
	return r, synced, deleted, asked
}

func handlePush(t *testing.T, r *githubinbound.Receiver, body string) {
	t.Helper()
	status, err := r.Handle(context.Background(), "push", []byte(body), sign("topsecret", body))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
}

const (
	ownPush     = `{"ref":"refs/heads/main","after":"abc123","repository":{"id":42},"sender":{"login":"gitstack-test[bot]","type":"Bot"}}`
	ownDeletion = `{"ref":"refs/heads/feature","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42},"sender":{"login":"gitstack-test[bot]","type":"Bot"}}`
)

// The echo of GitStack's own mirror push (a land, a resync, a mirrored
// branch delete) reaches neither branch hook: the forge already has it.
func TestReceiverSkipsEchoOfOwnPush(t *testing.T) {
	r, synced, deleted, asked := ownPushReceiver(true)
	handlePush(t, r, ownPush)
	handlePush(t, r, ownDeletion)
	if len(*synced) != 0 || len(*deleted) != 0 {
		t.Fatalf("own echoes reached the hooks: synced %v deleted %v", *synced, *deleted)
	}
	want := []string{"acme/site refs/heads/main@abc123", "acme/site refs/heads/feature@0000000000000000000000000000000000000000"}
	if len(*asked) != 2 || (*asked)[0] != want[0] || (*asked)[1] != want[1] {
		t.Errorf("asked %v; want %v", *asked, want)
	}
}

// A push the App made that the forge does not have yet (a pull request
// merged from GitStack with the App's token) is still synced.
func TestReceiverSyncsOwnPushTheForgeLacks(t *testing.T) {
	r, synced, deleted, _ := ownPushReceiver(false)
	handlePush(t, r, ownPush)
	handlePush(t, r, ownDeletion)
	if len(*synced) != 1 || (*synced)[0] != "refs/heads/main@abc123" || len(*deleted) != 1 {
		t.Fatalf("synced %v deleted %v; want both handled", *synced, *deleted)
	}
}

// A push by a person or by another App (a CMS) is handled as always,
// without asking whether it is an echo.
func TestReceiverSyncsOtherSenders(t *testing.T) {
	for _, sender := range []string{
		`{"login":"grindlemire","type":"User"}`,
		`{"login":"decap-cms[bot]","type":"Bot"}`,
		`{"login":"gitstack-test","type":"User"}`,
	} {
		r, synced, deleted, asked := ownPushReceiver(true)
		handlePush(t, r, `{"ref":"refs/heads/main","after":"abc123","repository":{"id":42},"sender":`+sender+`}`)
		handlePush(t, r, `{"ref":"refs/heads/feature","before":"1111111111111111111111111111111111111111","after":"0000000000000000000000000000000000000000","deleted":true,"repository":{"id":42},"sender":`+sender+`}`)
		if len(*synced) != 1 || len(*deleted) != 1 || len(*asked) != 0 {
			t.Errorf("sender %s: synced %v deleted %v asked %v; want both handled, nothing asked", sender, *synced, *deleted, *asked)
		}
	}
}
