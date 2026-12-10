package server

import (
	"slices"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/ui/views"
)

// TestReviewersEdit: the meta row's picker is offered to whoever may add a
// reviewer (write on the repo) on an open review of a repo that is not
// archived, a pull request's included. Who may take one off follows the
// reviewers endpoint: a repo admin always, the author unless the review's
// policy returns reviewers().
func TestReviewersEdit(t *testing.T) {
	t.Parallel()
	owner := &users.User{ULID: "01HPOWNER00000000000000000", Handle: "olive"}
	writer := &users.User{ULID: "01HPDANA000000000000000000", Handle: "dana"}
	other := &users.User{ULID: "01HPKAI0000000000000000000", Handle: "kai"}
	reader := &users.User{ULID: "01HPR0WAN00000000000000000", Handle: "rowan"}
	repo := &registry.Repo{Namespace: "olive", Name: "app", OwnerULID: owner.ULID,
		WriteCollabs: []string{writer.ULID, other.ULID}, ReadCollabs: []string{reader.ULID}}
	open := &aggregate.Aggregate{ReviewID: "R4", Status: "open", Author: aggregate.Identity{ULID: writer.ULID}}

	got := reviewersEdit(owner, repo, open, 3)
	if got == nil || got.RemoveLock != "" || got.API != "/api/v1/repos/olive/app/reviews/R4" ||
		got.Candidates != "/api/v1/repos/olive/app/reviewer-candidates" || got.AuthorULID != writer.ULID ||
		got.ResetAPI != "/api/v1/repos/olive/app/reviews/R4/reviewer-overrides" || !got.Scoped {
		t.Fatalf("owner: %+v", got)
	}
	if got := reviewersEdit(writer, repo, open, 1); got == nil || got.RemoveLock != "" || got.Scoped {
		t.Fatalf("author, one review: %+v; want removal, no scope", got)
	}
	if got := reviewersEdit(other, repo, open, 1); got == nil || got.RemoveLock != lockWriter {
		t.Fatalf("writer: %+v; want add only", got)
	}
	policy := *open
	policy.PolicyReviewers = true
	if got := reviewersEdit(writer, repo, &policy, 1); got == nil || got.RemoveLock != lockPolicyAuthor {
		t.Fatalf("author under policy reviewers: %+v", got)
	}
	if got := reviewersEdit(other, repo, &policy, 1); got == nil || got.RemoveLock != lockPolicy {
		t.Fatalf("writer under policy reviewers: %+v", got)
	}
	if got := reviewersEdit(owner, repo, &policy, 1); got == nil || got.RemoveLock != "" {
		t.Fatalf("owner under policy reviewers: %+v", got)
	}
	if got := reviewersEdit(reader, repo, open, 1); got != nil {
		t.Fatalf("reader: %+v; want read-only", got)
	}
	if got := reviewersEdit(nil, repo, open, 1); got != nil {
		t.Fatalf("signed out: %+v; want read-only", got)
	}

	landed := *open
	landed.Status = "landed"
	if got := reviewersEdit(owner, repo, &landed, 1); got != nil {
		t.Fatalf("landed: %+v; want read-only", got)
	}
	synced := *open
	synced.Capabilities.IsPRSynced = true
	if got := reviewersEdit(owner, repo, &synced, 3); got == nil || got.Scoped {
		t.Fatalf("PR-synced: %+v; want editable, without a scope", got)
	}
	archived := *repo
	archived.ArchivedAt = "2026-12-01T00:00:00Z"
	if got := reviewersEdit(owner, &archived, open, 1); got != nil {
		t.Fatalf("archived: %+v; want read-only", got)
	}
}

// TestReviewerEntries: the server's reviewer states (people, then groups,
// then LGTM holders unasked) in the words every list shows, with the
// title's detail, the GitHub mark, this review's own tag and the lock.
func TestReviewerEntries(t *testing.T) {
	t.Parallel()
	id := func(h string) *aggregate.Identity {
		return &aggregate.Identity{ULID: "U-" + h, Handle: h}
	}
	p := func(h, state string) aggregate.ReviewerState {
		return aggregate.ReviewerState{Key: "U-" + h, Kind: "person", Person: id(h), Requested: true, State: state, Source: "gitstack"}
	}
	dana := p("dana", "approved")
	dana.LGTMPatchset = 3
	sam := p("sam", "outdated")
	sam.LGTMPatchset, sam.LGTMClientKind = 1, "system"
	kai := p("kai", "commented")
	kai.OpenThreads = 2
	priya := p("priya", "commented")
	priya.Source = "github"
	rosa := p("rosa", "cannot_approve")
	bo := p("bo", "approved")
	bo.LGTMPatchset, bo.LGTMClientKind, bo.Override = 3, "agent", "add"
	lee := p("lee", "cannot_approve")
	lee.LGTMPatchset, lee.LGTMClientKind = 2, "web"
	sec := aggregate.ReviewerState{Key: "policy:security", Kind: "group", Requested: true, State: "approved",
		Group: &aggregate.ReviewerGroup{Key: "policy:security", Name: "security", Size: 3}, MetBy: id("hal"), LGTMPatchset: 2, Source: "gitstack"}
	owners := aggregate.ReviewerState{Key: "owners", Kind: "group", Requested: true, State: "waiting",
		Group: &aggregate.ReviewerGroup{Key: "owners", Name: "owners", Size: 1}, Source: "gitstack"}
	ruth := p("ruth", "approved")
	ruth.Requested, ruth.LGTMPatchset = false, 2
	agg := &aggregate.Aggregate{
		ReviewID:         "R4",
		Status:           "open",
		Ready:            true,
		Patchsets:        []aggregate.Patchset{{Num: 1, Kind: "initial"}, {Num: 2, Kind: "rebase"}, {Num: 3, Kind: "fast_forward"}},
		ReviewerStates:   []aggregate.ReviewerState{dana, sam, kai, priya, rosa, bo, lee, sec, owners, ruth},
		ReReviewRequests: []aggregate.ReReview{{Addressee: *id("bo")}},
	}
	agg.StackReady = map[string]bool{"R4": true}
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
		{"sam", "rereview", "outdated", "LGTM on patch 1; patch 3 changed the code"},
		{"kai", "none", "commented", "2 open threads, no LGTM"},
		{"priya", "none", "commented", "Commented, no LGTM, requested on GitHub"},
		{"rosa", "none", "can't approve", "Can't approve this review"},
		{"bo", "lgtm", "approved", "LGTM on patch 3 from an agent, asked to look again"},
		{"lee", "noted", "can't approve", "LGTM on patch 2, not counted"},
		{"security", "lgtm", "approved", "Met by hal, LGTM on patch 2"},
		{"owners", "none", "waiting", "Any 1 of 1 person in owners"},
		{"ruth", "lgtm", "approved", "LGTM on patch 2, not requested"},
	}
	edit := &views.ReviewersEdit{RemoveLock: lockWriter}
	got := reviewerEntries(agg, edit)
	if !slices.Equal(read(got), want) {
		t.Fatalf("entries:\n got %q\nwant %q", read(got), want)
	}
	if !got[4].CantApprove || got[0].CantApprove || !got[0].Requested || got[9].Requested {
		t.Errorf("flags: %+v", got)
	}
	if got[0].Lock != lockWriter || got[3].Lock != lockGitHub || !got[3].GitHub || got[9].Lock != "" {
		t.Errorf("locks: %q %q %q", got[0].Lock, got[3].Lock, got[9].Lock)
	}
	if got[5].Tag != "only here" || got[0].Tag != "" {
		t.Errorf("tags: %q %q", got[5].Tag, got[0].Tag)
	}
	if !got[7].Group || got[7].GroupSize != 3 || got[7].Key != "policy:security" {
		t.Errorf("group: %+v", got[7])
	}
	// A viewer with nothing to edit sees no locks.
	if got := reviewerEntries(agg, nil); got[0].Lock != "" {
		t.Errorf("read-only lock = %q", got[0].Lock)
	}

	// A draft's reviewers have not been told: waiting reads queued.
	draft := *agg
	draft.Ready = false
	draft.ReviewerStates = []aggregate.ReviewerState{p("jonas", "waiting")}
	if got := read(reviewerEntries(&draft, nil)); !slices.Equal(got, []row{{"jonas", "none", "queued", "Notified when R4 is ready"}}) {
		t.Errorf("draft = %q", got)
	}
}
