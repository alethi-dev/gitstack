package policy

import (
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// prPatchset is a patchset synced from a pull request: pushed by the
// GitStack account ulid (refs.SystemULID when the pusher has none, or is
// unknown) and the GitHub account githubID (0 when unknown).
func prPatchset(num int, kind, ulid string, githubID int64) store.Patchset {
	return store.Patchset{Num: num, Kind: kind, PushedByULID: ulid, PushedByGitHubID: githubID}
}

// prReview is a review mirrored from a pull request by GitHub user 77
// (who has no GitStack account) with patchsets.
func prReview(patchsets ...store.Patchset) *store.Review {
	return &store.Review{ReviewID: "R1", AuthorULID: refs.SystemULID, Origin: "github-pr", OriginRef: "12",
		OriginAuthor: "eve-gh", OriginAuthorID: 77, Patchsets: patchsets}
}

// TestPRPusherCannotApproveTheirPush: a writer who pushed to a
// contributor's pull request on GitHub, recorded as its patchset's pusher,
// cannot approve it; another writer can. The PR author's own pushes, made
// from a GitHub account with no GitStack account, leave every writer able
// to approve.
func TestPRPusherCannotApproveTheirPush(t *testing.T) {
	one := DefaultFile()
	one.Approvals.MinLGTMs, one.HasApprovals = 1, true
	for _, tt := range []struct {
		name  string
		rev   *store.Review
		lgtms []string
		code  string
		have  int
	}{
		{name: "the PR author's pushes leave writers able to approve",
			rev:   prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindFastForward, refs.SystemULID, 77)),
			lgtms: []string{"w1"}, have: 1},
		{name: "a writer who pushed cannot approve",
			rev:   prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindFastForward, "w1", 501)),
			lgtms: []string{"w1"}, code: CodeNoLGTM},
		{name: "another writer can",
			rev:   prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindFastForward, "w1", 501)),
			lgtms: []string{"w1", "w2"}, have: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			st, err := EvaluateApprovals(one, ApprovalInput{Repo: approvalsRepo, Review: tt.rev, LGTMs: lgtms(tt.lgtms...), ResolveUser: resolveTest}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Code != tt.code || st.LGTMs != tt.have || st.UnknownPusher {
				t.Fatalf("status = %+v; want code %q, %d LGTMs, pusher known", st, tt.code, tt.have)
			}
		})
	}
}

// TestPRUnknownPusherCountsNoLGTM: when GitStack can't tell who pushed a
// pull request's patchset (no webhook named the push, or it came from a
// GitHub account with no GitStack account that is not the PR's author),
// any writer or owner may have pushed it, so no one's LGTM counts on the
// review: it can't be approved as it stands, and only an owner's bypass
// lands it. A policy that asks for no LGTM is met all the same.
func TestPRUnknownPusherCountsNoLGTM(t *testing.T) {
	one := DefaultFile()
	one.Approvals.MinLGTMs, one.HasApprovals = 1, true
	unknown := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindForcePush, refs.SystemULID, 0))
	stranger := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindFastForward, refs.SystemULID, 9001))
	legacy := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 0))
	noBypass := one
	noBypass.Approvals.OwnersBypass = false
	for _, tt := range []struct {
		name          string
		file          File
		rev           *store.Review
		touches       bool
		code          string
		action        string
		ownerBypassed bool
	}{
		{name: "a push no webhook named", file: one, rev: unknown, code: CodeNoLGTM, action: "ask a repo owner to land it", ownerBypassed: true},
		{name: "a push by a GitHub account with no GitStack account", file: one, rev: stranger, code: CodeNoLGTM, action: "ask a repo owner to land it", ownerBypassed: true},
		{name: "a patchset synced before pushers were recorded", file: one, rev: legacy, code: CodeNoLGTM, action: "ask a repo owner to land it", ownerBypassed: true},
		{name: "an owner's LGTM on a policy file change", file: DefaultFile(), rev: unknown, touches: true, code: CodeOwnersApproval, action: "ask a repo owner to land it", ownerBypassed: true},
		{name: "owners_bypass off", file: noBypass, rev: unknown, code: CodeNoLGTM, action: "ask a site admin to land it", ownerBypassed: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			in := ApprovalInput{Repo: approvalsRepo, Review: tt.rev, LGTMs: lgtms("w1", "w2", "owner", "boss"),
				ResolveUser: resolveTest, TouchesPolicy: touches(tt.touches)}
			st, err := EvaluateApprovals(tt.file, in, nil)
			if err != nil {
				t.Fatal(err)
			}
			if st.Code != tt.code || st.LGTMs != 0 || !st.UnknownPusher || !st.Unmeetable {
				t.Fatalf("status = %+v; want code %q, no LGTM counted, unknown pusher, unmeetable", st, tt.code)
			}
			if got := st.Summary(); !strings.Contains(got, "can't tell who pushed") {
				t.Errorf("Summary = %q; want it to say the pusher is unknown", got)
			}
			if got := st.Message(); !strings.Contains(got, "can't tell who pushed") {
				t.Errorf("Message = %q; want it to say the pusher is unknown", got)
			}
			if got := st.RequiredAction(); got != tt.action {
				t.Errorf("RequiredAction = %q; want %q", got, tt.action)
			}
			// An owner still lands it past the policy, unless owners_bypass
			// is off.
			if st, _ := EvaluateApprovals(tt.file, in, &Approver{ULID: "owner"}); st.Bypassed != tt.ownerBypassed {
				t.Errorf("owner: Bypassed = %v; want %v (%+v)", st.Bypassed, tt.ownerBypassed, st)
			}
			if !tt.ownerBypassed {
				if got := st.Message(); strings.Contains(got, "repo owner") || !strings.Contains(got, "only a site admin can land it") {
					t.Errorf("Message = %q; want it to send people to a site admin, not a repo owner", got)
				}
				if st, _ := EvaluateApprovals(tt.file, in, &Approver{ULID: "owner", IsAdmin: true}); !st.Bypassed {
					t.Errorf("site admin: Bypassed = false (%+v)", st)
				}
			}
		})
	}

	none := DefaultFile()
	if st, _ := EvaluateApprovals(none, ApprovalInput{Repo: approvalsRepo, Review: unknown, ResolveUser: resolveTest}, nil); !st.Approved() {
		t.Errorf("min_lgtms 0: %+v; want approved", st)
	}
}

// TestUnknownPusherOnlyOnPRs: a native patchset the server pushed (a
// carve, a settings proposal) is not a pull request push of unknown
// origin; one in a review ejected from a pull request still is.
func TestUnknownPusherOnlyOnPRs(t *testing.T) {
	native := &store.Review{ReviewID: "R2", AuthorULID: refs.SystemULID,
		Patchsets: []store.Patchset{prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 0)}}
	if UnknownPusher(native) {
		t.Error("native review: UnknownPusher = true")
	}
	ejected := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 0), prPatchset(2, store.PatchsetKindFastForward, "w1", 0))
	ejected.Origin, ejected.OriginRef = "", ""
	if !UnknownPusher(ejected) {
		t.Error("ejected review with an unknown PR pusher: UnknownPusher = false")
	}
	rebased := prReview(prPatchset(1, store.PatchsetKindInitial, refs.SystemULID, 77), prPatchset(2, store.PatchsetKindRebase, refs.SystemULID, 0))
	if UnknownPusher(rebased) {
		t.Error("a server rebase: UnknownPusher = true")
	}
}
