package server

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// The assignee picker offers everyone who can write to the repo, however
// they got it: its owner, its collaborators, and on an org's repo every
// member of the org. Readers and accounts outside the org are left out.
func TestIssueTagChoicesOfferOrgMembers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	members := registry.NewOrgMemberPostgresStore(sqlDB)
	id := map[string]string{}
	for _, h := range []string{"owner", "collab", "member", "reader", "outsider"} {
		id[h], _ = ulid.New()
		if err := us.Add(ctx, users.User{ULID: id[h], Handle: h, CreatedAt: "2026-11-24T00:00:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.NewOrgNamespacePostgresStore(sqlDB).Add(ctx, registry.OrgNamespace{Handle: "acme", GitHubOwner: "acme", CreatedByULID: id["owner"], CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := members.Upsert(ctx, registry.OrgMember{OrgHandle: "acme", UserULID: id["member"], Role: registry.OrgRoleMember, CreatedAt: "t"}); err != nil {
		t.Fatal(err)
	}
	s := &Server{opts: Options{Users: us, OrgMembers: members}}
	rec := registry.Repo{Namespace: "acme", Name: "web", OwnerULID: id["owner"], WriteCollabs: []string{id["collab"]}, ReadCollabs: []string{id["reader"]}}
	_, people := s.issueTagChoices(ctx, rec, issues.Source{Tracker: noTagTracker{}})
	var got []string
	for _, p := range people {
		got = append(got, p.Handle)
	}
	want := []string{"collab", "member", "owner"}
	if len(got) != len(want) {
		t.Fatalf("assignable = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("assignable = %v, want %v", got, want)
		}
	}
}

// noTagTracker is a tracker with no labels to offer.
type noTagTracker struct{ connect.Tracker }

// listTracker is a tracker that lists labels but edits none (GitHub's).
type listTracker struct {
	connect.Tracker
	labels []connect.Label
}

func (l listTracker) Labels(context.Context, connect.Integration) ([]connect.Label, error) {
	return l.labels, nil
}

// The label picker offers the tracker's own labels and then the labels of
// the repo's other trackers it lacks, in their colors, by name.
func TestIssueTagChoicesOfferOtherTrackersLabels(t *testing.T) {
	t.Parallel()
	own := issues.Source{Tracker: paintTracker{colors: map[string]string{"bug": "d73a4a"}}, In: connect.Integration{ID: "01GS"}}
	gh := issues.Source{Tracker: listTracker{labels: []connect.Label{{Name: "Bug", Color: "000000"}, {Name: "later", Color: "fbca04"}}}, In: connect.Integration{ID: "01GH"}}
	s := &Server{opts: Options{IssueTrackers: fakeTrackers{own, gh}}}
	labels, _ := s.issueTagChoices(context.Background(), registry.Repo{Namespace: "acme", Name: "web"}, own)
	if len(labels) != 2 || labels[0].Name != "bug" || labels[0].Tint != labelTint("d73a4a") || labels[1].Name != "later" || labels[1].Tint != labelTint("fbca04") {
		t.Fatalf("labels = %+v", labels)
	}
}
