package githubinbound

import "testing"

func TestClassify(t *testing.T) {
	for _, tt := range []struct {
		c    Check
		want Outcome
	}{
		{Check{Status: "completed", Conclusion: "success"}, OutcomePass},
		{Check{Status: "completed", Conclusion: "failure"}, OutcomeFail},
		{Check{Status: "completed", Conclusion: "timed_out"}, OutcomeFail},
		{Check{Status: "completed", Conclusion: "action_required"}, OutcomeFail},
		{Check{Status: "completed", Conclusion: "startup_failure"}, OutcomeFail},
		{Check{Status: "completed", Conclusion: "cancelled"}, OutcomeCancelled},
		{Check{Status: "completed", Conclusion: "stale"}, OutcomeStale},
		{Check{Status: "completed", Conclusion: "skipped"}, OutcomeSkipped},
		{Check{Status: "completed", Conclusion: "neutral"}, OutcomeSkipped},
		{Check{Status: "completed", Conclusion: "something_new"}, OutcomeSkipped},
		{Check{Status: "queued"}, OutcomeRunning},
		{Check{Status: "in_progress"}, OutcomeRunning},
		{Check{Kind: "status", Conclusion: "success"}, OutcomePass},
		{Check{Kind: "status", Conclusion: "failure"}, OutcomeFail},
		{Check{Kind: "status", Conclusion: "error"}, OutcomeFail},
		{Check{Kind: "status", Conclusion: "pending"}, OutcomeRunning},
		{Check{Kind: "status"}, OutcomeRunning},
	} {
		if got := Classify(tt.c); got != tt.want {
			t.Errorf("Classify(%q %q %q) = %s; want %s", tt.c.Kind, tt.c.Status, tt.c.Conclusion, got, tt.want)
		}
	}
	if !OutcomeCancelled.NoResult() || !OutcomeStale.NoResult() || OutcomeFail.NoResult() || OutcomeSkipped.NoResult() {
		t.Error("NoResult: want true only for cancelled and stale")
	}
}

func TestNewest(t *testing.T) {
	got := Newest([]Check{
		{CheckName: "build", GitHubID: 10, Status: "completed", Conclusion: "cancelled", UpdatedAt: "t3"},
		{CheckName: "lint", GitHubID: 11, Status: "completed", Conclusion: "success", UpdatedAt: "t1"},
		{CheckName: "build", GitHubID: 20, Status: "in_progress", UpdatedAt: "t2"},
		{CheckName: "build", GitHubID: 15, Status: "completed", Conclusion: "failure", UpdatedAt: "t4"},
		// No id: the later updated_at decides.
		{CheckName: "ext", Kind: "status", Conclusion: "pending", UpdatedAt: "t1"},
		{CheckName: "ext", Kind: "status", Conclusion: "success", UpdatedAt: "t2"},
	})
	if len(got) != 3 {
		t.Fatalf("Newest = %d rows; want 3: %+v", len(got), got)
	}
	if got[0].CheckName != "build" || got[0].GitHubID != 20 {
		t.Errorf("build = %+v; want run 20", got[0])
	}
	if got[1].CheckName != "lint" || got[1].GitHubID != 11 {
		t.Errorf("lint = %+v; want run 11", got[1])
	}
	if got[2].CheckName != "ext" || got[2].Conclusion != "success" {
		t.Errorf("ext = %+v; want the later success", got[2])
	}
}
