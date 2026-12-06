package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/findings"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// Results that answer check requests
// (docs/design/2026-12-05-policy-star-checks.md, decisions 8 and 9, and
// Timeouts and limits). A builder's report answers a request when it names
// the request (the checks API's "request", Buildkite's gitstack_request
// meta-data, a GitHub run named "gitstack <request>"), comes from the
// builder the request went to, is on the request's commit and is of a
// check the request lists. Such a report is also kept as the request's
// result (checks.Result), with its labels and findings; any other report
// is in the checks table alone.

// Limits on a result.
const (
	maxResultUpdates   = 20
	maxResultFindings  = 100
	maxFindingMessage  = 300
	maxFindingDetail   = 4 << 10
	maxFindingKey      = 200
	maxFindingPath     = 1000
	maxResultBodyBytes = 1 << 20
)

// resultRefusal is why a report cannot answer the request it names, as
// the checks API answers it.
type resultRefusal struct {
	Status int
	Code   string
	Msg    string
}

func (e *resultRefusal) Error() string { return e.Msg }

// requestedCheck is check request id when a report of check name on sha
// from builder in may answer it, with the check's spec. A request past its
// deadline is answered false, with no refusal: its listed checks that had
// not reported are errors, and a late report is information only.
func (s *Server) requestedCheck(ctx context.Context, rec registry.Repo, in integrations.Integration, id, sha, name string) (cirequests.CheckRequest, connect.CheckSpec, bool, error) {
	if s.ciRequests == nil || s.checkResults() == nil {
		return cirequests.CheckRequest{}, connect.CheckSpec{}, false, &resultRefusal{503, "no_requests", "this server keeps no check results"}
	}
	r, ok, err := s.ciRequests.GetCheckRequest(ctx, id)
	if err != nil {
		return r, connect.CheckSpec{}, false, err
	}
	if !ok || r.RepoID != rec.ID || r.IntegrationID != in.ID {
		return r, connect.CheckSpec{}, false, &resultRefusal{404, "unknown_request", "this builder has no check request " + id}
	}
	if r.SHA != sha {
		return r, connect.CheckSpec{}, false, &resultRefusal{409, "wrong_commit", "check request " + id + " is for commit " + r.SHA}
	}
	spec, ok := r.Check(name)
	if !ok {
		return r, connect.CheckSpec{}, false, &resultRefusal{409, "not_listed", "check request " + id + " does not list " + name}
	}
	return r, spec, !r.ExpiredAt.IsZero(), nil
}

// connectorResult is the result u answers when a connector tied it to a
// check request (u.Request), nil when it answers none. The connector's
// check name for the request is u.RequestCheck (a Buildkite step key),
// else u.CheckName.
func (s *Server) connectorResult(ctx context.Context, rec registry.Repo, in integrations.Integration, u connect.CheckUpdate, summary string) *checks.Result {
	if u.Request == "" || s.ciRequests == nil || s.checkResults() == nil {
		return nil
	}
	name := u.RequestCheck
	if name == "" {
		name = u.CheckName
	}
	r, _, expired, err := s.requestedCheck(ctx, rec, in, u.Request, u.CommitSHA, name)
	if err != nil || expired {
		if _, refused := err.(*resultRefusal); err != nil && !refused {
			log.WarnContext(ctx, "ci: read a check request", "request", u.Request, "err", err)
		}
		return nil
	}
	return &checks.Result{RequestID: r.ID, CheckName: name, RepoID: rec.ID, IntegrationID: in.ID, CommitSHA: u.CommitSHA,
		Outcome: u.Outcome, Summary: policyscript.Text(summary), URL: u.URL, ExternalID: u.ExternalID,
		StartedAt: u.StartedAt, CompletedAt: u.CompletedAt, UpdatedAt: u.UpdatedAt}
}

// reportedFinding is a finding as a builder posts it.
type reportedFinding struct {
	Key      string `json:"key"`
	Severity string `json:"severity"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	Message  string `json:"message"`
	Detail   string `json:"detail"`
}

// resultLabels is reported as the request's spec takes it: labels the
// spec declares, each once, in the order reported; any other is dropped.
// More than connect.MaxCheckLabels, or one over connect.MaxLabelBytes, is
// a refusal.
func resultLabels(spec connect.CheckSpec, reported []string) ([]string, error) {
	if len(reported) > connect.MaxCheckLabels {
		return nil, &resultRefusal{422, "invalid_result", fmt.Sprintf("a result carries at most %d labels", connect.MaxCheckLabels)}
	}
	out := []string{}
	for _, l := range reported {
		if len(l) > connect.MaxLabelBytes {
			return nil, &resultRefusal{422, "invalid_result", fmt.Sprintf("a label is at most %d bytes", connect.MaxLabelBytes)}
		}
		if slices.Contains(spec.Labels, l) && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out, nil
}

// resultFindings is reported within the limits, with every text cleaned
// as a script's text is (policyscript.TextBytes; a detail keeps its line
// breaks, policyscript.LinesBytes), or a refusal saying which limit it
// breaks.
func resultFindings(reported []reportedFinding) ([]checks.Finding, error) {
	if len(reported) > maxResultFindings {
		return nil, &resultRefusal{422, "invalid_result", fmt.Sprintf("a result carries at most %d findings", maxResultFindings)}
	}
	out := make([]checks.Finding, 0, len(reported))
	keys := map[string]bool{}
	for i, f := range reported {
		bad := func(msg string) error {
			return &resultRefusal{422, "invalid_result", fmt.Sprintf("finding %d: %s", i, msg)}
		}
		key := strings.TrimSpace(f.Key)
		switch {
		case key == "" || len(key) > maxFindingKey:
			return nil, bad(fmt.Sprintf("key is 1 to %d bytes", maxFindingKey))
		case keys[key]:
			return nil, bad("key " + key + " is reported twice")
		case !checks.ValidSeverity(f.Severity):
			return nil, bad("severity is high, medium or low")
		case strings.TrimSpace(f.Message) == "" || len(f.Message) > maxFindingMessage:
			return nil, bad(fmt.Sprintf("message is 1 to %d bytes", maxFindingMessage))
		case len(f.Detail) > maxFindingDetail:
			return nil, bad(fmt.Sprintf("detail is at most %d bytes", maxFindingDetail))
		case len(f.Path) > maxFindingPath || f.Line < 0 || (f.Line > 0 && f.Path == ""):
			return nil, bad("a line needs a path, and a path is at most 1000 bytes")
		}
		keys[key] = true
		out = append(out, checks.Finding{
			Key:      policyscript.TextBytes(key, maxFindingKey),
			Severity: f.Severity,
			Path:     policyscript.TextBytes(f.Path, maxFindingPath),
			Line:     f.Line,
			Message:  policyscript.TextBytes(strings.TrimSpace(f.Message), maxFindingMessage),
			Detail:   policyscript.LinesBytes(f.Detail, maxFindingDetail),
		})
	}
	return out, nil
}

// apiResult is the result a checks API report answers: check request id's
// result for u, its labels and findings cleaned, or a refusal. It answers
// nil with no refusal past the request's deadline.
func (s *Server) apiResult(ctx context.Context, rec registry.Repo, in integrations.Integration, id string, u connect.CheckUpdate, summary string,
	labels []string, findings []reportedFinding,
) (*checks.Result, error) {
	r, spec, expired, err := s.requestedCheck(ctx, rec, in, id, u.CommitSHA, u.CheckName)
	if err != nil || expired {
		return nil, err
	}
	cleanLabels, err := resultLabels(spec, labels)
	if err != nil {
		return nil, err
	}
	cleanFindings, err := resultFindings(findings)
	if err != nil {
		return nil, err
	}
	prev, ok, err := s.checkResults().Result(ctx, r.ID, u.CheckName)
	if err != nil {
		return nil, err
	}
	if ok && prev.Updates >= maxResultUpdates {
		return nil, &resultRefusal{429, "too_many_updates", fmt.Sprintf("a result takes at most %d updates", maxResultUpdates)}
	}
	return &checks.Result{RequestID: r.ID, CheckName: u.CheckName, RepoID: rec.ID, IntegrationID: in.ID, CommitSHA: u.CommitSHA,
		Outcome: u.Outcome, Labels: cleanLabels, Findings: cleanFindings, Summary: policyscript.Text(summary), URL: u.URL,
		ExternalID: u.ExternalID, StartedAt: u.StartedAt, CompletedAt: u.CompletedAt, UpdatedAt: u.UpdatedAt}, nil
}

// recordActionsResult ties a GitHub Actions check run on ns/name to the
// check request of a GitHub builder that started its workflow run, and
// records it as that request's result: the run's display title is
// "gitstack <request>" (the builder's workflow sets it with run-name), the
// request is that builder's on the run's commit, and it lists the check
// run's name. A run started any other way, or from a fork's code, answers
// nothing; its check run is in the checks table alone.
func (s *Server) recordActionsResult(ctx context.Context, ns, name string, ck githubinbound.Check) {
	if ck.FromFork || s.ciRequests == nil || s.integrations == nil || s.checkResults() == nil {
		return
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	if !ok || !rec.GitHubLink.Configured() {
		return
	}
	builders, err := s.integrations.Builders(ctx, rec.ID)
	if err != nil {
		log.WarnContext(ctx, "ci: read builders", "repo", rec.QualifiedName(), "err", err)
		return
	}
	asked := map[string]integrations.Integration{}
	for _, in := range builders {
		if in.Kind != checks.KindGitHub || in.Status != integrations.StatusActive {
			continue
		}
		reqs, err := s.ciRequests.CheckRequestsForCommit(ctx, in.ID, ck.CommitSHA)
		if err != nil {
			log.WarnContext(ctx, "ci: read check requests", "repo", rec.QualifiedName(), "err", err)
			return
		}
		for _, r := range reqs {
			asked[r.ID] = in
		}
	}
	lister := s.runLister()
	if len(asked) == 0 || lister == nil {
		return
	}
	runs, err := lister.ListActionsRuns(ctx, rec.GitHubLink, ck.CommitSHA)
	if err != nil {
		log.WarnContext(ctx, "ci: list Actions runs", "repo", rec.QualifiedName(), "sha", ck.CommitSHA, "err", err)
		return
	}
	for _, run := range runs {
		if run.CheckSuiteID != ck.ActionsSuiteID {
			continue
		}
		id, ok := githubactions.RequestOfRunName(run.DisplayTitle)
		in, asks := asked[id]
		if !ok || !asks {
			return
		}
		r, _, expired, err := s.requestedCheck(ctx, *rec, in, id, ck.CommitSHA, ck.CheckName)
		if err != nil || expired {
			return
		}
		row := githubinbound.NeutralRow(ck)
		if err := s.checkResults().RecordResult(ctx, checks.Result{RequestID: r.ID, CheckName: ck.CheckName, RepoID: rec.ID,
			IntegrationID: in.ID, CommitSHA: ck.CommitSHA, Outcome: row.Outcome, URL: row.URL, ExternalID: row.ExternalID,
			StartedAt: row.StartedAt, CompletedAt: row.CompletedAt, UpdatedAt: row.UpdatedAt}); err != nil {
			log.WarnContext(ctx, "ci: record an Actions result", "repo", rec.QualifiedName(), "request", r.ID, "err", err)
		} else {
			s.planAfterResult(ctx, rec, r.ID)
		}
		return
	}
}

// maxReviewRequests caps the check requests ReviewCheckResults reads.
const maxReviewRequests = 200

// ReviewCheckResults is what review(r) reads as r.checks for review
// reviewID of rec at tip sha: for each check a per-review request on the
// review's diff at sha listed, the newest such request's result
// (findings.ScriptResult), its findings' dismissals filled in (a
// dismissal applies while the flagged line's text at sha is unchanged:
// LineReader). A request on an earlier tip whose diff every push since
// kept (only rebases followed, the rule LGTMs follow: sameDiffTips)
// counts as one on sha, so a rebase keeps the results. A check no such
// request lists is absent (policyscript.CheckNone to the caller).
func (s *Server) ReviewCheckResults(ctx context.Context, rec *registry.Repo, reviewID, sha string, handleOf func(ulid string) string) (map[string]policyscript.CheckResult, error) {
	out, _, err := s.reviewCheckResults(ctx, rec, reviewID, sha, handleOf)
	return out, err
}

// reviewCheckResults is ReviewCheckResults, and for each check the id of
// the builder whose request its result answers.
func (s *Server) reviewCheckResults(ctx context.Context, rec *registry.Repo, reviewID, sha string, handleOf func(ulid string) string) (map[string]policyscript.CheckResult, map[string]string, error) {
	out := map[string]policyscript.CheckResult{}
	builders := map[string]string{}
	if s.ciRequests == nil || s.checkResults() == nil || rec == nil {
		return out, builders, nil
	}
	reqs, err := s.ciRequests.CheckRequestsForReview(ctx, rec.ID, reviewID, maxReviewRequests)
	if err != nil {
		return nil, nil, err
	}
	// The review's earlier tips are read only when a request is on one.
	tips := []string{sha}
	if slices.ContainsFunc(reqs, func(r cirequests.CheckRequest) bool { return r.SHA != sha }) && s.reviews != nil {
		if loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID); err == nil {
			tips = append(tips, sameDiffTips(&loaded.Review, sha)...)
		}
	}
	newest := map[string]cirequests.CheckRequest{}
	var ids []string
	for _, r := range reqs {
		if !slices.Contains(tips, r.SHA) {
			continue
		}
		used := false
		for _, c := range r.Checks {
			if _, ok := newest[c.Name]; !ok {
				newest[c.Name], used = r, true
			}
		}
		if used {
			ids = append(ids, r.ID)
		}
	}
	if len(newest) == 0 {
		return out, builders, nil
	}
	results, err := s.checkResults().ResultsForRequests(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var idx findings.Index
	lines := s.LineReader(ctx, rec, sha)
	if s.dismissals != nil {
		ds, err := s.dismissals.ForReview(ctx, rec.ID, reviewID)
		if err != nil {
			return nil, nil, err
		}
		idx = findings.NewIndex(ds)
	}
	for name, r := range newest {
		var res checks.Result
		found := false
		for _, x := range results[r.ID] {
			if x.CheckName == name {
				res, found = x, true
			}
		}
		out[name] = findings.ScriptResult(r, name, res, found, idx, handleOf, lines)
		builders[name] = r.IntegrationID
	}
	return out, builders, nil
}
