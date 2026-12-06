package autorevert

import (
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// RequestedRows are the rows a red judges on commit sha: only results that
// answer push(p)'s own requests (docs/design/2026-12-05-policy-star-checks.md,
// decision 8). A run GitStack never asked for (a workflow's own push
// trigger, a manual run, the GitHub mirror) or another builder's result
// under the same name never counts, whatever it says.
//
// builders names, for each check push(p) asked for with on_fail =
// "revert" on sha, the builder its request went to (by=, or the repo's only
// one); kinds is each builder's connector kind. reqs are sha's check
// requests and results their results. Of the push requests on ref that
// went to a check's builder and list it, the newest decides (a re-run is a
// newer request of the same check), read as a row:
//
//   - its builder's newest report of the check, pass or fail as reported;
//   - running while it is still going, or before it reports at all;
//   - cancelled when the request was cancelled (no result, which a re-run
//     can replace);
//   - stale (no verdict) when the builder errored or the deadline passed
//     with no report.
//
// Only a finished fail makes a red: error, timeout and cancel never do.
func RequestedRows(sha, ref string, builders, kinds map[string]string, reqs []cirequests.CheckRequest, results map[string][]checks.Result) []checks.Check {
	var out []checks.Check
	for name, builder := range builders {
		if builder == "" {
			continue
		}
		var newest *cirequests.CheckRequest
		for i := range reqs {
			r := &reqs[i]
			if r.Target != connect.TargetPush || r.Ref != ref || r.SHA != sha || r.IntegrationID != builder {
				continue
			}
			if _, ok := r.Check(name); !ok {
				continue
			}
			if newest == nil || r.CreatedAt.After(newest.CreatedAt) || (r.CreatedAt.Equal(newest.CreatedAt) && r.ID > newest.ID) {
				newest = r
			}
		}
		if newest == nil {
			continue
		}
		var res checks.Result
		found := false
		for _, x := range results[newest.ID] {
			if x.CheckName == name && x.IntegrationID == builder && (!found || x.UpdatedAt > res.UpdatedAt) {
				res, found = x, true
			}
		}
		out = append(out, requestedRow(sha, name, kinds[builder], *newest, res, found))
	}
	return out
}

// requestedRow is request r's answer for check name as a checks row.
func requestedRow(sha, name, kind string, r cirequests.CheckRequest, res checks.Result, found bool) checks.Check {
	c := checks.Check{RepoID: r.RepoID, CommitSHA: sha, Integration: r.IntegrationID, Kind: kind, CheckName: name,
		RequestID: r.ID, ExternalID: r.ExternalID, UpdatedAt: checks.Stamp(r.CreatedAt), URL: r.URL}
	if c.ExternalID == "" {
		c.ExternalID = r.ID
	}
	switch {
	case r.Cancelled():
		c.Outcome = checks.OutcomeCancelled
		return c
	case !found && !r.ExpiredAt.IsZero():
		c.Outcome = checks.OutcomeStale
		return c
	case !found:
		c.Outcome = checks.OutcomeRunning
		return c
	}
	if res.ExternalID != "" {
		c.ExternalID = res.ExternalID
	}
	if res.URL != "" {
		c.URL = res.URL
	}
	c.Summary, c.StartedAt, c.CompletedAt, c.UpdatedAt = res.Summary, res.StartedAt, res.CompletedAt, res.UpdatedAt
	switch res.Outcome {
	case checks.OutcomePass, checks.OutcomeFail, checks.OutcomeCancelled, checks.OutcomeSkipped:
		c.Outcome = res.Outcome
	case checks.OutcomeRunning, "":
		c.Outcome = checks.OutcomeRunning
	default:
		// error, or anything added later: no verdict.
		c.Outcome = checks.OutcomeStale
	}
	return c
}
