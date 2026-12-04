package health

// Jobs is one reading of this process's background jobs
// (jobs.Liveness): the passes running now, the oldest of them, the jobs
// stuck in one pass for too long (jobs.StuckAfter: twice the interval,
// at least 15 minutes), and the passes that panicked since the process
// started. Passes never overlap, so a stuck job runs no more passes until
// its stuck one returns: jobs_stuck is the alarm.
type Jobs struct {
	Total          int
	Running        int
	LongestSeconds int64
	Stuck          []string
	PanicsTotal    uint64
}

// jobsProperties renders the reading as jobs_* properties. jobs_stuck is
// the stuck jobs' names, comma-separated and sorted, "" with none.
func (j Jobs) jobsProperties(d Delta) map[string]any {
	stuck := ""
	for i, n := range j.Stuck {
		if i > 0 {
			stuck += ","
		}
		stuck += n
	}
	return map[string]any{
		"jobs_total":                   j.Total,
		"jobs_running":                 j.Running,
		"jobs_longest_running_seconds": j.LongestSeconds,
		"jobs_stuck":                   stuck,
		"jobs_stuck_count":             len(j.Stuck),
		"jobs_panics_total":            j.PanicsTotal,
		"jobs_panics_delta":            d.JobPanics,
	}
}
