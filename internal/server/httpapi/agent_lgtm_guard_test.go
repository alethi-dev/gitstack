package httpapi

import (
	"net/http"
	"strings"
	"testing"
)

// lgtmAs posts an LGTM verdict on id as token: status and refusal.
func (f *approvalFixture) lgtmAs(t *testing.T, id, token string) (int, apiErrBody) {
	t.Helper()
	var out apiErrBody
	return f.do(t, "POST", "/reviews/"+id+"/submit", token, `{"verdict":"lgtm"}`, &out), out
}

// withdrawAs withdraws token's LGTM on id: status and refusal.
func (f *approvalFixture) withdrawAs(t *testing.T, id, token string) (int, apiErrBody) {
	t.Helper()
	var out apiErrBody
	return f.do(t, "POST", "/lgtms/withdraw", token, `{"review_id":"`+id+`"}`, &out), out
}

// An agent token can't approve a review its own account wrote, by a
// verdict or by a raw lgtm_given op, whoever pushed it; another account's
// agent can.
func TestAgentOwnReviewLGTM(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	bobAgent := f.agentToken(t, f.bob)
	for _, id := range []string{f.agentReview(t, f.bob), f.review(t, f.bob)} {
		status, out := f.lgtmAs(t, id, bobAgent)
		if status != http.StatusForbidden || out.Error.Code != codeAgentOwnReview {
			t.Fatalf("%s: bob's agent approves bob's review = %d %+v; want 403 %s", id, status, out.Error, codeAgentOwnReview)
		}
		if !strings.Contains(out.Error.Details["required_action"].(string), "bob") {
			t.Errorf("%s: required_action = %q; want it to name bob", id, out.Error.Details["required_action"])
		}
		var raw apiErrBody
		if status := f.do(t, "POST", "/reviews/"+id+"/submit", bobAgent, `{"ops":[{"op":"lgtm_given","patchset":1}]}`, &raw); status != http.StatusForbidden || raw.Error.Code != codeAgentOwnReview {
			t.Fatalf("%s: bob's agent's lgtm_given op = %d %+v; want 403 %s", id, status, raw.Error, codeAgentOwnReview)
		}
	}
	other := f.review(t, f.bob)
	if status, out := f.lgtmAs(t, other, f.agentToken(t, f.eve)); status != http.StatusOK {
		t.Fatalf("eve's agent approves bob's review = %d %+v; want 200", status, out.Error)
	}
}

// An agent token can't replace or withdraw its own account's person LGTM;
// the person can, and a person LGTM still replaces the agent's.
func TestAgentPersonLGTM(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, "")
	aliceAgent := f.agentToken(t, f.alice)
	id := f.review(t, f.bob)
	if status, out := f.lgtmAs(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("alice's LGTM = %d %+v", status, out.Error)
	}
	if status, out := f.lgtmAs(t, id, aliceAgent); status != http.StatusForbidden || out.Error.Code != codePersonLGTM {
		t.Fatalf("alice's agent approves over her LGTM = %d %+v; want 403 %s", status, out.Error, codePersonLGTM)
	}
	if status, out := f.withdrawAs(t, id, aliceAgent); status != http.StatusForbidden || out.Error.Code != codePersonLGTM {
		t.Fatalf("alice's agent withdraws her LGTM = %d %+v; want 403 %s", status, out.Error, codePersonLGTM)
	}
	var raw apiErrBody
	if status := f.do(t, "POST", "/reviews/"+id+"/submit", aliceAgent, `{"ops":[{"op":"lgtm_withdrawn"}]}`, &raw); status != http.StatusForbidden || raw.Error.Code != codePersonLGTM {
		t.Fatalf("alice's agent's lgtm_withdrawn op = %d %+v; want 403 %s", status, raw.Error, codePersonLGTM)
	}
	if status, out := f.lgtmAs(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("alice approves again = %d %+v; want 200", status, out.Error)
	}
	if status, out := f.withdrawAs(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("alice withdraws her own LGTM = %d %+v; want 200", status, out.Error)
	}
	if status, out := f.lgtmAs(t, id, aliceAgent); status != http.StatusOK {
		t.Fatalf("alice's agent approves once her LGTM is gone = %d %+v; want 200", status, out.Error)
	}
	if status, out := f.withdrawAs(t, id, aliceAgent); status != http.StatusOK {
		t.Fatalf("alice's agent withdraws its own LGTM = %d %+v; want 200", status, out.Error)
	}
	if status, out := f.lgtmAs(t, id, aliceAgent); status != http.StatusOK {
		t.Fatalf("alice's agent approves again = %d %+v; want 200", status, out.Error)
	}
	if status, out := f.lgtmAs(t, id, aliceToken); status != http.StatusOK {
		t.Fatalf("alice's LGTM over her agent's = %d %+v; want 200", status, out.Error)
	}
}
