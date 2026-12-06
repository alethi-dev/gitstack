package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// CI connectors (docs/design/2026-10-03-connectors.md, CI connectors):
// the CI services GitStack calls directly, each a connect.CI, each repo's
// use of one an integration (internal/server/integrations). Core asks them
// for builds in three places, all on a person's request or a land:
//
//   - a land whose boundary is missing a required check an integration
//     reports (markConnectorChecks, requestConnectorChecks);
//   - gs review ci (handleReviewsCI);
//   - automerge, only for a member's own stack: GitStack never starts a
//     build of an outside contribution (a lane, a pull request) on its own.
//
// Results come back to /hooks/{kind}/{integration}, verified by the
// connector, and the poll reads again the builds still running whose
// deliveries never came. Every result goes to the neutral checks table.

// checkWriter is the write side of the checks table.
type checkWriter interface {
	Upsert(ctx context.Context, c checks.Check) error
	Running(ctx context.Context, integration string, before time.Time, max int) ([]checks.Check, error)
}

// WithCIConnectors wires the CI services the server calls directly, by
// kind. GitHub Actions is not one of them: it runs through the mirror.
func (s *Server) WithCIConnectors(r connect.Registry) { s.ciConnectors = r }

// ciConnector is the connector of kind, false when the server has none.
func (s *Server) ciConnector(kind string) (connect.CI, bool) {
	if s.ciConnectors == nil {
		return nil, false
	}
	return s.ciConnectors.Get(kind)
}

// connectIntegration is in as its connector takes it.
func connectIntegration(rec registry.Repo, in integrations.Integration) connect.Integration {
	return connect.Integration{ID: in.ID, Kind: in.Kind, Repo: rec, Settings: in.Settings, Secrets: in.Secrets}
}

// repoCIIntegrations is rec's CI integrations this server has a connector
// for, oldest first. A repo with none (rec.CIIntegrations) reads nothing.
func (s *Server) repoCIIntegrations(ctx context.Context, rec *registry.Repo) ([]integrations.Integration, error) {
	if s.integrations == nil || rec == nil || rec.CIIntegrations == 0 {
		return nil, nil
	}
	all, err := s.integrations.ForRepo(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, in := range all {
		if _, ok := s.ciConnector(in.Kind); ok && in.Job == integrations.JobCI {
			out = append(out, in)
		}
	}
	return out, nil
}

// reports reports whether the integration in, through ci, reports the
// required name (pinned or not). A connector that cannot name its checks
// in advance (CheckNames nil: a webhook builder decides) may report any.
func reports(ci connect.CI, in connect.Integration, required string) bool {
	kind, name := checks.ParseName(required)
	if kind != "" && kind != in.Kind {
		return false
	}
	names := ci.CheckNames(in)
	if names == nil || slices.Contains(names, name) {
		return true
	}
	for _, n := range names {
		if prefix, ok := strings.CutSuffix(n, "/*"); ok && strings.HasPrefix(name, prefix+"/") && len(name) > len(prefix)+1 {
			return true
		}
	}
	return false
}

// markConnectorChecks marks a checks_missing land refusal whose missing
// required checks a CI integration of rec reports: the refusal gains
// ci_request (those integrations' ids) and tip_sha, and the land's caller
// asks them to build the tip once the git side lets go of the repo lock
// (requestConnectorChecks). Unlike GitHub Actions, a connector builds any
// tip, the boundary below the branch head included. Automerge (lander
// nil) never marks an outside contribution, a lane or a pull request: its
// code runs on the customer's agents only when a member lands it or runs
// gs review ci. A missing check whose integration is broken names it in
// the refusal instead. It reports whether connectors cover every missing
// check, so the GitHub mirror's remedies do not apply.
func (s *Server) markConnectorChecks(ctx context.Context, rec *registry.Repo, lander *users.User, plan *landing.Plan, lerr *landing.LandErr) bool {
	if lerr == nil || lerr.Code != "checks_missing" || plan == nil || len(plan.Landing) == 0 {
		return false
	}
	boundary := plan.Landing[len(plan.Landing)-1]
	if len(boundary.Patchsets) == 0 {
		return false
	}
	outside := boundary.Origin == "github-pr" || refs.IsLaneKey(boundary.BranchName)
	if lander == nil && outside {
		return false
	}
	missing := stringsDetail(lerr.Details["checks"])
	if len(missing) == 0 {
		return false
	}
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil {
		log.WarnContext(ctx, "land: read CI integrations", "repo", rec.QualifiedName(), "err", err)
		return false
	}
	var request, broken []string
	covered := map[string]bool{}
	for _, in := range ints {
		ci, _ := s.ciConnector(in.Kind)
		cin := connectIntegration(*rec, in)
		var hits []string
		for _, m := range missing {
			if reports(ci, cin, m) {
				hits = append(hits, m)
			}
		}
		if len(hits) == 0 {
			continue
		}
		if in.Status != integrations.StatusActive {
			broken = append(broken, integrationLabel(ci, in)+" ("+in.StatusDetail+")")
			continue
		}
		request = append(request, in.ID)
		for _, h := range hits {
			covered[h] = true
		}
	}
	if len(broken) > 0 {
		lerr.Details["ci_broken"] = broken
		lerr.Details["required_action"] = "reconnect " + strings.Join(broken, ", ") + " in the repo's settings, then land again"
	}
	if len(request) == 0 {
		return false
	}
	lerr.Details["ci_request"] = request
	lerr.Details["tip_sha"] = boundary.Patchsets[len(boundary.Patchsets)-1].TipSHA
	return len(covered) == len(missing)
}

// integrationLabel names an integration for people: "Buildkite
// acme/api", "Webhook ci.example.com". Readers see it (a CI comment's
// author), so a connector whose remote id may carry a secret names it
// another way (connect.RemoteNamer).
func integrationLabel(ci connect.CI, in integrations.Integration) string {
	remote := in.RemoteID
	if n, ok := ci.(connect.RemoteNamer); ok {
		remote = n.RemoteName(remote)
	}
	if remote == "" {
		return ci.Label()
	}
	return ci.Label() + " " + remote
}

// stringsDetail reads a refusal detail that is a list of strings.
func stringsDetail(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// ciBuild is one build a request started or found, as the land and gs
// review ci responses list it.
type ciBuild struct {
	Integration string `json:"integration"`
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	URL         string `json:"url,omitempty"`
	Existing    bool   `json:"existing"`
	// Retried: the tip's newest run had failed or been cancelled, and it
	// was run again (Run checks and gs review ci; a land never retries).
	Retried bool `json:"retried,omitempty"`
}

// requestConnectorChecks asks the integrations a land refusal was marked
// for (markConnectorChecks) to build its boundary tip, and returns the
// refusal to answer with: checks_started, so gs submit waits and lands
// once they pass, or checks_dispatch_failed when every request failed.
// Nil for an unmarked refusal.
func (s *Server) requestConnectorChecks(ctx context.Context, rec *registry.Repo, err error) *landing.LandErr {
	var se *gitserver.StackError
	if !errors.As(err, &se) {
		return nil
	}
	ids := stringsDetail(se.Details["ci_request"])
	tipSHA, _ := se.Details["tip_sha"].(string)
	reviewID, _ := se.Details["review_id"].(string)
	if len(ids) == 0 || tipSHA == "" {
		return nil
	}
	tip := s.ciTip(ctx, rec, reviewID, tipSHA)
	builds, failures := s.requestBuilds(ctx, rec, ids, tip, false, stringsDetail(se.Details["checks"]))
	details := map[string]any{"review_id": reviewID, "checks": se.Details["checks"], "tip_sha": tipSHA, "builds": builds}
	if len(builds) == 0 {
		details["required_action"] = "fix what the CI service reports, or run the checks another way, then land again"
		return &landing.LandErr{Status: 409, Code: "checks_dispatch_failed",
			Msg: "required checks had not run on this commit, and starting them failed: " + strings.Join(failures, "; "), Details: details}
	}
	details["required_action"] = "wait for the checks to pass, then land again"
	return &landing.LandErr{Status: 409, Code: "checks_started", Msg: "required checks had not run on this commit; started them", Details: details}
}

// ciTip is what a build of review reviewID at sha shows on the service.
func (s *Server) ciTip(ctx context.Context, rec *registry.Repo, reviewID, sha string) connect.Tip {
	tip := connect.Tip{SHA: sha, ReviewID: reviewID}
	if reviewID == "" || s.reviews == nil {
		return tip
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if err != nil {
		return tip
	}
	rv := loaded.Review
	tip.Title, tip.Branch, tip.Stack = rv.Title, rv.BranchName, rv.BranchName
	if u, ok := s.users.ByULID(ctx, rv.AuthorULID); ok && u != nil {
		// The author's handle only: a person's email never leaves for
		// a CI service.
		tip.AuthorName = u.Handle
	}
	return tip
}

// requestBuilds asks each integration of ids to build tip and records the
// run each answers as its check on the tip, so the land reads it as
// pending at once. Each request is a ci_build_requests row delivered inline
// (requestReviewBuild), so a delivery that fails is tried again by the
// delivery job. A refusal that breaks the integration marks it broken.
// With retry, an integration whose newest run of the tip failed or was
// cancelled runs it again instead (retryFailed). It returns the builds
// and, for the ones that failed, why.
//
// A build is named by the check its run reports; a connector whose run
// names none (a webhook builder decides its checks) is named by the
// required checks in wanted it reports, else by its label.
func (s *Server) requestBuilds(ctx context.Context, rec *registry.Repo, ids []string, tip connect.Tip, retry bool, wanted []string) ([]ciBuild, []string) {
	var builds []ciBuild
	var failures []string
	for _, id := range ids {
		in, ok, err := s.integrations.Get(ctx, id)
		if err != nil || !ok || in.RepoID != rec.ID {
			continue
		}
		ci, ok := s.ciConnector(in.Kind)
		if !ok {
			continue
		}
		if tip.Branch == "" {
			tip.Branch = rec.BaseBranch()
		}
		if retry {
			if run, done, err := s.retryFailed(ctx, rec, in, ci, tip.SHA); done {
				if err != nil {
					failures = append(failures, integrationLabel(ci, in)+": "+err.Error())
					continue
				}
				builds = append(builds, ciBuild{Integration: in.ID, Kind: in.Kind, Name: buildName(ci, connectIntegration(*rec, in), run, wanted), URL: run.URL, Retried: true})
				continue
			}
		}
		run, err := s.requestReviewBuild(ctx, rec, in, ci, tip)
		if err != nil {
			failures = append(failures, integrationLabel(ci, in)+": "+err.Error())
			continue
		}
		builds = append(builds, ciBuild{Integration: in.ID, Kind: in.Kind, Name: buildName(ci, connectIntegration(*rec, in), run, wanted), URL: run.URL, Existing: run.Existing})
	}
	return builds, failures
}

// buildName names a build in a land refusal or gs review ci's answer: the
// check its run reports, else the names in wanted the integration reports
// (without their kind), else the connector's label ("Webhook"). It never
// shows a webhook's URL, which may carry a secret.
func buildName(ci connect.CI, in connect.Integration, run connect.Run, wanted []string) string {
	if run.CheckName != "" {
		return run.CheckName
	}
	var names []string
	for _, w := range wanted {
		if reports(ci, in, w) {
			_, name := checks.ParseName(w)
			names = append(names, name)
		}
	}
	if len(names) > 0 {
		return strings.Join(names, ", ")
	}
	return ci.Label()
}

// requiredCheckNames is the required checks of a land through rev
// (reviewChecksPolicy: the base's [checks], or with a policy.star the
// review's check(...) names), nil when the policy can't be read (names are
// then the connector's label).
func (s *Server) requiredCheckNames(ctx context.Context, rec *registry.Repo, rev *store.Review) []string {
	if s.settings == nil {
		return nil
	}
	p, err := s.reviewChecksPolicy(ctx, rec, rev)
	if err != nil || !p.Enabled {
		return nil
	}
	return p.Required
}

// requestReviewBuild asks ci to build a review's tip through the queue: it
// writes the request's row and delivers it now when this call can claim
// it. A request already delivered, or held by another server, is asked
// again directly, which finds the existing build (Request is idempotent).
func (s *Server) requestReviewBuild(ctx context.Context, rec *registry.Repo, in integrations.Integration, ci connect.CI, tip connect.Tip) (connect.Run, error) {
	ref := "refs/heads/" + tip.Branch
	tip.Event, tip.Ref = cirequests.EventReview, ref
	if s.ciRequests != nil {
		// Due a lease ahead: this call delivers it now, and the delivery job
		// only takes it over if this server dies first.
		r, _, err := s.ciRequests.Enqueue(ctx, cirequests.Request{RepoID: rec.ID, IntegrationID: in.ID, Event: cirequests.EventReview,
			Ref: ref, SHA: tip.SHA, ReviewID: tip.ReviewID, Stack: tip.Stack, NextAt: time.Now().Add(cirequests.Lease)})
		if err == nil {
			if claimed, ok, cerr := s.ciRequests.ClaimOne(ctx, r.ID); cerr == nil && ok {
				return s.deliverCIRequest(ctx, claimed)
			}
			tip.Delivery = r.ID
		}
	}
	run, err := ci.Request(ctx, connectIntegration(*rec, in), tip)
	if err != nil {
		s.noteConnectorErr(ctx, in, err)
		log.WarnContext(ctx, "CI request", "repo", rec.QualifiedName(), "integration", in.ID, "sha", tip.SHA, "err", err)
		return connect.Run{}, err
	}
	if run.CheckName != "" {
		s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: tip.SHA, CheckName: run.CheckName, Outcome: run.Outcome,
			URL: run.URL, ExternalID: run.ExternalID, StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, UpdatedAt: run.UpdatedAt})
	}
	return run, nil
}

// noteConnectorErr marks in broken when the service refused its
// credentials, and reports whether it did refuse them (true too when in
// was already broken).
func (s *Server) noteConnectorErr(ctx context.Context, in integrations.Integration, err error) bool {
	var ce *connect.Error
	if !errors.As(err, &ce) || !ce.Broken {
		return false
	}
	if in.Status == integrations.StatusBroken {
		return true
	}
	if serr := s.integrations.SetStatus(ctx, in.ID, integrations.StatusBroken, ce.Message); serr != nil {
		log.WarnContext(ctx, "mark CI integration broken", "integration", in.ID, "err", serr)
	}
	return true
}

// recordCheck writes one check update of integration in and tells the
// pages and automerge that the commit's checks changed.
func (s *Server) recordCheck(ctx context.Context, rec registry.Repo, in integrations.Integration, u connect.CheckUpdate) {
	s.recordCheckSummary(ctx, rec, in, u, "")
}

// recordCheckSummary is recordCheck with the builder's one-line summary.
// An update a connector tied to a check request (u.Request, from a
// Buildkite build GitStack started with one) is also that request's
// result.
func (s *Server) recordCheckSummary(ctx context.Context, rec registry.Repo, in integrations.Integration, u connect.CheckUpdate, summary string) {
	s.recordCheckResult(ctx, rec, in, u, summary, s.connectorResult(ctx, rec, in, u, summary))
}

// recordCheckResult is recordCheckSummary with res, when not nil, the
// result of a check request the update answers, recorded before anyone
// hears the checks changed.
func (s *Server) recordCheckResult(ctx context.Context, rec registry.Repo, in integrations.Integration, u connect.CheckUpdate, summary string, res *checks.Result) {
	if s.checkWrites == nil {
		return
	}
	if res != nil {
		if store := s.checkResults(); store != nil {
			if err := store.RecordResult(ctx, *res); err != nil {
				log.WarnContext(ctx, "record check result", "repo", rec.QualifiedName(), "request", res.RequestID, "err", err)
			}
		}
	}
	if err := s.checkWrites.Upsert(ctx, checks.Check{
		RepoID: rec.ID, CommitSHA: u.CommitSHA, Integration: in.ID, Kind: in.Kind, CheckName: u.CheckName,
		Outcome: u.Outcome, URL: u.URL, ExternalID: u.ExternalID, StartedAt: u.StartedAt, CompletedAt: u.CompletedAt, UpdatedAt: u.UpdatedAt,
		Summary: summary,
	}); err != nil {
		log.WarnContext(ctx, "record CI check", "repo", rec.QualifiedName(), "integration", in.ID, "err", err)
		return
	}
	s.publishChecksUpdated(ctx, rec.Namespace, rec.Name, u.CommitSHA)
	go s.evaluateRepoAutomerge(context.Background(), rec.Namespace, rec.Name)
	// A red (or green) on the base branch is the watcher's to judge, from
	// any builder.
	s.autorevertOnChecks(rec.Namespace, rec.Name, u.CommitSHA)
}

// ciHookPrefix starts every CI connector's webhook path:
// /hooks/{kind}/{integration}.
const ciHookPrefix = "/hooks/"

// isCIHookPath reports whether path is a CI connector's webhook, which
// authenticates by its own signature (exempt from session auth and CSRF).
func isCIHookPath(path string) bool {
	rest, ok := strings.CutPrefix(path, ciHookPrefix)
	if !ok {
		return false
	}
	kind, id, ok := strings.Cut(rest, "/")
	return ok && kind != "" && id != "" && !strings.Contains(id, "/") && kind != "github" && kind != "stripe"
}

// ciWebhookURL is the URL integration in's service delivers to.
func (s *Server) ciWebhookURL(in integrations.Integration) string {
	base := ""
	if s.cfg != nil {
		base = strings.TrimRight(s.cfg.PublicURL, "/")
	}
	return base + ciHookPrefix + url.PathEscape(in.Kind) + "/" + url.PathEscape(in.ID)
}

// handleCIWebhook serves POST /hooks/{kind}/{integration}: one delivery
// from a CI service. The integration is the one the URL names, and the
// delivery counts only once its connector verified it with that
// integration's secret; the payload never says which integration it is
// for. 404 for an unknown integration, 401 for a signature that does not
// verify, 403 when whoever made the signing secret no longer administers
// the repo (credential_creator.go).
func (s *Server) handleCIWebhook(w http.ResponseWriter, r *http.Request) {
	kind, id := chi.URLParam(r, "kind"), chi.URLParam(r, "integration")
	ci, ok := s.ciConnector(kind)
	if !ok || s.integrations == nil {
		writeErr(w, 404, "not_found", "no such webhook")
		return
	}
	in, found, err := s.integrations.Get(r.Context(), id)
	if err != nil {
		writeInternalErr(r.Context(), w, "integration_read", err)
		return
	}
	if !found || in.Kind != kind || in.Job != integrations.JobCI {
		writeErr(w, 404, "not_found", "no such webhook")
		return
	}
	rec, ok := s.repoByID(r.Context(), in.RepoID)
	if !ok {
		writeErr(w, 404, "not_found", "no such webhook")
		return
	}
	updates, err := ci.Webhook(r.Context(), connectIntegration(*rec, in), r)
	switch {
	case errors.Is(err, connect.ErrSignature):
		writeErr(w, 401, "bad_signature", "the delivery's signature does not verify with this webhook's signing secret")
		return
	case err != nil:
		writeErr(w, 400, "bad_delivery", err.Error())
		return
	}
	// Checked once the delivery verified, so the refusal tells no one
	// without the secret anything about who made it.
	admin, err := s.creatorAdministers(r.Context(), rec, in.SecretBy)
	if err != nil {
		log.WarnContext(r.Context(), "CI webhook secret creator lookup", "err", err)
		writeErr(w, http.StatusServiceUnavailable, "unavailable", "try again")
		return
	}
	if !admin {
		s.noteCreatorLapsed(r.Context(), rec, in.ID, "signing_secret", in.ID, in.SecretBy)
		refuseLapsedCredential(w, r, "secret_creator_not_admin", secretCreatorLapsedMsg)
		return
	}
	if err := s.integrations.NoteEvent(r.Context(), in.ID); err != nil {
		log.WarnContext(r.Context(), "note CI delivery", "integration", in.ID, "err", err)
	}
	for _, u := range updates {
		s.recordCheck(r.Context(), *rec, in, u)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "updates": len(updates)})
}

// repoByID is the registered repo with the stable id.
func (s *Server) repoByID(ctx context.Context, id string) (*registry.Repo, bool) {
	if s.integrations == nil {
		return nil, false
	}
	ns, name, ok, err := s.integrations.RepoName(ctx, id)
	if err != nil || !ok {
		return nil, false
	}
	rec, ok := s.repos.Get(ctx, ns, name)
	return rec, ok && rec.ID == id
}

// ciPollBatch caps the runs one pass reads per integration.
const ciPollBatch = 50

// StartCIPoll runs the poll of the builds still running, every
// cfg.CI.PollInterval: a build whose last report is older than the
// interval is read from its service again, so a delivery that never came
// does not leave a check pending for good. No-op without connectors.
func (s *Server) StartCIPoll(ctx context.Context) {
	if len(s.ciConnectors) == 0 || s.integrations == nil || s.checkWrites == nil {
		return
	}
	interval := s.cfg.CI.PollInterval
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	s.jobRunner().Start(ctx, jobs.Job{
		Name: "ci-poll", Scope: jobs.Cluster, Interval: interval,
		Run: func(ctx context.Context) { s.pollCIRuns(ctx, time.Now().Add(-interval)) },
	})
}

// pollCIRuns reads again every running build last reported before before.
func (s *Server) pollCIRuns(ctx context.Context, before time.Time) {
	for kind, ci := range s.ciConnectors {
		ints, err := s.integrations.OfKind(ctx, kind)
		if err != nil {
			log.WarnContext(ctx, "CI poll: list integrations", "kind", kind, "err", err)
			continue
		}
		for _, in := range ints {
			// A kind can also be an issue tracker's (GitHub's).
			if in.Status != integrations.StatusActive || in.Job != integrations.JobCI {
				continue
			}
			runs, err := s.checkWrites.Running(ctx, in.ID, before, ciPollBatch)
			if err != nil {
				log.WarnContext(ctx, "CI poll: list running", "integration", in.ID, "err", err)
				continue
			}
			// One poll per run: a build's step checks share its id.
			polled := map[string]bool{}
			for _, c := range runs {
				rec, ok := s.repos.Get(ctx, c.Namespace, c.Name)
				if !ok || rec.ID != in.RepoID || polled[c.CommitSHA+"\x00"+c.ExternalID] {
					continue
				}
				polled[c.CommitSHA+"\x00"+c.ExternalID] = true
				ups, err := ci.Poll(ctx, connectIntegration(*rec, in), connect.Run{ExternalID: c.ExternalID, CheckName: c.CheckName, CommitSHA: c.CommitSHA})
				if errors.Is(err, connect.ErrUnsupported) {
					// A connector with nothing to poll (webhook).
					break
				}
				if err != nil {
					broken := s.noteConnectorErr(ctx, in, err)
					log.WarnContext(ctx, "CI poll", "integration", in.ID, "run", c.ExternalID, "err", err)
					if broken {
						break
					}
					continue
				}
				for _, u := range ups {
					if u.CommitSHA == c.CommitSHA {
						s.recordCheck(ctx, *rec, in, u)
					}
				}
			}
		}
	}
}

// requestReviewCI is gs review ci's half for the CI connectors: it asks
// every CI integration of rec to build review reviewID's latest tip, any
// tip of the stack (they build what they are asked to, unlike GitHub
// Actions, which runs on what the mirror pushes). ok=false when rec has
// none; an error when the review is not open or has no patchset, or, when
// want is not "" (a lane's approved tip), when its tip is no longer want.
func (s *Server) requestReviewCI(ctx context.Context, rec *registry.Repo, reviewID, want string) (tip string, builds []ciBuild, failures []string, ok bool, err error) {
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil || len(ints) == 0 {
		return "", nil, nil, false, err
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if err != nil {
		return "", nil, nil, true, err
	}
	rv := loaded.Review
	if rv.Status != store.StatusOpen || len(rv.Patchsets) == 0 {
		return "", nil, nil, true, &gitserver.Refusal{Code: "review_not_open", Message: reviewID + " is not open"}
	}
	tip = rv.Patchsets[len(rv.Patchsets)-1].TipSHA
	if want != "" && want != tip {
		return "", nil, nil, true, &gitserver.Refusal{Code: "tip_moved",
			Message: reviewID + " has a new patchset since its CI was approved; approve it again"}
	}
	ids := make([]string, 0, len(ints))
	for _, in := range ints {
		if in.Status == integrations.StatusActive {
			ids = append(ids, in.ID)
		}
	}
	builds, failures = s.requestBuilds(ctx, rec, ids, s.ciTip(ctx, rec, reviewID, tip), true, s.requiredCheckNames(ctx, rec, &rv))
	return tip, builds, failures, true, nil
}

// retryFailed runs in's newest runs of sha again where they failed or were
// cancelled: their failed jobs only, for Buildkite (a failed step is
// retried while the others still run), and a new delivery for a webhook
// builder. Each run (one
// external id: a Buildkite build and its steps) is asked once, through
// its build's check when that failed too. done is false when there is
// nothing to retry, and the caller asks for a build as usual.
func (s *Server) retryFailed(ctx context.Context, rec *registry.Repo, in integrations.Integration, ci connect.CI, sha string) (run connect.Run, done bool, err error) {
	if s.checks == nil {
		return connect.Run{}, false, nil
	}
	by, err := s.checks.ChecksForCommits(ctx, rec.Namespace, rec.Name, []string{sha})
	if err != nil {
		return connect.Run{}, false, nil
	}
	var failed []checks.Check
	for _, c := range by[sha] {
		if c.Integration != in.ID {
			continue
		}
		if (c.Outcome == checks.OutcomeFail || c.Outcome == checks.OutcomeCancelled) && c.ExternalID != "" {
			failed = append(failed, c)
		}
	}
	// The build's check first (the shortest name), so it asks for every
	// failed step at once.
	slices.SortFunc(failed, func(a, b checks.Check) int { return len(a.CheckName) - len(b.CheckName) })
	asked := map[string]bool{}
	for _, c := range failed {
		if asked[c.ExternalID] {
			continue
		}
		asked[c.ExternalID] = true
		r, rerr := ci.Rerun(ctx, connectIntegration(*rec, in), connect.Run{ExternalID: c.ExternalID, CheckName: c.CheckName, CommitSHA: sha, URL: c.URL}, true)
		if rerr != nil {
			s.noteConnectorErr(ctx, in, rerr)
			log.WarnContext(ctx, "CI retry", "repo", rec.QualifiedName(), "integration", in.ID, "run", c.ExternalID, "err", rerr)
			return connect.Run{}, true, rerr
		}
		if r.CommitSHA == "" {
			r.CommitSHA = sha
		}
		if r.CheckName == "" {
			r.CheckName = c.CheckName
		}
		s.recordCheck(ctx, *rec, in, connect.CheckUpdate{CommitSHA: r.CommitSHA, CheckName: r.CheckName, Outcome: checks.OutcomeRunning,
			URL: r.URL, ExternalID: r.ExternalID, StartedAt: r.StartedAt, UpdatedAt: r.UpdatedAt})
		if run.CheckName == "" {
			run = r
		}
	}
	return run, len(asked) > 0, nil
}

// ConnectedCI is a CI integration just connected: what its owner pastes
// into the service. The fetch token is shown only now.
type ConnectedCI struct {
	Integration   integrations.Integration
	WebhookURL    string
	WebhookSecret string
	FetchToken    string
}

// CIConnectError is a refusal to connect, with the setup field at fault.
type CIConnectError struct {
	Status        int
	Code, Message string
	Field         string
}

func (e *CIConnectError) Error() string { return e.Message }

// ConnectCI connects rec to the CI service kind with the connect form's
// values: the connector checks them with the service first, then the
// integration is stored with its secrets sealed, a webhook signing secret
// and a fetch token made, and the change audited. The caller is a repo
// owner (the routes check).
func (s *Server) ConnectCI(ctx context.Context, actor *users.User, rec *registry.Repo, kind string, values map[string]string) (ConnectedCI, error) {
	ci, ok := s.ciConnector(kind)
	if !ok || s.integrations == nil {
		return ConnectedCI{}, &CIConnectError{Status: 404, Code: "unknown_connector", Message: "this server cannot connect " + kind}
	}
	settings, secrets := map[string]string{}, map[string]string{}
	for _, f := range ci.Setup() {
		if f.Secret {
			secrets[f.Key] = strings.TrimSpace(values[f.Key])
		} else {
			settings[f.Key] = strings.TrimSpace(values[f.Key])
		}
	}
	v, err := ci.Validate(ctx, settings, secrets)
	if err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) {
			return ConnectedCI{}, &CIConnectError{Status: 422, Code: "invalid_settings", Message: ce.Message, Field: ce.Field}
		}
		return ConnectedCI{}, &CIConnectError{Status: 502, Code: "service_unreachable", Message: ci.Label() + " did not answer. Try again."}
	}
	hookSecret, err := auth.NewToken()
	if err != nil {
		return ConnectedCI{}, err
	}
	secrets[connect.WebhookSecret] = hookSecret
	in, err := s.integrations.Create(ctx, integrations.Integration{
		RepoID: rec.ID, Kind: kind, Job: integrations.JobCI, RemoteID: v.RemoteID,
		Settings: v.Settings, Secrets: secrets, CreatedBy: actor.ULID,
	})
	if errors.Is(err, integrations.ErrDuplicate) {
		return ConnectedCI{}, &CIConnectError{Status: 409, Code: "already_connected", Message: "This repository is already connected to " + v.RemoteID + "."}
	}
	if err != nil {
		return ConnectedCI{}, err
	}
	token, _, err := s.integrations.NewToken(ctx, in.ID, integrations.TokenFetch, actor.ULID, defaultTokenSpec(kind))
	if err != nil {
		return ConnectedCI{}, err
	}
	s.RecordAuditAs(ctx, actor.ULID, "integration.connect", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": in.ID, "kind": kind, "remote": v.RemoteID})
	return ConnectedCI{Integration: in, WebhookURL: s.ciWebhookURL(in), WebhookSecret: hookSecret, FetchToken: token}, nil
}

// ciIntegrationOf is rec's integration id, or an error a 404 answers.
func (s *Server) ciIntegrationOf(ctx context.Context, rec *registry.Repo, id string) (integrations.Integration, error) {
	if s.integrations == nil {
		return integrations.Integration{}, integrations.ErrNotFound
	}
	in, ok, err := s.integrations.Get(ctx, id)
	if err != nil {
		return integrations.Integration{}, err
	}
	if !ok || in.RepoID != rec.ID || in.Job != integrations.JobCI {
		return integrations.Integration{}, integrations.ErrNotFound
	}
	return in, nil
}

// DisconnectCI removes rec's integration id, its tokens and its checks,
// audited.
func (s *Server) DisconnectCI(ctx context.Context, actor *users.User, rec *registry.Repo, id string) error {
	in, err := s.ciIntegrationOf(ctx, rec, id)
	if err != nil {
		return err
	}
	if err := s.integrations.Delete(ctx, in.ID); err != nil {
		return err
	}
	s.RecordAuditAs(ctx, actor.ULID, "integration.disconnect", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": in.ID, "kind": in.Kind, "remote": in.RemoteID})
	return nil
}

// defaultTokenSpec is the token a new integration of kind gets: fetch,
// and for a webhook integration, which reports through the checks API, or
// a GitHub builder, whose workflow reports labels and findings there,
// checks too.
func defaultTokenSpec(kind string) integrations.TokenSpec {
	if kind == kindWebhook || kind == checks.KindGitHub {
		return integrations.TokenSpec{Scopes: []string{integrations.ScopeFetch, integrations.ScopeChecks}}
	}
	return integrations.TokenSpec{Scopes: []string{integrations.ScopeFetch}}
}

// kindWebhook is the webhook connector's kind (connect/webhook).
const kindWebhook = checks.KindWebhook

// verifiesInbound reports whether a CI integration of kind verifies the
// deliveries it receives (/hooks/{kind}/{id}) with its signing secret.
// The webhook connector's secret only signs what GitStack sends: its
// builder reports through the checks API with the token.
func verifiesInbound(kind string) bool { return kind != kindWebhook }

// ErrTokenSpec is a token spec Normalize refused, with why.
type ErrTokenSpec struct{ Err error }

func (e *ErrTokenSpec) Error() string { return e.Err.Error() }

// NewCIFetchToken replaces the token of rec's integration id with one
// carrying spec's rights and returns it, the only time it is shown,
// audited. A webhook integration's token always keeps checks.
func (s *Server) NewCIFetchToken(ctx context.Context, actor *users.User, rec *registry.Repo, id string, spec integrations.TokenSpec) (string, error) {
	in, err := s.ciIntegrationOf(ctx, rec, id)
	if err != nil {
		return "", err
	}
	if in.Kind == kindWebhook {
		spec.Scopes = append(spec.Scopes, integrations.ScopeChecks)
	}
	norm, err := spec.Normalize()
	if err != nil {
		return "", &ErrTokenSpec{Err: err}
	}
	token, _, err := s.integrations.NewToken(ctx, in.ID, integrations.TokenFetch, actor.ULID, norm)
	if err != nil {
		return "", err
	}
	s.RecordAuditAs(ctx, actor.ULID, "integration.fetch_token", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": in.ID, "scopes": norm.Scopes, "branches": norm.Branches})
	return token, nil
}

// NewCIWebhookSecret replaces the webhook signing secret of rec's
// integration id and returns it, audited and recorded as actor's.
// Deliveries signed with the old one stop verifying at once.
func (s *Server) NewCIWebhookSecret(ctx context.Context, actor *users.User, rec *registry.Repo, id string) (string, error) {
	in, err := s.ciIntegrationOf(ctx, rec, id)
	if err != nil {
		return "", err
	}
	secret, err := auth.NewToken()
	if err != nil {
		return "", err
	}
	in.Secrets[connect.WebhookSecret] = secret
	if err := s.integrations.SetSecrets(ctx, in.ID, in.Secrets, actor.ULID); err != nil {
		return "", err
	}
	s.RecordAuditAs(ctx, actor.ULID, "integration.webhook_secret", "repo", rec.ID, map[string]any{"repo": rec.QualifiedName(), "integration": in.ID})
	return secret, nil
}

// CIIntegrationView is one integration as the settings page and the API
// show it: never its API token nor its signing secret, which connecting
// and making a new one show once.
type CIIntegrationView struct {
	ID            string   `json:"id"`
	Kind          string   `json:"kind"`
	Label         string   `json:"label"`
	Remote        string   `json:"remote"`
	Checks        []string `json:"checks"`
	Status        string   `json:"status"`
	StatusDetail  string   `json:"status_detail,omitempty"`
	LastEventAt   string   `json:"last_event_at,omitempty"`
	WebhookURL    string   `json:"webhook_url"`
	FetchTokenAt  string   `json:"fetch_token_created_at,omitempty"`
	FetchUsedAt   string   `json:"fetch_token_last_used_at,omitempty"`
	TokenScopes   []string `json:"token_scopes,omitempty"`
	TokenBranches []string `json:"token_branches,omitempty"`
	// TokenCreatorNotAdmin and SecretCreatorNotAdmin: whoever made the
	// token, or the signing secret deliveries are verified with, no longer
	// administers the repo, so it is refused until replaced.
	TokenCreatorNotAdmin  bool   `json:"token_creator_not_admin,omitempty"`
	SecretCreatorNotAdmin bool   `json:"secret_creator_not_admin,omitempty"`
	CreatedAt             string `json:"created_at"`
}

// CIIntegrations is rec's CI integrations as the settings page shows them
// to an owner.
func (s *Server) CIIntegrations(ctx context.Context, rec *registry.Repo) ([]CIIntegrationView, error) {
	if s.integrations == nil || rec == nil {
		return nil, nil
	}
	all, err := s.integrations.ForRepo(ctx, rec.ID)
	if err != nil {
		return nil, err
	}
	out := make([]CIIntegrationView, 0, len(all))
	for _, in := range all {
		ci, ok := s.ciConnector(in.Kind)
		if !ok || in.Job != integrations.JobCI {
			continue
		}
		v := CIIntegrationView{ID: in.ID, Kind: in.Kind, Label: ci.Label(), Remote: in.RemoteID,
			Checks: ci.CheckNames(connectIntegration(*rec, in)), Status: in.Status, StatusDetail: in.StatusDetail,
			LastEventAt: in.LastEventAt, WebhookURL: s.ciWebhookURL(in), CreatedAt: in.CreatedAt}
		if toks, err := s.integrations.Tokens(ctx, in.ID); err == nil {
			for _, t := range toks {
				if t.Kind == integrations.TokenFetch {
					v.FetchTokenAt, v.FetchUsedAt = t.CreatedAt, t.LastUsedAt
					v.TokenScopes, v.TokenBranches = t.Scopes, t.Branches
					v.TokenCreatorNotAdmin = s.creatorLapsed(ctx, rec, "token", t.CreatedBy)
				}
			}
		}
		// Only a secret that verifies deliveries to GitStack is refused; a
		// webhook builder's signs what GitStack sends it.
		v.SecretCreatorNotAdmin = verifiesInbound(in.Kind) && s.creatorLapsed(ctx, rec, "signing_secret", in.SecretBy)
		out = append(out, v)
	}
	return out, nil
}

// creatorLapsed reports whether creator, who made one of rec's
// credentials (kind), no longer administers rec, for the settings page. A
// failed read is logged and is not a lapse.
func (s *Server) creatorLapsed(ctx context.Context, rec *registry.Repo, kind, creator string) bool {
	admin, err := s.creatorAdministers(ctx, rec, creator)
	if err != nil {
		log.WarnContext(ctx, "CI credential creator lookup", "repo", rec.QualifiedName(), "credential", kind, "err", err)
		return false
	}
	return !admin
}

// connectorRunsChecks reports whether the caller may start a CI
// integration's build of agg's tip from the review page (Run checks): the
// caller writes to rec, the review is open and not on a contributor's lane
// (whose CI runs on an approval), and a required check that has not
// reported is one an active CI integration of rec reports. Run it after
// decorateCheckCapability, whose Checks it reads.
func (s *Server) connectorRunsChecks(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, callerULID string) bool {
	if agg == nil || agg.Checks == nil || callerULID == "" || agg.Status != store.StatusOpen || len(agg.Patchsets) == 0 {
		return false
	}
	if refs.IsLaneKey(agg.BranchName) || agg.Origin == "github-pr" {
		// A lane's CI runs on a writer's approval (can_approve_ci) or land,
		// and a pull request's on a writer's approval (gs review ci).
		return false
	}
	var missing []string
	for _, row := range agg.Checks.Required {
		if row.State == aggregate.CheckMissing {
			missing = append(missing, row.Name)
		}
	}
	if len(missing) == 0 {
		return false
	}
	if caller, ok := s.users.ByULID(ctx, callerULID); !ok || !authz.CanWrite(s.withOrgMemberships(ctx, caller), rec) {
		return false
	}
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil {
		return false
	}
	for _, in := range ints {
		if in.Status != integrations.StatusActive {
			continue
		}
		ci, _ := s.ciConnector(in.Kind)
		for _, m := range missing {
			if reports(ci, connectIntegration(*rec, in), m) {
				return true
			}
		}
	}
	return false
}

// runConnectorChecks is Run checks for a repo whose required checks a CI
// integration reports: it asks the integrations to build the review's
// latest tip and answers 202 with the builds. It reports false, writing
// nothing, when rec has no CI integration that reports a required check.
func (s *Server) runConnectorChecks(w http.ResponseWriter, r *http.Request, rec *registry.Repo, policy checkpolicy.Policy, reviewID string) bool {
	ctx := r.Context()
	ints, err := s.repoCIIntegrations(ctx, rec)
	if err != nil || len(ints) == 0 {
		return false
	}
	covers := false
	for _, in := range ints {
		ci, _ := s.ciConnector(in.Kind)
		for _, name := range policy.Required {
			covers = covers || reports(ci, connectIntegration(*rec, in), name)
		}
	}
	if !covers {
		return false
	}
	tip, builds, failures, _, err := s.requestReviewCI(ctx, rec, reviewID, "")
	var refused *gitserver.Refusal
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		writeErr(w, 404, "unknown_review_id", "no such review")
		return true
	case errors.As(err, &refused):
		writeErr(w, 409, "not_open", refused.Message)
		return true
	case err != nil:
		writeInternalErr(r.Context(), w, "ci_request", err)
		return true
	case len(builds) == 0:
		writeErrDetails(w, 409, "checks_dispatch_failed", "starting the checks failed: "+strings.Join(failures, "; "),
			map[string]any{"review_id": reviewID, "tip_sha": tip})
		return true
	}
	already := true
	for _, b := range builds {
		already = already && b.Existing
	}
	writeJSON(w, http.StatusAccepted, map[string]any{
		"review_id": reviewID, "tip_sha": tip, "checks": policy.Required, "already_started": already, "builds": builds,
	})
	return true
}
