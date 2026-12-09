package httpapi

import (
	"net/http"
	"reflect"
	"testing"
)

// A review its author approved as a person, on work their agent pushed,
// carries the author's handle as self_approved, in the stack view gs
// stack reads and on the review page's aggregate.
func TestApprovalSelfApproved(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, star("lgtms(1, by = HUMANS, self = True)"))
	id := f.agentReview(t, f.bob)
	f.writeManifest(t, id)
	if a := f.manifestApproval(t, "feat-"+id, bobToken); a.Approved || a.SelfApproved != nil {
		t.Fatalf("before bob's LGTM: %+v; want unapproved, no self-approval", a)
	}
	if st := f.post(t, "/reviews/"+id+"/submit", bobToken, `{"verdict":"lgtm"}`); st != http.StatusOK {
		t.Fatalf("bob's LGTM = %d", st)
	}
	want := []string{f.bob.Handle}
	if a := f.manifestApproval(t, "feat-"+id, aliceToken); !a.Approved || !reflect.DeepEqual(a.SelfApproved, want) {
		t.Errorf("stack view: %+v; want approved, self_approved %q", a, want)
	}
	var agg struct {
		Approval struct {
			Approved     bool     `json:"approved"`
			SelfApproved []string `json:"self_approved"`
		} `json:"approval"`
	}
	f.getJSON(t, "/api/v1/repos/alice/demo/reviews/"+id, aliceToken, &agg)
	if !agg.Approval.Approved || !reflect.DeepEqual(agg.Approval.SelfApproved, want) {
		t.Errorf("review page: %+v; want approved, self_approved %q", agg.Approval, want)
	}
}
