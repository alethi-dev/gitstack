package review

import (
	"errors"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/render"
)

func TestApprovalSubmitErr(t *testing.T) {
	for _, tt := range []struct {
		name, body string
		want       []string
	}{
		{"min lgtms", `{"error":{"code":"no_lgtm","message":"needs 1 more LGTM from a writer or owner (has 1 of 2)","details":{"review_id":"R3","lgtms":1,"lgtms_needed":2}}}`,
			[]string{"R3: needs 1 more LGTM from a writer or owner (has 1 of 2) (no_lgtm)", "next: ask a writer or owner to run gs review approve R3"}},
		{"requested reviewers", `{"error":{"code":"reviewers_pending","message":"waiting on requested reviewers: dev2","details":{"review_id":"R3","waiting_on":["dev2"]}}}`,
			[]string{"waiting on requested reviewers: dev2", "next: ask dev2 to run gs review approve R3", "gs review reviewers R3 --remove"}},
		{"owner", `{"error":{"code":"owners_approval_required","message":"changes to owner-controlled .gitstack policy require an owner LGTM","details":{"review_id":"R2"}}}`,
			[]string{"next: ask a repo owner to run gs review approve R2", "(it changes an owner-controlled .gitstack file)"}},
		{"owner path rule", `{"error":{"code":"owners_approval_required","message":"changes to internal/** require an owner LGTM","details":{"review_id":"R2","owner_lgtm_rule":"internal/**"}}}`,
			[]string{"changes to internal/** require an owner LGTM", "next: ask a repo owner to run gs review approve R2   (the policy.toml rule for internal/** asks for one)"}},
		{"invalid", `{"error":{"code":"policy_invalid","message":".gitstack/policy.toml: unknown key approvals.min_lgtm; only a repo owner can land until it is fixed","details":{"review_id":"R1"}}}`,
			[]string{"unknown key approvals.min_lgtm", "land a fix to .gitstack/policy.toml"}},
		{"invalid policy.star", `{"error":{"code":"policy_invalid","message":".gitstack/policy.star:3:5: undefined: f; until it is fixed only a repo owner's land that changes .gitstack/policy.star can land it","details":{"review_id":"R1","required_action":"ask a repo owner to land a fix to .gitstack/policy.star"}}}`,
			[]string{"policy.star:3:5: undefined: f", "next: ask a repo owner to land a fix to .gitstack/policy.star   (nothing else lands until then)"}},
		{"blocked", `{"error":{"code":"policy_blocked","message":"Schema queries changed without a migration","details":{"review_id":"R4","required_action":"change the review so the landing policy no longer blocks it"}}}`,
			[]string{"R4: Schema queries changed without a migration (policy_blocked)", "next: change the review so the landing policy no longer blocks it, then submit again"}},
		{"blocked by its own policy.star", `{"error":{"code":"policy_blocked","message":"this review's policy.star fails: x","details":{"review_id":"R5","required_action":"fix the review's .gitstack/policy.star"}}}`,
			[]string{"next: fix the review's .gitstack/policy.star, then submit again"}},
		{"issue required", `{"error":{"code":"issue_required","message":"the landing policy needs the stack to name an issue","details":{"review_id":"R6"}}}`,
			[]string{"(issue_required)", "next: gs stack fixes add <ref>, then submit again"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := approvalSubmitErr(apiError(409, []byte(tt.body)))
			if err == nil {
				t.Fatal("approvalSubmitErr = nil")
			}
			for _, w := range tt.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q lacks %q", err.Error(), w)
				}
			}
			if strings.ContainsRune(err.Error(), '—') {
				t.Errorf("em dash in %q", err.Error())
			}
		})
	}
	if approvalSubmitErr(apiError(409, []byte(`{"error":{"code":"checks_failed","message":"x"}}`))) != nil {
		t.Fatal("approvalSubmitErr wrapped a checks refusal")
	}
	if approvalSubmitErr(errors.New("plain")) != nil {
		t.Fatal("approvalSubmitErr wrapped a non-API error")
	}
}

// A behind_base refusal, from a squash or a rebase replay, names the files
// that conflict with the moved base and the fix.
func TestBehindBaseSubmitErr(t *testing.T) {
	body := `{"error":{"code":"behind_base","message":"review R5 conflicts with the moved base branch; rebase and push","details":{"review_id":"R5","required_action":"rebase locally and gs push","conflicting_files":["moved.txt","b/c.go"]}}}`
	err := behindBaseSubmitErr(apiError(409, []byte(body)))
	if err == nil {
		t.Fatal("behindBaseSubmitErr = nil")
	}
	for _, w := range []string{"R5: review R5 conflicts with the moved base branch", "(behind_base)", "conflicting files: moved.txt, b/c.go", "next: gs sync"} {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("error %q lacks %q", err.Error(), w)
		}
	}
	// No files reported: still the fix, no empty files line.
	err = behindBaseSubmitErr(apiError(409, []byte(`{"error":{"code":"behind_base","message":"x","details":{"review_id":"R5"}}}`)))
	if err == nil || strings.Contains(err.Error(), "conflicting files") || !strings.Contains(err.Error(), "next: gs sync") {
		t.Errorf("no-files error = %v", err)
	}
	if behindBaseSubmitErr(apiError(409, []byte(`{"error":{"code":"no_lgtm","message":"x"}}`))) != nil {
		t.Error("other codes must pass through")
	}
	if behindBaseSubmitErr(errors.New("plain")) != nil {
		t.Error("plain errors must pass through")
	}
}

// A refused land that still raised the stack's ready line says so once,
// however often the submit retries; a refusal that did not raise it, or
// another error, says nothing.
func TestNoteReadyRaised(t *testing.T) {
	var out strings.Builder
	opts := Options{Stdout: &out, Render: render.Options{Plain: true}}
	noted := false
	raised := apiError(409, []byte(`{"error":{"code":"checks_pending","message":"x","details":{"ready_raised":"R13"}}}`))
	noteReadyRaised(opts, raised, &noted)
	noteReadyRaised(opts, raised, &noted)
	if got := out.String(); got != "R13 and the reviews below it are now ready for review\n" {
		t.Errorf("note = %q", got)
	}
	out.Reset()
	noted = false
	noteReadyRaised(opts, apiError(409, []byte(`{"error":{"code":"no_lgtm","message":"x"}}`)), &noted)
	noteReadyRaised(opts, errors.New("network"), &noted)
	if out.Len() != 0 {
		t.Errorf("note without a raise = %q", out.String())
	}
}
