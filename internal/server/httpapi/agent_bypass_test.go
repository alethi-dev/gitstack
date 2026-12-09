package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// agentToken mints an agent's token (gs login --agent) on u's account.
func (f *approvalFixture) agentToken(t *testing.T, u users.User) string {
	t.Helper()
	token := u.Handle + "-agent-token"
	id, _ := ulid.New()
	if err := f.srv.devices.Create(context.Background(), devices.Device{
		ULID: id, UserULID: u.ULID, Name: u.Handle + "-agent",
		TokenHash: auth.HashToken(token), CreatedAt: u.CreatedAt, Agent: true,
	}); err != nil {
		t.Fatal(err)
	}
	return token
}

// agentReview is f.review whose patchset author's agent pushed.
func (f *approvalFixture) agentReview(t *testing.T, author users.User) string {
	t.Helper()
	id := f.review(t, author)
	rev, v, err := storetest.LoadReview(context.Background(), f.bare, id)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rev.Patchsets {
		rev.Patchsets[i].PushedByULID, rev.Patchsets[i].PushedByAgent = author.ULID, true
	}
	if _, err := storetest.SaveReview(context.Background(), f.bare, rev, v); err != nil {
		t.Fatal(err)
	}
	return id
}

// An owner's agent lands past the policy as its owner does, unless the
// policy.star sets AGENTS_BYPASS = False; then only its person's own
// LGTM, under self = True, lets it land.
func TestLandAgentsBypass(t *testing.T) {
	t.Parallel()
	const reqs = "lgtms(1, by = HUMANS, self = True)"

	t.Run("default", func(t *testing.T) {
		t.Parallel()
		f := newApprovalFixture(t, star(reqs))
		id := f.agentReview(t, f.alice)
		if status, ref := f.land(t, id, f.agentToken(t, f.alice)); status != http.StatusOK {
			t.Fatalf("owner's agent, AGENTS_BYPASS unset: %d %+v; want the owner bypass", status, ref)
		}
	})

	t.Run("AGENTS_BYPASS = False", func(t *testing.T) {
		t.Parallel()
		f := newApprovalFixture(t, "AGENTS_BYPASS = False\n\n"+star(reqs))
		agent := f.agentToken(t, f.alice)
		id := f.agentReview(t, f.alice)
		if status, ref := f.land(t, id, agent); status != http.StatusConflict || ref.Code != "no_lgtm" {
			t.Fatalf("owner's agent, unapproved: %d %+v; want 409 no_lgtm", status, ref)
		}
		// The agent's own LGTM is its account's, never its person's.
		if st := f.post(t, "/reviews/"+id+"/submit", agent, `{"verdict":"lgtm"}`); st != http.StatusOK {
			t.Fatalf("agent's LGTM = %d", st)
		}
		if status, ref := f.land(t, id, agent); status != http.StatusConflict || ref.Code != "no_lgtm" {
			t.Fatalf("owner's agent, its own LGTM: %d %+v; want 409 no_lgtm", status, ref)
		}
		if st := f.post(t, "/reviews/"+id+"/submit", aliceToken, `{"verdict":"lgtm"}`); st != http.StatusOK {
			t.Fatalf("person's LGTM = %d", st)
		}
		if status, ref := f.land(t, id, agent); status != http.StatusOK {
			t.Fatalf("owner's agent after its person approved: %d %+v; want it to land", status, ref)
		}
	})

	t.Run("the person still bypasses", func(t *testing.T) {
		t.Parallel()
		f := newApprovalFixture(t, "AGENTS_BYPASS = False\n\n"+star(reqs))
		id := f.agentReview(t, f.alice)
		if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
			t.Fatalf("owner, AGENTS_BYPASS = False: %d %+v; want the owner bypass", status, ref)
		}
	})
}

// skip_checks is an owner's override; with AGENTS_BYPASS = False an
// owner's agent can't use it.
func TestLandAgentSkipChecks(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		policy   string
		person   bool
		wantCode string
	}{
		{"agent, default", star(`check("ci")`), false, ""},
		{"agent, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n\n" + star(`check("ci")`), false, codeAgentCannotSkipChecks},
		{"person, AGENTS_BYPASS = False", "AGENTS_BYPASS = False\n\n" + star(`check("ci")`), true, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newApprovalFixture(t, tt.policy)
			token := aliceToken
			if !tt.person {
				token = f.agentToken(t, f.alice)
			}
			id := f.agentReview(t, f.alice)
			status, ref := f.landWith(t, id, token, `{"skip_checks":true}`)
			if tt.wantCode == "" && status != http.StatusOK {
				t.Fatalf("skip_checks = %d %+v; want it to land", status, ref)
			}
			if tt.wantCode != "" && (status != http.StatusForbidden || ref.Code != tt.wantCode) {
				t.Fatalf("skip_checks = %d %+v; want 403 %s", status, ref, tt.wantCode)
			}
			if tt.wantCode != "" {
				if rev, _, err := storetest.LoadReview(context.Background(), f.bare, id); err != nil || rev.Status != store.StatusOpen {
					t.Fatalf("after the refusal: %v %v; want it open", rev.Status, err)
				}
			}
		})
	}
}

// The only owner's waiver on their own policy change is theirs, not their
// agent's, under AGENTS_BYPASS = False: the agent's land is refused for
// the owner LGTM no one can give, and its stack row offers no sole-owner
// land; the owner's own land goes through.
func TestLandSoleOwnerPolicyChangeAgent(t *testing.T) {
	t.Parallel()
	needsOwnersBypass(t)
	f := newApprovalFixture(t, "AGENTS_BYPASS = False\n"+starStrict("lgtms(1)"))
	agent := f.agentToken(t, f.alice)
	id := f.policyReview(t, f.alice)
	if status := f.post(t, "/reviews/"+id+"/submit", bobToken, `{"verdict":"lgtm","ops":[]}`); status != http.StatusOK {
		t.Fatalf("a writer's LGTM = %d; want 200", status)
	}
	if a := f.manifestApproval(t, "policy-"+id, agent); a.SoleOwnerFix {
		t.Errorf("the agent's view: %+v; want no sole_owner_fix", a)
	}
	if status, ref := f.land(t, id, agent); status != http.StatusConflict || ref.Code != "owners_approval_required" {
		t.Fatalf("the owner's agent lands the policy change = %d %+v; want 409 owners_approval_required", status, ref)
	}
	if status, ref := f.land(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("the only owner lands their policy change = %d %+v; want 200", status, ref)
	}
}
