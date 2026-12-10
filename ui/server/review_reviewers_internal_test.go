package server

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestReviewersEdit: the meta row's picker is offered to whoever the
// reviewer endpoints let change the reviewers, on an open native review of
// a repo that is not archived. A writer adds; removing needs a repo owner
// (POST .../reviewers is PermWrite, DELETE is PermAdmin).
func TestReviewersEdit(t *testing.T) {
	t.Parallel()
	owner := &users.User{ULID: "01HPOWNER00000000000000000", Handle: "olive"}
	writer := &users.User{ULID: "01HPDANA000000000000000000", Handle: "dana"}
	reader := &users.User{ULID: "01HPR0WAN00000000000000000", Handle: "rowan"}
	repo := &registry.Repo{Namespace: "olive", Name: "app", OwnerULID: owner.ULID,
		WriteCollabs: []string{writer.ULID}, ReadCollabs: []string{reader.ULID}}
	open := &aggregate.Aggregate{ReviewID: "R4", Status: "open", Author: aggregate.Identity{ULID: writer.ULID}}

	got := reviewersEdit(owner, repo, open)
	if got == nil || !got.CanRemove || got.API != "/api/v1/repos/olive/app/reviews/R4" ||
		got.Candidates != "/api/v1/repos/olive/app/reviewer-candidates" || got.AuthorULID != writer.ULID {
		t.Fatalf("owner: %+v", got)
	}
	if got := reviewersEdit(writer, repo, open); got == nil || got.CanRemove {
		t.Fatalf("writer: %+v; want add only", got)
	}
	if got := reviewersEdit(reader, repo, open); got != nil {
		t.Fatalf("reader: %+v; want read-only", got)
	}
	if got := reviewersEdit(nil, repo, open); got != nil {
		t.Fatalf("signed out: %+v; want read-only", got)
	}

	landed := *open
	landed.Status = "landed"
	if got := reviewersEdit(owner, repo, &landed); got != nil {
		t.Fatalf("landed: %+v; want read-only", got)
	}
	synced := *open
	synced.Capabilities.IsPRSynced = true
	if got := reviewersEdit(owner, repo, &synced); got != nil {
		t.Fatalf("PR-synced: %+v; want read-only", got)
	}
	archived := *repo
	archived.ArchivedAt = "2026-12-01T00:00:00Z"
	if got := reviewersEdit(owner, &archived, open); got != nil {
		t.Fatalf("archived: %+v; want read-only", got)
	}
}

// TestReviewerEntries: the requested reviewers in the order they were
// asked, then whoever approved unasked or had an LGTM a new patch cleared,
// each with the one word every list shows and the title's detail.
func TestReviewerEntries(t *testing.T) {
	t.Parallel()
	id := func(h string) aggregate.Identity {
		return aggregate.Identity{ULID: "U-" + h, Handle: h}
	}
	lgtm := func(h string, ps int) aggregate.LGTM {
		return aggregate.LGTM{Reviewer: id(h), Status: "active", GrantedAtPatchset: ps}
	}
	cleared := lgtm("sam", 1)
	cleared.Status, cleared.Withdrawn, cleared.ClientKind = "withdrawn", true, "system"
	withdrawn := lgtm("lee", 2)
	withdrawn.Status, withdrawn.Withdrawn = "withdrawn", true
	agent := lgtm("bo", 3)
	agent.ClientKind = "agent"
	agg := &aggregate.Aggregate{
		ReviewID:  "R4",
		Status:    "open",
		Ready:     true,
		Reviewers: []aggregate.Identity{id("dana"), id("sam"), id("kai"), id("priya"), id("rosa"), id("bo")},
		Patchsets: []aggregate.Patchset{{Num: 1, Kind: "initial"}, {Num: 2, Kind: "rebase"}, {Num: 3, Kind: "fast_forward"}},
		LGTMs:     []aggregate.LGTM{lgtm("dana", 3), cleared, withdrawn, agent, lgtm("ruth", 2)},
		Comments: []aggregate.Comment{
			{CommentID: "c1", Author: id("kai")},
			{CommentID: "c2", Author: id("kai")},
			{CommentID: "c3", Author: id("kai"), Thread: aggregate.Thread{Resolved: true}},
			{CommentID: "c4", Author: id("priya"), ParentID: "c1"},
		},
		ReReviewRequests: []aggregate.ReReview{{Addressee: id("bo")}},
	}
	agg.StackReady = map[string]bool{"R4": true}
	approvers := map[string]bool{"U-dana": true, "U-sam": true, "U-kai": true, "U-priya": true, "U-bo": true, "U-ruth": true}
	type row struct{ handle, state, word, detail string }
	read := func(entries []views.ReviewerEntry) []row {
		var out []row
		for _, e := range entries {
			out = append(out, row{e.Person.Handle, e.State, e.Word, e.Detail})
		}
		return out
	}
	want := []row{
		{"dana", "lgtm", "approved", "LGTM on patch 3"},
		{"sam", "rereview", "cleared", "LGTM on patch 1, cleared by patch 3"},
		{"kai", "none", "commented", "2 open threads, no LGTM"},
		{"priya", "none", "commented", "Commented, no LGTM"},
		{"rosa", "none", "can't approve", "Can't approve this review"},
		{"bo", "lgtm", "approved", "LGTM on patch 3 from an agent, asked to look again"},
		{"ruth", "lgtm", "approved", "LGTM on patch 2, not requested"},
	}
	got := reviewerEntries(agg, approvers)
	if !slices.Equal(read(got), want) {
		t.Fatalf("entries:\n got %q\nwant %q", read(got), want)
	}
	if !got[4].CantApprove || got[0].CantApprove || !got[0].Requested || got[6].Requested {
		t.Errorf("flags: %+v", got)
	}

	// A draft's reviewers have not been told: waiting reads queued.
	draft := *agg
	draft.Ready = false
	draft.Reviewers = []aggregate.Identity{id("jonas")}
	draft.LGTMs, draft.Comments = nil, nil
	approvers["U-jonas"] = true
	if got := read(reviewerEntries(&draft, approvers)); !slices.Equal(got, []row{{"jonas", "none", "queued", "Notified when R4 is ready"}}) {
		t.Errorf("draft = %q", got)
	}
	// With no repo record to say who can approve, no one is struck.
	if got := reviewerEntries(&draft, nil); got[0].Word != "queued" {
		t.Errorf("unknown approvers = %+v", got)
	}
}

// TestReviewerSuggestions: who commented on the review, then on the rest of
// its stack, once each, leaving out the author and the requested.
func TestReviewerSuggestions(t *testing.T) {
	t.Parallel()
	id := func(h string) aggregate.Identity { return aggregate.Identity{ULID: "U-" + h, Handle: h} }
	agg := &aggregate.Aggregate{
		ReviewID:     "R4",
		Author:       id("olive"),
		Reviewers:    []aggregate.Identity{id("dana")},
		Comments:     []aggregate.Comment{{Author: id("olive")}, {Author: id("kai")}, {Author: id("dana")}, {Author: id("kai")}},
		StackThreads: []aggregate.StackThread{{ReviewID: "R3", Author: id("lin")}, {ReviewID: "R3", Author: id("kai")}},
	}
	got := reviewerSuggestions(agg)
	want := []views.ReviewerSuggestion{{ULID: "U-kai", Reason: "Commented on R4"}, {ULID: "U-lin", Reason: "Commented on R3"}}
	if !slices.Equal(got, want) {
		t.Errorf("suggestions = %+v", got)
	}
}
