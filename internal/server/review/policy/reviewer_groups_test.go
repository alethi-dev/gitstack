package policy

import (
	"reflect"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// TestReviewersGroupRequests: under reviewers(), each requested group is
// one more reviewer, met by an LGTM from any one member who can approve;
// a group the policy no longer defines, or one only the author or readers
// are in, is skipped.
func TestReviewersGroupRequests(t *testing.T) {
	script := `SEC = group("dev2", "dev3", name = "security")
SOLO = group("author", "reader", name = "solo")
def review(r):
    return [reviewers()]
`
	f := fileWith(t, "", script)
	if f.Invalid != nil {
		t.Fatal(f.Invalid)
	}
	for _, tt := range []struct {
		name    string
		groups  []string
		people  []string
		lgtms   map[string]projection.LGTM
		waiting []string
	}{
		{name: "security waits", groups: []string{"policy:security"}, waiting: []string{"security"}},
		{name: "one member meets it", groups: []string{"policy:security"}, lgtms: lgtms("w3")},
		{name: "a withdrawn LGTM meets nothing", groups: []string{"policy:security"}, lgtms: lgtms("-w3"), waiting: []string{"security"}},
		{name: "owners waits", groups: []string{"owners"}, waiting: []string{"owners"}},
		{name: "an owner meets owners", groups: []string{"owners"}, lgtms: lgtms("boss")},
		{name: "a person and their group: one LGTM meets both", groups: []string{"policy:security"}, people: []string{"w2"}, lgtms: lgtms("w2")},
		{name: "a group the policy no longer defines is skipped", groups: []string{"policy:gone"}},
		{name: "a group no one can meet is skipped", groups: []string{"policy:solo"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rev := &store.Review{ReviewID: "R1", AuthorULID: "author", ReviewerULIDs: tt.people, ReviewerGroups: tt.groups}
			in := ApprovalInput{Repo: approvalsRepo, Review: rev, LGTMs: tt.lgtms, ResolveUser: resolveTest, TouchesPolicy: touches(false)}
			got, err := EvaluateApprovals(f, scripted(f, in, true), nil)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Waiting, tt.waiting) || got.Approved() != (len(tt.waiting) == 0) {
				t.Fatalf("waiting = %v (approved %v), want %v", got.Waiting, got.Approved(), tt.waiting)
			}
		})
	}
}

func TestGroupRequestsAndQueue(t *testing.T) {
	gin := GroupsInput{Repo: approvalsRepo, Resolve: resolveTest}
	if g := ReviewerGroups(gin); len(g) != 1 || g[0].Key != "owners" || !reflect.DeepEqual(g[0].Members, []string{"owner", "boss"}) {
		t.Fatalf("groups = %+v", g)
	}
	rev := &store.Review{ReviewerGroups: []string{"owners"}}
	authors := []string{"author"}
	if !WaitsOnMember(gin, rev, nil, authors, "boss") || WaitsOnMember(gin, rev, nil, authors, "w1") {
		t.Fatal("owners' request should wait on boss and not on a writer")
	}
	// Met by the owner: it leaves boss's queue.
	if WaitsOnMember(gin, rev, lgtms("owner"), authors, "boss") {
		t.Fatal("a met request still waits on its other members")
	}
	reqs := GroupRequests(gin, rev, lgtms("owner"), authors)
	if len(reqs) != 1 || reqs[0].MetBy != "owner" {
		t.Fatalf("requests = %+v", reqs)
	}
	// A content patchset withdrew the LGTM: back in the queue.
	if !WaitsOnMember(gin, rev, lgtms("-owner"), authors, "boss") {
		t.Fatal("a cleared request should wait again")
	}
}
