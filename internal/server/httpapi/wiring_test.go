package httpapi

import "testing"

// TestJobRunnerPanicsWithoutWithJobs: a Start* on a Server the graft node
// never wired with WithJobs is a wiring bug and must fail loudly.
func TestJobRunnerPanicsWithoutWithJobs(t *testing.T) {
	t.Parallel()
	s := &Server{}
	defer func() {
		if got := recover(); got != "httpapi: Start* called before WithJobs" {
			t.Errorf("jobRunner panic = %v; want %q", got, "httpapi: Start* called before WithJobs")
		}
	}()
	s.jobRunner()
}
