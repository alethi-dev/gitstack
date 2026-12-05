// Package buildkite is Buildkite behind connect.CI
// (docs/design/2026-10-03-connectors.md, CI connectors: Buildkite first).
//
// An integration is one Buildkite pipeline. GitStack asks it to build a
// commit with Buildkite's create-build API, the build runs on the
// customer's own agents, which clone from GitStack with the integration's
// read-only fetch token, and Buildkite reports back through a webhook
// notification signed with the integration's secret. The build is one
// check named after the pipeline. The connector only ever calls
// api.buildkite.com (BaseURL, which only operator config changes, for the
// sandbox's stand-in and tests), with the integration's API token.
package buildkite

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/connect"
)

// APIURL is Buildkite's REST API, the one host the connector calls.
const APIURL = "https://api.buildkite.com"

// Setting and secret keys.
const (
	SettingOrganization = "organization"
	SettingPipeline     = "pipeline"
	SecretAPIToken      = "api_token"
)

// Build meta-data keys GitStack sets on the builds it creates, so it finds
// its own build for a commit before it creates another.
const (
	MetaIntegration = "gitstack_integration"
	MetaReview      = "gitstack_review"
	// MetaEvent and MetaRef tell builds of one commit for different
	// events apart (a main build and a tag build of the same commit).
	MetaEvent = "gitstack_event"
	MetaRef   = "gitstack_ref"
	// MetaRequest is the check request a build answers
	// (connect.CheckRequest.ID), on the builds RequestChecks makes.
	MetaRequest = "gitstack_request"
)

// eventOf is tip's event, review when unset.
func eventOf(tip connect.Tip) string {
	if tip.Event == "" {
		return "review"
	}
	return tip.Event
}

// sameRequest reports whether b is the build GitStack made for tip: same
// commit, event and ref. Builds from before events were recorded are
// review builds.
func sameRequest(b build, tip connect.Tip) bool {
	ev := b.MetaData[MetaEvent]
	if ev == "" {
		ev = "review"
	}
	if b.Commit != tip.SHA || ev != eventOf(tip) {
		return false
	}
	ref := b.MetaData[MetaRef]
	return ref == "" || tip.Ref == "" || ref == tip.Ref
}

// The scopes the API token needs: reading builds (finding an existing
// build, polling) and creating them.
var requiredScopes = []string{"read_builds", "write_builds"}

// SignatureWindow is how far a delivery's signed timestamp may be from
// now. Buildkite's docs suggest five minutes.
const SignatureWindow = 5 * time.Minute

// maxBody caps what the connector reads of a response or a delivery.
const maxBody = 1 << 20

// CI is the Buildkite connector.
type CI struct {
	// BaseURL is APIURL unless operator config points it at a stand-in.
	BaseURL string
	// Client makes the API calls; nil is a client with a 20-second
	// timeout.
	Client *http.Client
	// Now is the clock the signature window reads; nil is time.Now.
	Now func() time.Time
}

var (
	_ connect.CI          = CI{}
	_ connect.SetupReader = CI{}
)

// SetupExitCode is the exit status a step exits with when it failed while
// it only set up: installing a tool, starting a service. A pipeline's
// scripts promise it (marketing/content/docs/08-ci-with-buildkite.md),
// and use it for nothing else. 75 is sysexits' EX_TEMPFAIL, "try again later".
const SetupExitCode = 75

func (c CI) base() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return APIURL
}

func (c CI) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return &http.Client{Timeout: 20 * time.Second}
}

func (c CI) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (CI) Kind() string  { return checks.KindBuildkite }
func (CI) Label() string { return "Buildkite" }

func (CI) Setup() []connect.Field {
	return []connect.Field{
		{Key: SettingOrganization, Label: "Organization slug", Placeholder: "acme-inc",
			Help: "From your Buildkite URL: buildkite.com/<organization>/<pipeline>."},
		{Key: SettingPipeline, Label: "Pipeline slug", Placeholder: "api"},
		{Key: SecretAPIToken, Label: "API token", Secret: true,
			Help: "An API access token with the read_builds and write_builds scopes."},
	}
}

// slugRe is a Buildkite organization or pipeline slug.
var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,99}$`)

// Validate checks the slugs, that the API token has the scopes, and that
// it can read the pipeline's builds.
func (c CI) Validate(ctx context.Context, settings, secrets map[string]string) (connect.Validated, error) {
	org := strings.ToLower(strings.TrimSpace(settings[SettingOrganization]))
	pipeline := strings.ToLower(strings.TrimSpace(settings[SettingPipeline]))
	token := strings.TrimSpace(secrets[SecretAPIToken])
	switch {
	case !slugRe.MatchString(org):
		return connect.Validated{}, &connect.Error{Field: SettingOrganization, Message: "Enter the organization slug from your Buildkite URL."}
	case !slugRe.MatchString(pipeline):
		return connect.Validated{}, &connect.Error{Field: SettingPipeline, Message: "Enter the pipeline slug from your Buildkite URL."}
	case token == "":
		return connect.Validated{}, &connect.Error{Field: SecretAPIToken, Message: "Enter a Buildkite API token."}
	}
	var tok struct {
		Scopes []string `json:"scopes"`
	}
	if err := c.call(ctx, token, http.MethodGet, "/v2/access-token", nil, nil, &tok); err != nil {
		return connect.Validated{}, fieldErr(err, SecretAPIToken)
	}
	var missing []string
	for _, s := range requiredScopes {
		if !slices.Contains(tok.Scopes, s) {
			missing = append(missing, s)
		}
	}
	if len(missing) > 0 {
		return connect.Validated{}, &connect.Error{Field: SecretAPIToken,
			Message: "The API token is missing the " + strings.Join(missing, " and ") + " scope. Make a token with read_builds and write_builds."}
	}
	var builds []build
	q := url.Values{"per_page": {"1"}}
	if err := c.call(ctx, token, http.MethodGet, pipelinePath(org, pipeline)+"/builds", q, nil, &builds); err != nil {
		return connect.Validated{}, fieldErr(err, SettingPipeline)
	}
	return connect.Validated{
		Settings: map[string]string{SettingOrganization: org, SettingPipeline: pipeline},
		RemoteID: org + "/" + pipeline,
	}, nil
}

// fieldErr puts a refusal on field.
func fieldErr(err error, field string) error {
	var ce *connect.Error
	if errors.As(err, &ce) && ce.Field == "" {
		ce.Field = field
	}
	return err
}

// CheckNames is the pipeline, each build's check, and "<pipeline>/*":
// each command step with a key reports its own check, <pipeline>/<key>.
// A step without a key reports only through the build's check, since its
// label can change from one build to the next.
func (CI) CheckNames(in connect.Integration) []string {
	if p := in.Settings[SettingPipeline]; p != "" {
		return []string{p, p + "/*"}
	}
	return nil
}

func pipelinePath(org, pipeline string) string {
	return "/v2/organizations/" + url.PathEscape(org) + "/pipelines/" + url.PathEscape(pipeline)
}

// build is the part of Buildkite's build object the connector reads.
type build struct {
	ID         string            `json:"id"`
	Number     int64             `json:"number"`
	State      string            `json:"state"`
	Blocked    bool              `json:"blocked"`
	Commit     string            `json:"commit"`
	Branch     string            `json:"branch"`
	WebURL     string            `json:"web_url"`
	MetaData   map[string]string `json:"meta_data"`
	Message    string            `json:"message"`
	Env        map[string]string `json:"env"`
	CreatedAt  string            `json:"created_at"`
	Scheduled  string            `json:"scheduled_at"`
	StartedAt  string            `json:"started_at"`
	FinishedAt string            `json:"finished_at"`
	Pipeline   *struct {
		Slug string `json:"slug"`
	} `json:"pipeline"`
	Jobs []job `json:"jobs"`
}

// job is the part of a build's job the connector reads.
type job struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Name       string `json:"name"`
	StepKey    string `json:"step_key"`
	State      string `json:"state"`
	WebURL     string `json:"web_url"`
	Retried    bool   `json:"retried"`
	SoftFailed bool   `json:"soft_failed"`
	// ExitStatus is the command's exit status, nil until it finished (and
	// for a job that never ran).
	ExitStatus *int   `json:"exit_status"`
	CreatedAt  string `json:"created_at"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`
}

// JobOutcome reads a command job's state as a check outcome, the way
// Outcome reads a build's: a soft failure is allowed to fail, so it
// counts as passing (skipped); a step that never ran (skipped, or broken
// by a failed dependency) or was canceled is no result, which a new run
// replaces.
func JobOutcome(state string, softFailed bool) checks.Outcome {
	switch state {
	case "passed":
		return checks.OutcomePass
	case "failed", "timed_out", "timing_out", "waiting_failed", "blocked_failed", "unblocked_failed", "expired":
		if softFailed {
			return checks.OutcomeSkipped
		}
		return checks.OutcomeFail
	case "skipped", "broken", "canceled", "canceling":
		return checks.OutcomeCancelled
	}
	return checks.OutcomeRunning
}

// stepUpdate is j's check, <pipeline>/<key>, on build b; false for a job
// that reports none (not a command step, or no key).
func (b build) stepUpdate(pipeline string, j job) (connect.CheckUpdate, bool) {
	if j.Type != "script" || j.StepKey == "" || !isCommitID(b.Commit) {
		return connect.CheckUpdate{}, false
	}
	var best time.Time
	for _, s := range []string{b.CreatedAt, j.CreatedAt, j.StartedAt, j.FinishedAt} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.After(best) {
			best = t
		}
	}
	u := connect.CheckUpdate{CommitSHA: b.Commit, CheckName: pipeline + "/" + j.StepKey, Outcome: JobOutcome(j.State, j.SoftFailed),
		URL: j.WebURL, ExternalID: strconv.FormatInt(b.Number, 10), StartedAt: j.StartedAt, CompletedAt: j.FinishedAt}
	// A request's checks are its pipeline's step keys.
	if u.Request = b.MetaData[MetaRequest]; u.Request != "" {
		u.RequestCheck = j.StepKey
	}
	if u.URL == "" {
		u.URL = b.WebURL
	}
	if !best.IsZero() {
		u.UpdatedAt = checks.Stamp(best)
	}
	return u, true
}

// updates are build b's checks: the build's, then each keyed step's, from
// the step's newest job (a retry replaces the job it retried).
func (b build) updates(pipeline string) []connect.CheckUpdate {
	out := []connect.CheckUpdate{b.update(pipeline)}
	idx := map[string]int{}
	for _, j := range b.Jobs {
		u, ok := b.stepUpdate(pipeline, j)
		if !ok {
			continue
		}
		if i, seen := idx[u.CheckName]; seen {
			if !j.Retried {
				out[i] = u
			}
			continue
		}
		idx[u.CheckName] = len(out)
		out = append(out, u)
	}
	return out
}

// retryable reports whether Buildkite retries the job: a command job
// that failed, timed out or was canceled, not retried already.
func (j job) retryable() bool {
	if j.Type != "script" || j.Retried {
		return false
	}
	switch j.State {
	case "failed", "timed_out", "canceled":
		return true
	}
	return false
}

// Outcome reads a build's state (Buildkite's build states: scheduled,
// running, passed, failed, blocked, canceled, canceling, skipped,
// not_run, waiting, waiting_failed, and creating and failing on the way).
// A build stopped at a block step (blocked) still has work to do, so it
// is running. A skipped build (Buildkite skipped it for a newer one) or a
// canceled one (Cancel checks, a newer main build, or someone in
// Buildkite) did not finish testing: no result, and a new request builds
// the commit again. A state Buildkite adds later reads as running, so it
// never passes a land before someone looks.
func Outcome(state string, blocked bool) checks.Outcome {
	if blocked && state != "failed" && state != "canceled" {
		return checks.OutcomeRunning
	}
	switch state {
	case "passed":
		return checks.OutcomePass
	case "failed", "not_run", "waiting_failed":
		return checks.OutcomeFail
	case "skipped", "canceled", "canceling":
		return checks.OutcomeCancelled
	}
	return checks.OutcomeRunning
}

// unfinished reports whether a build of state stopped without testing
// everything (skipped or canceled), so a new request builds again.
func unfinished(state string) bool {
	return state == "skipped" || state == "canceled" || state == "canceling"
}

// latest is the build's newest timestamp, which orders reports of one
// check: a later build, or a later state of the same build, has a later
// one. It is RFC 3339 in UTC, "" when the build has none.
func (b build) latest() string {
	var best time.Time
	for _, s := range []string{b.CreatedAt, b.Scheduled, b.StartedAt, b.FinishedAt} {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil && t.After(best) {
			best = t
		}
	}
	if best.IsZero() {
		return ""
	}
	return checks.Stamp(best)
}

func (b build) run(pipeline string) connect.Run {
	return connect.Run{ExternalID: strconv.FormatInt(b.Number, 10), URL: b.WebURL, CheckName: pipeline,
		Outcome: Outcome(b.State, b.Blocked), CommitSHA: b.Commit, StartedAt: b.StartedAt, CompletedAt: b.FinishedAt,
		UpdatedAt: b.latest()}
}

func (b build) update(pipeline string) connect.CheckUpdate {
	u := connect.CheckUpdate{CommitSHA: b.Commit, CheckName: pipeline, Outcome: Outcome(b.State, b.Blocked),
		URL: b.WebURL, ExternalID: strconv.FormatInt(b.Number, 10), StartedAt: b.StartedAt, CompletedAt: b.FinishedAt,
		UpdatedAt: b.latest()}
	// The build as a whole answers a listed check named after the
	// pipeline, if the request lists one.
	if u.Request = b.MetaData[MetaRequest]; u.Request != "" {
		u.RequestCheck = pipeline
	}
	return u
}

// Request finds the build GitStack made of tip.SHA for this integration,
// or creates one. A skipped or canceled build is no build: it did not
// finish testing.
func (c CI) Request(ctx context.Context, in connect.Integration, tip connect.Tip) (connect.Run, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if org == "" || pipeline == "" || token == "" {
		return connect.Run{}, &connect.Error{Message: "the Buildkite integration is missing its pipeline or API token", Broken: true}
	}
	var found []build
	q := url.Values{"commit": {tip.SHA}, "meta_data[" + MetaIntegration + "]": {in.ID}, "per_page": {"20"}}
	if err := c.call(ctx, token, http.MethodGet, pipelinePath(org, pipeline)+"/builds", q, nil, &found); err != nil {
		return connect.Run{}, err
	}
	for _, b := range found {
		if sameRequest(b, tip) && !unfinished(b.State) {
			r := b.run(pipeline)
			r.Existing = true
			return r, nil
		}
	}
	body := map[string]any{
		"commit":  tip.SHA,
		"branch":  tip.Branch,
		"message": buildMessage(tip),
		"env": map[string]string{
			"GITSTACK_REPO":     in.Repo.QualifiedName(),
			"GITSTACK_REVIEW":   tip.ReviewID,
			"GITSTACK_STACK":    tip.Stack,
			"GITSTACK_EVENT":    eventOf(tip),
			"GITSTACK_REF":      tip.Ref,
			"GITSTACK_DELIVERY": tip.Delivery,
		},
		"meta_data": map[string]string{MetaIntegration: in.ID, MetaReview: tip.ReviewID, MetaEvent: eventOf(tip), MetaRef: tip.Ref},
		// GitStack asked for this commit on purpose; the pipeline's branch
		// filters are for the builds its own triggers start.
		"ignore_pipeline_branch_filters": true,
	}
	if tip.AuthorName != "" && tip.AuthorEmail != "" {
		body["author"] = map[string]string{"name": tip.AuthorName, "email": tip.AuthorEmail}
	}
	var created build
	if err := c.call(ctx, token, http.MethodPost, pipelinePath(org, pipeline)+"/builds", nil, body, &created); err != nil {
		return connect.Run{}, err
	}
	if created.Commit == "" {
		created.Commit = tip.SHA
	}
	return created.run(pipeline), nil
}

// RequestChecks finds the build GitStack made for req, or creates one of
// req.Target.SHA. The build carries the request in its environment
// (GITSTACK_REQUEST, GITSTACK_CHECKS as a JSON list of names,
// GITSTACK_TARGET, GITSTACK_REVIEW, GITSTACK_BASE, beside the variables
// every build gets) and its meta-data, so its results name the request
// (CheckUpdate.Request) and a retry finds it rather than building twice.
// Each listed check is the step whose key is its name.
func (c CI) RequestChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest) (connect.Run, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if org == "" || pipeline == "" || token == "" {
		return connect.Run{}, &connect.Error{Message: "the Buildkite integration is missing its pipeline or API token", Broken: true}
	}
	if b, ok, err := c.requestBuild(ctx, in, req); err != nil {
		return connect.Run{}, err
	} else if ok && !unfinished(b.State) {
		r := b.run(pipeline)
		r.Existing = true
		return r, nil
	}
	names, err := json.Marshal(req.CheckNames())
	if err != nil {
		return connect.Run{}, err
	}
	t := req.Target
	branch := req.Branch
	if branch == "" {
		branch = strings.TrimPrefix(strings.TrimPrefix(t.Ref, "refs/heads/"), "refs/tags/")
	}
	body := map[string]any{
		"commit":  t.SHA,
		"branch":  branch,
		"message": checksMessage(req),
		"env": map[string]string{
			"GITSTACK_REPO":     in.Repo.QualifiedName(),
			"GITSTACK_REVIEW":   t.Review,
			"GITSTACK_STACK":    t.Stack,
			"GITSTACK_EVENT":    connect.EventChecks,
			"GITSTACK_REF":      t.Ref,
			"GITSTACK_DELIVERY": req.Delivery,
			"GITSTACK_REQUEST":  req.ID,
			"GITSTACK_CHECKS":   string(names),
			"GITSTACK_TARGET":   t.Kind,
			"GITSTACK_BASE":     t.Base,
		},
		"meta_data": map[string]string{MetaIntegration: in.ID, MetaReview: t.Review, MetaEvent: connect.EventChecks,
			MetaRef: t.Ref, MetaRequest: req.ID},
		"ignore_pipeline_branch_filters": true,
	}
	var created build
	if err := c.call(ctx, token, http.MethodPost, pipelinePath(org, pipeline)+"/builds", nil, body, &created); err != nil {
		return connect.Run{}, err
	}
	if created.Commit == "" {
		created.Commit = t.SHA
	}
	return created.run(pipeline), nil
}

// requestBuild is the newest build this integration made for req, false
// when there is none.
func (c CI) requestBuild(ctx context.Context, in connect.Integration, req connect.CheckRequest) (build, bool, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	var found []build
	q := url.Values{"commit": {req.Target.SHA}, "meta_data[" + MetaRequest + "]": {req.ID}, "per_page": {"20"}}
	if err := c.call(ctx, token, http.MethodGet, pipelinePath(org, pipeline)+"/builds", q, nil, &found); err != nil {
		return build{}, false, err
	}
	for _, b := range found {
		if b.ownedBy(in.ID) && b.MetaData[MetaRequest] == req.ID {
			return b, true, nil
		}
	}
	return build{}, false, nil
}

// CancelChecks cancels the build req started: run's, or the one found by
// the request's meta-data when run has none. A build that finished, or
// none at all, is nothing to stop.
func (c CI) CancelChecks(ctx context.Context, in connect.Integration, req connect.CheckRequest, run connect.Run) error {
	if run.ExternalID == "" {
		b, ok, err := c.requestBuild(ctx, in, req)
		if err != nil || !ok {
			return err
		}
		run = b.run(in.Settings[SettingPipeline])
	}
	if _, err := c.Cancel(ctx, in, run); err != nil && !errors.Is(err, connect.ErrNotRunning) {
		return err
	}
	return nil
}

// checksMessage is a check request's build title in Buildkite.
func checksMessage(req connect.CheckRequest) string {
	t := req.Target
	switch {
	case t.Kind == connect.TargetReview && req.Title != "":
		return req.Title + " (" + t.Review + ")"
	case t.Kind == connect.TargetReview:
		return "GitStack " + t.Review
	case t.Kind == connect.TargetPush:
		return "push to " + strings.TrimPrefix(strings.TrimPrefix(t.Ref, "refs/heads/"), "refs/tags/")
	}
	return "GitStack checks"
}

// buildMessage is the build's title in Buildkite: the review's title and
// id, or what a main, push or tag build is of.
func buildMessage(tip connect.Tip) string {
	short := strings.TrimPrefix(strings.TrimPrefix(tip.Ref, "refs/heads/"), "refs/tags/")
	switch eventOf(tip) {
	case "main":
		return short + " after a land"
	case "push":
		return "push to " + short
	case "tag":
		return "tag " + short
	}
	switch {
	case tip.Title != "" && tip.ReviewID != "":
		return tip.Title + " (" + tip.ReviewID + ")"
	case tip.Title != "":
		return tip.Title
	case tip.ReviewID != "":
		return "GitStack " + tip.ReviewID
	}
	return "GitStack build"
}

// Rerun runs run's build again. With failedOnly it retries the build's
// failed, timed-out and canceled jobs (only the step's, for a step check,
// <pipeline>/<key>), even while other jobs still run, which keeps the
// build number; with nothing to retry, or without failedOnly, it rebuilds
// a finished build, which makes a new one, and leaves a running one be.
func (c CI) Rerun(ctx context.Context, in connect.Integration, run connect.Run, failedOnly bool) (connect.Run, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if _, err := strconv.ParseInt(run.ExternalID, 10, 64); err != nil {
		return connect.Run{}, &connect.Error{Message: "the check has no Buildkite build to re-run"}
	}
	buildPath := pipelinePath(org, pipeline) + "/builds/" + run.ExternalID
	var b build
	if err := c.call(ctx, token, http.MethodGet, buildPath, nil, nil, &b); err != nil {
		return connect.Run{}, err
	}
	stepKey := ""
	if k, ok := strings.CutPrefix(run.CheckName, pipeline+"/"); ok {
		stepKey = k
	}
	if failedOnly {
		retried := 0
		for _, j := range b.Jobs {
			if !j.retryable() || (stepKey != "" && j.StepKey != stepKey) {
				continue
			}
			var nj job
			if err := c.call(ctx, token, http.MethodPut, buildPath+"/jobs/"+url.PathEscape(j.ID)+"/retry", nil, nil, &nj); err != nil {
				return connect.Run{}, err
			}
			retried++
		}
		if retried > 0 {
			// Running again from now: the retry is newer than the
			// result it replaces.
			r := b.run(pipeline)
			r.Outcome, r.CompletedAt, r.CheckName, r.UpdatedAt = checks.OutcomeRunning, "", run.CheckName, checks.Stamp(c.now())
			return r, nil
		}
	}
	if b.run(pipeline).Outcome == checks.OutcomeRunning {
		// Still going, with nothing failed to retry (a retry asked
		// before): a build is never rebuilt while it runs.
		r := b.run(pipeline)
		r.CheckName = run.CheckName
		return r, nil
	}
	// A new build of the same commit, made like GitStack's own rather
	// than with Buildkite's rebuild, so it carries this integration's
	// meta-data and its results count (ownedBy).
	meta := map[string]string{}
	for k, v := range b.MetaData {
		meta[k] = v
	}
	meta[MetaIntegration] = in.ID
	body := map[string]any{"commit": b.Commit, "branch": b.Branch, "message": b.Message, "env": b.Env, "meta_data": meta,
		"ignore_pipeline_branch_filters": true}
	var rebuilt build
	if err := c.call(ctx, token, http.MethodPost, pipelinePath(org, pipeline)+"/builds", nil, body, &rebuilt); err != nil {
		return connect.Run{}, err
	}
	if rebuilt.Commit == "" {
		rebuilt.Commit = b.Commit
	}
	return rebuilt.run(pipeline), nil
}

// Cancel cancels run's build (PUT .../builds/{n}/cancel), only when it is
// a build this integration started (ownedBy) and it is still going. A
// build that already finished, or finishes before the cancel reaches
// Buildkite (its 422), is connect.ErrNotRunning. It answers the build as
// Buildkite answered the cancel, its check no result (canceling); its
// steps' checks follow in Buildkite's job events.
func (c CI) Cancel(ctx context.Context, in connect.Integration, run connect.Run) (connect.Run, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if _, err := strconv.ParseInt(run.ExternalID, 10, 64); err != nil {
		return connect.Run{}, &connect.Error{Message: "the check has no Buildkite build to cancel"}
	}
	buildPath := pipelinePath(org, pipeline) + "/builds/" + run.ExternalID
	var b build
	if err := c.call(ctx, token, http.MethodGet, buildPath, nil, nil, &b); err != nil {
		return connect.Run{}, err
	}
	if !b.ownedBy(in.ID) {
		return connect.Run{}, &connect.Error{Message: "Buildkite build " + run.ExternalID + " was not started by GitStack, so GitStack leaves it alone"}
	}
	if b.run(pipeline).Outcome != checks.OutcomeRunning {
		return b.run(pipeline), connect.ErrNotRunning
	}
	var stopped build
	if err := c.call(ctx, token, http.MethodPut, buildPath+"/cancel", nil, nil, &stopped); err != nil {
		var ce *connect.Error
		if errors.As(err, &ce) && !ce.Broken {
			// Finished between the read and the cancel: Buildkite's 422.
			if gerr := c.call(ctx, token, http.MethodGet, buildPath, nil, nil, &b); gerr == nil && b.run(pipeline).Outcome != checks.OutcomeRunning {
				return b.run(pipeline), connect.ErrNotRunning
			}
		}
		return connect.Run{}, err
	}
	if stopped.Commit == "" {
		stopped.Commit = b.Commit
	}
	if stopped.State == "" || stopped.State == "running" || stopped.State == "scheduled" {
		stopped.State = "canceling"
	}
	r := stopped.run(pipeline)
	r.UpdatedAt = checks.Stamp(c.now())
	return r, nil
}

// FailedInSetup reports whether run's check failed only in setup: every
// failed job behind it (the step's newest job for a step check, every
// keyed or unkeyed command job's newest for the build's check) exited
// with SetupExitCode, or expired before an agent took it (it never ran),
// and at least one failed. Any other failed job, including a soft
// failure, a timeout and a cancel, is no setup failure. A build
// GitStack did not start is a *connect.Error.
func (c CI) FailedInSetup(ctx context.Context, in connect.Integration, run connect.Run) (bool, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if _, err := strconv.ParseInt(run.ExternalID, 10, 64); err != nil {
		return false, &connect.Error{Message: "the check has no Buildkite build to read"}
	}
	var b build
	if err := c.call(ctx, token, http.MethodGet, pipelinePath(org, pipeline)+"/builds/"+run.ExternalID, nil, nil, &b); err != nil {
		return false, err
	}
	if !b.ownedBy(in.ID) {
		return false, &connect.Error{Message: "Buildkite build " + run.ExternalID + " was not started by GitStack"}
	}
	stepKey, _ := strings.CutPrefix(run.CheckName, pipeline+"/")
	if run.CheckName == pipeline {
		stepKey = ""
	}
	// The newest job of each step: a retry replaces the job it retried.
	newest := map[string]job{}
	var order []string
	for i, j := range b.Jobs {
		if j.Type != "script" || (stepKey != "" && j.StepKey != stepKey) {
			continue
		}
		k := j.StepKey
		if k == "" {
			k = "#" + strconv.Itoa(i)
		}
		if _, seen := newest[k]; !seen {
			order = append(order, k)
		}
		if _, seen := newest[k]; !seen || !j.Retried {
			newest[k] = j
		}
	}
	failed := false
	for _, k := range order {
		j := newest[k]
		if JobOutcome(j.State, j.SoftFailed) != checks.OutcomeFail {
			continue
		}
		if !j.failedInSetup() {
			return false, nil
		}
		failed = true
	}
	return failed, nil
}

// failedInSetup reports whether a failed job failed only in setup: it
// exited with SetupExitCode, or expired before any agent ran it.
func (j job) failedInSetup() bool {
	switch {
	case j.SoftFailed:
		return false
	case j.State == "expired":
		return true
	case j.State == "failed":
		return j.ExitStatus != nil && *j.ExitStatus == SetupExitCode
	}
	return false
}

// ownedBy reports whether b is a build integration id started: only those
// report checks. A build someone starts in Buildkite (a schedule, New
// Build, a push trigger) carries none of GitStack's meta-data, so it never
// touches the land gate or auto-revert.
func (b build) ownedBy(id string) bool {
	return id != "" && b.MetaData[MetaIntegration] == id
}

// Poll reads the run's build by number.
func (c CI) Poll(ctx context.Context, in connect.Integration, run connect.Run) ([]connect.CheckUpdate, error) {
	org, pipeline, token := in.Settings[SettingOrganization], in.Settings[SettingPipeline], in.Secrets[SecretAPIToken]
	if _, err := strconv.ParseInt(run.ExternalID, 10, 64); err != nil {
		return nil, fmt.Errorf("buildkite: run id %q is no build number", run.ExternalID)
	}
	var b build
	if err := c.call(ctx, token, http.MethodGet, pipelinePath(org, pipeline)+"/builds/"+run.ExternalID, nil, nil, &b); err != nil {
		return nil, err
	}
	if !isCommitID(b.Commit) || !b.ownedBy(in.ID) {
		return nil, nil
	}
	return b.updates(pipeline), nil
}

// hookPayload is a webhook delivery's body: build events carry the build
// and its pipeline.
type hookPayload struct {
	Event    string `json:"event"`
	Build    *build `json:"build"`
	Job      *job   `json:"job"`
	Pipeline *struct {
		Slug string `json:"slug"`
	} `json:"pipeline"`
}

// Webhook verifies a delivery's X-Buildkite-Signature with the
// integration's webhook secret and reads a build event into the check
// updates of the integration's pipeline (the build's, and its keyed
// steps' when the payload lists its jobs), and a job event into its
// step's. A ping, another kind of event, a job without a step key, or a
// build of another pipeline (one notification can cover several) is no
// update. Deliveries sent with the plain X-Buildkite-Token header are
// refused: the webhook has to be set to sign.
func (c CI) Webhook(ctx context.Context, in connect.Integration, r *http.Request) ([]connect.CheckUpdate, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("buildkite: delivery over %d bytes", maxBody)
	}
	if err := VerifySignature(r.Header.Get("X-Buildkite-Signature"), body, in.Secrets[connect.WebhookSecret], c.now()); err != nil {
		return nil, err
	}
	var p hookPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("buildkite: delivery: %w", err)
	}
	isJob := strings.HasPrefix(p.Event, "job.") && p.Job != nil
	if !strings.HasPrefix(p.Event, "build.") && !isJob || p.Build == nil {
		return nil, nil
	}
	pipeline := in.Settings[SettingPipeline]
	slug := ""
	switch {
	case p.Pipeline != nil:
		slug = p.Pipeline.Slug
	case p.Build.Pipeline != nil:
		slug = p.Build.Pipeline.Slug
	}
	if slug != pipeline || !isCommitID(p.Build.Commit) {
		return nil, nil
	}
	if p.Build.MetaData == nil {
		// A delivery that leaves the meta-data out can't say whose build
		// it is: read the build, which says, with its jobs.
		ups, err := c.Poll(ctx, in, connect.Run{ExternalID: strconv.FormatInt(p.Build.Number, 10)})
		if err != nil {
			return nil, err
		}
		if isJob {
			for _, u := range ups {
				if u.CheckName == pipeline+"/"+p.Job.StepKey {
					return []connect.CheckUpdate{u}, nil
				}
			}
			return nil, nil
		}
		return ups, nil
	}
	if !p.Build.ownedBy(in.ID) {
		return nil, nil
	}
	if isJob {
		// job.scheduled, job.started, job.finished: the step's check only.
		if u, ok := p.Build.stepUpdate(pipeline, *p.Job); ok {
			return []connect.CheckUpdate{u}, nil
		}
		return nil, nil
	}
	if p.Build.Jobs == nil && Outcome(p.Build.State, p.Build.Blocked) != checks.OutcomeRunning {
		// A finished build whose delivery leaves its jobs out: read them,
		// so its steps' checks are recorded even without job events. On
		// a refusal, the build's own check still counts.
		if ups, err := c.Poll(ctx, in, connect.Run{ExternalID: strconv.FormatInt(p.Build.Number, 10)}); err == nil && len(ups) > 0 {
			return ups, nil
		}
	}
	return p.Build.updates(pipeline), nil
}

// VerifySignature checks header, Buildkite's X-Buildkite-Signature
// ("timestamp=<unix seconds>,signature=<hex HMAC-SHA256>"), against body
// under secret: the HMAC is of "<timestamp>.<body>", and the timestamp must
// be within SignatureWindow of now. Every failure is connect.ErrSignature.
func VerifySignature(header string, body []byte, secret string, now time.Time) error {
	if secret == "" || header == "" {
		return connect.ErrSignature
	}
	var ts, sig string
	for _, part := range strings.Split(header, ",") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch k {
		case "timestamp":
			ts = v
		case "signature":
			sig = v
		}
	}
	got, err := hex.DecodeString(sig)
	if ts == "" || err != nil || len(got) == 0 {
		return connect.ErrSignature
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte("."))
	mac.Write(body)
	if !hmac.Equal(got, mac.Sum(nil)) {
		return connect.ErrSignature
	}
	unix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return connect.ErrSignature
	}
	if d := now.Sub(time.Unix(unix, 0)); d > SignatureWindow || d < -SignatureWindow {
		return connect.ErrSignature
	}
	return nil
}

// Sign is the X-Buildkite-Signature header Buildkite sends for body at
// ts, for the sandbox's stand-in and tests.
func Sign(body []byte, secret string, ts time.Time) string {
	stamp := strconv.FormatInt(ts.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return "timestamp=" + stamp + ",signature=" + hex.EncodeToString(mac.Sum(nil))
}

// isCommitID reports whether s is a full commit id (SHA-1 or SHA-256).
func isCommitID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// call makes one API call with token and decodes the JSON answer into out.
// A refusal is a *connect.Error: 401 and 403 break the integration (the
// token was revoked or lost its access), 404 says the token cannot see
// the pipeline, 422 carries Buildkite's message.
func (c CI) call(ctx context.Context, token, method, path string, q url.Values, body, out any) error {
	u := c.base() + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.client().Do(req)
	if err != nil {
		return fmt.Errorf("buildkite: %s %s: %w", method, path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBody))
	if err != nil {
		return fmt.Errorf("buildkite: %s %s: %w", method, path, err)
	}
	switch {
	case res.StatusCode == http.StatusUnauthorized:
		return &connect.Error{Broken: true, Message: "Buildkite refused the API token."}
	case res.StatusCode == http.StatusForbidden:
		return &connect.Error{Broken: true, Message: "The API token cannot do this. It needs the read_builds and write_builds scopes, for this organization."}
	case res.StatusCode == http.StatusNotFound:
		return &connect.Error{Message: "Buildkite has no such pipeline, or the API token cannot see it."}
	case res.StatusCode == http.StatusUnprocessableEntity:
		var m struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &m)
		if m.Message == "" {
			m.Message = "Buildkite refused the build."
		}
		return &connect.Error{Message: "Buildkite: " + m.Message}
	case res.StatusCode < 200 || res.StatusCode > 299:
		return fmt.Errorf("buildkite: %s %s: status %d", method, path, res.StatusCode)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("buildkite: %s %s: %w", method, path, err)
	}
	return nil
}
