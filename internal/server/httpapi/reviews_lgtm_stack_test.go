package httpapi

import (
	"context"
	"reflect"
	"strconv"
	"testing"

	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

// lgtmStackFixture opens a six-review stack on branch "stack": R1 bob's
// with two patchsets, R2 bob's that eve already LGTM'd, R3 eve's, R4 bob's
// abandoned, R5 bob's change to .gitstack/policy.toml, and R6 bob's.
func lgtmStackFixture(t *testing.T) *approvalFixture {
	t.Helper()
	f := newApprovalFixture(t, "")
	authors := []users.User{f.bob, f.bob, f.eve, f.bob, f.bob, f.bob}
	parent := f.base
	var rows []manifest.ManifestRow
	for i, author := range authors {
		id := "R" + strconv.Itoa(i+1)
		var tip string
		if id == "R5" {
			tip = commitGitstackFile(t, f.bare, parent, "policy.toml", "[approvals]\nmin_lgtms = 1\n")
		} else {
			tip = commitFile(t, f.bare, parent, id+".txt", id+"\n")
		}
		r := openReviewWithPatchsetTree(t, f.bare, id, "stack", i+1, parent, tip)
		r.Repo = "alice/demo"
		r.AuthorULID = author.ULID
		switch id {
		case "R1":
			ps := r.Patchsets[0]
			ps.Num, ps.Kind = 2, "rebased"
			r.Patchsets = append(r.Patchsets, ps)
		case "R4":
			r.Status = store.StatusAbandoned
		}
		if _, err := storetest.SaveReview(context.Background(), f.bare, r, ""); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, manifest.ManifestRow{ReviewID: id, TipSHA: tip})
		parent = tip
	}
	mustUpdateRef(t, f.bare, "refs/heads/stack", parent)
	writeServerManifest(t, f.bare, &manifest.Manifest{Branch: "stack", BranchTip: parent, Reviews: rows})
	seedLGTM(t, f.bare, "R2", f.eve.ULID)
	f.reviewSeq = len(authors)
	return f
}

// lgtmStackAgg is the part of a review aggregate the stack LGTM tests read.
type lgtmStackAgg struct {
	ReviewID string `json:"review_id"`
	LGTMs    []struct {
		Reviewer struct {
			Handle string `json:"handle"`
		} `json:"reviewer"`
		Status            string `json:"status"`
		GrantedAtPatchset int    `json:"granted_at_patchset"`
	} `json:"lgtms"`
	Capabilities struct {
		StackLGTMIDs []string `json:"stack_lgtm_ids"`
	} `json:"capabilities"`
	LGTMStack *struct {
		Given  []string `json:"given"`
		Failed []struct {
			ReviewID string `json:"review_id"`
		} `json:"failed"`
	} `json:"lgtm_stack"`
}

// lgtmBy is handle's active LGTM on agg's review, and the patchset it
// approved; 0 for none.
func (a lgtmStackAgg) lgtmBy(handle string) int {
	for _, l := range a.LGTMs {
		if l.Reviewer.Handle == handle && l.Status == "active" {
			return l.GrantedAtPatchset
		}
	}
	return 0
}

func TestLGTMStackGivesTheCapabilitysReviews(t *testing.T) {
	t.Parallel()
	f := lgtmStackFixture(t)
	var before lgtmStackAgg
	if code := f.do(t, "GET", "/reviews/R2", eveToken, "", &before); code != 200 {
		t.Fatalf("GET R2 = %d", code)
	}
	// eve's own R3, her LGTM'd R2, the abandoned R4 and the policy change
	// she does not own are left out.
	want := []string{"R1", "R6"}
	if !reflect.DeepEqual(before.Capabilities.StackLGTMIDs, want) {
		t.Fatalf("stack_lgtm_ids = %v; want %v", before.Capabilities.StackLGTMIDs, want)
	}

	var got lgtmStackAgg
	if code := f.do(t, "POST", "/reviews/R2/lgtm_stack", eveToken, `{}`, &got); code != 200 {
		t.Fatalf("lgtm_stack = %d; want 200", code)
	}
	if got.ReviewID != "R2" || got.LGTMStack == nil || !reflect.DeepEqual(got.LGTMStack.Given, want) || len(got.LGTMStack.Failed) != 0 {
		t.Fatalf("answer = %s %+v; want R2's aggregate, given %v and nothing failed", got.ReviewID, got.LGTMStack, want)
	}
	if len(got.Capabilities.StackLGTMIDs) != 0 {
		t.Fatalf("stack_lgtm_ids after = %v; want none left", got.Capabilities.StackLGTMIDs)
	}
	for id, ps := range map[string]int{"R1": 2, "R2": 1, "R3": 0, "R4": 0, "R5": 0, "R6": 1} {
		var agg lgtmStackAgg
		if code := f.do(t, "GET", "/reviews/"+id, aliceToken, "", &agg); code != 200 {
			t.Fatalf("GET %s = %d", id, code)
		}
		if got := agg.lgtmBy("eve"); got != ps {
			t.Errorf("%s: eve's LGTM at patchset %d; want %d (0 = none)", id, got, ps)
		}
	}

	// Nothing is left for eve; a second call says so.
	if code := f.post(t, "/reviews/R2/lgtm_stack", eveToken, `{}`); code != 409 {
		t.Fatalf("second lgtm_stack = %d; want 409 nothing_to_lgtm", code)
	}
}

func TestLGTMStackOwnerTakesThePolicyChange(t *testing.T) {
	t.Parallel()
	f := lgtmStackFixture(t)
	var got lgtmStackAgg
	if code := f.do(t, "POST", "/reviews/R6/lgtm_stack", aliceToken, `{}`, &got); code != 200 {
		t.Fatalf("owner lgtm_stack = %d; want 200", code)
	}
	if want := []string{"R1", "R2", "R3", "R5", "R6"}; got.LGTMStack == nil || !reflect.DeepEqual(got.LGTMStack.Given, want) {
		t.Fatalf("owner given %+v; want %v", got.LGTMStack, want)
	}
}

func TestLGTMStackRefusals(t *testing.T) {
	t.Parallel()
	f := lgtmStackFixture(t)
	// R1 is bob's own review, so it offers him nothing.
	if code := f.post(t, "/reviews/R1/lgtm_stack", bobToken, `{}`); code != 409 {
		t.Fatalf("author's own review = %d; want 409 nothing_to_lgtm", code)
	}
	if err := f.srv.repos.SetGrant(context.Background(), "alice", "demo", f.eve.ULID, registry.RoleRead, ""); err != nil {
		t.Fatal(err)
	}
	if code := f.post(t, "/reviews/R2/lgtm_stack", eveToken, `{}`); code != 403 {
		t.Fatalf("reader = %d; want 403", code)
	}
	var agg lgtmStackAgg
	if code := f.do(t, "GET", "/reviews/R1", aliceToken, "", &agg); code != 200 || agg.lgtmBy("eve") != 0 || agg.lgtmBy("bob") != 0 {
		t.Fatalf("a refused stack LGTM approved R1: %+v", agg.LGTMs)
	}
}
