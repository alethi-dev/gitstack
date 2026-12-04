package githubinbound_test

import (
	"context"
	"errors"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
)

const orgMemberRemoved = `{"action":"member_removed",
  "membership":{"state":"active","role":"admin","user":{"login":"maya","id":501}},
  "organization":{"login":"acme","id":100},
  "installation":{"id":42}}`

// An organization delivery about a member reaches the org-membership hook
// with who, which org, and the role GitHub now gives them.
func TestReceiverDispatchesOrgMemberEvent(t *testing.T) {
	resolve := func(context.Context, int64, int64) (string, string, bool) {
		t.Fatal("resolve called for an organization event")
		return "", "", false
	}
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, resolve)
	var got []githubinbound.OrgMemberEvent
	r.WithOrgMembership(func(_ context.Context, ev githubinbound.OrgMemberEvent) error {
		got = append(got, ev)
		return nil
	})

	status, err := r.Handle(context.Background(), "organization", []byte(orgMemberRemoved), sign("topsecret", orgMemberRemoved))
	if err != nil || status != 200 {
		t.Fatalf("status=%d err=%v", status, err)
	}
	want := githubinbound.OrgMemberEvent{Action: "member_removed", InstallationID: 42, OrgID: 100, OrgLogin: "acme",
		UserID: 501, UserLogin: "maya", Role: "admin"}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("hook got %+v; want [%+v]", got, want)
	}

	// Other organization actions (an invitation, a rename) carry no member
	// to act on and never reach the hook.
	got = nil
	for _, body := range []string{
		`{"action":"member_invited","invitation":{"login":"x"},"organization":{"login":"acme","id":100},"installation":{"id":42}}`,
		`{"action":"renamed","organization":{"login":"acme2","id":100},"installation":{"id":42}}`,
	} {
		if status, err := r.Handle(context.Background(), "organization", []byte(body), sign("topsecret", body)); err != nil || status != 200 {
			t.Fatalf("status=%d err=%v", status, err)
		}
	}
	if len(got) != 0 {
		t.Fatalf("hook got %+v for actions with no member", got)
	}
}

// A hook that could not apply the event asks for a retry; with no hook the
// event is acked.
func TestReceiverOrgMemberEventRetriesOnError(t *testing.T) {
	r := githubinbound.NewReceiver("topsecret", &fakeStore{}, func(context.Context, int64, int64) (string, string, bool) { return "", "", false })
	if status, err := r.Process(context.Background(), "organization", []byte(orgMemberRemoved)); err != nil || status != 200 {
		t.Fatalf("no hook: status=%d err=%v", status, err)
	}
	r.WithOrgMembership(func(context.Context, githubinbound.OrgMemberEvent) error { return errors.New("db down") })
	if status, err := r.Process(context.Background(), "organization", []byte(orgMemberRemoved)); err == nil || status != 500 {
		t.Fatalf("failing hook: status=%d err=%v; want 500 and the error", status, err)
	}
}
