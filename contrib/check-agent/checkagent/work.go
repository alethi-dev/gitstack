package checkagent

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// defaultDeadline is a request's deadline when its delivery names none.
const defaultDeadline = time.Hour

// promptDir is where a check's prompt lives in the repo:
// .gitstack/checks/<name>.md.
const promptDir = ".gitstack/checks/"

// promptNameRe is a check name that can name a prompt file.
var promptNameRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,99}$`)

// run does d's request: each listed check reports running, then its
// result. A cancel reports the checks not yet done as cancelled; running
// out of time reports them as errors.
func (a *Agent) run(ctx context.Context, d Delivery, j *job) {
	deadline, err := time.Parse(time.RFC3339, d.Deadline)
	if err != nil {
		deadline = a.now().Add(defaultDeadline)
	}
	stopAt := deadline.Add(-a.cfg.DeadlineMargin)
	if a.cfg.DeadlineMargin > 0 && deadline.Sub(a.now()) < 2*a.cfg.DeadlineMargin {
		stopAt = deadline.Add(-deadline.Sub(a.now()) / 4)
	}
	work, cancel := context.WithDeadline(ctx, stopAt)
	defer cancel()
	// Reports outlive the work: they may go until the deadline itself.
	report, cancelReport := context.WithDeadline(context.Background(), deadline)
	defer cancelReport()
	log := a.log.With("request", d.Request, "repo", d.Repo, "target", d.Target.Kind)

	pending := map[string]bool{}
	for _, c := range d.Checks {
		pending[c.Name] = true
	}
	finish := func(c CheckSpec, res Result) {
		if !pending[c.Name] {
			return
		}
		delete(pending, c.Name)
		res.Request, res.Name, res.ExternalID = d.Request, c.Name, externalID(d.Request, c.Name)
		if err := a.postResult(report, d, res); err != nil {
			log.Warn("check-agent: report a result", "check", c.Name, "outcome", res.Outcome, "err", err)
		} else {
			log.Info("check-agent: reported", "check", c.Name, "outcome", res.Outcome, "findings", len(res.Findings))
		}
	}
	defer func() {
		// Whatever is still pending was stopped.
		outcome, summary := OutcomeError, "Ran out of time before the deadline."
		if a.isCancelled(j) {
			outcome, summary = OutcomeCancelled, "Cancelled: GitStack no longer needs this check."
		}
		for _, c := range d.Checks {
			finish(c, Result{Outcome: outcome, Summary: summary})
		}
	}()

	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-work.Done():
		return
	}
	for _, c := range d.Checks {
		res := Result{Request: d.Request, Name: c.Name, Outcome: OutcomeRunning, ExternalID: externalID(d.Request, c.Name),
			Summary: "Reviewing with " + a.cfg.Model}
		if err := a.postResult(work, d, res); err != nil {
			log.Warn("check-agent: report running", "check", c.Name, "err", err)
		}
	}

	ch, r, failure := a.prepare(work, d)
	if r != nil {
		defer r.remove()
	}
	if work.Err() != nil {
		return
	}
	if failure != "" {
		for _, c := range d.Checks {
			finish(c, Result{Outcome: OutcomeError, Summary: failure})
		}
		return
	}
	for _, c := range d.Checks {
		res, ok := a.check(work, d, c, ch, r, log)
		if !ok {
			return
		}
		finish(c, res)
	}
}

// prepare fetches the target and computes its change; failure is the
// summary every check reports when it can't.
func (a *Agent) prepare(ctx context.Context, d Delivery) (change, *repo, string) {
	if !a.cloneURLAllowed(d.CloneURL) {
		return change{}, nil, "The delivery's clone URL is not on CHECK_AGENT_GITSTACK_URL, so the agent did not fetch it."
	}
	t := d.Target
	var from string
	switch t.Kind {
	case TargetReview:
		if t.Base != "" && !validSHA(t.Base) {
			return change{}, nil, "The request's base is not a commit id."
		}
		from = t.Base
	case TargetPush:
		if !zeroSHA(t.Before) {
			if !validSHA(t.Before) {
				return change{}, nil, "The request's old commit is not a commit id."
			}
			from = t.Before
		}
	case TargetBatch:
		return change{}, nil, `This agent reviews a range of changes: ask for this check with per = "review".`
	default:
		return change{}, nil, "This agent does not know target kind " + cleanLine(t.Kind) + "."
	}
	r, err := newRepo(ctx, a.cfg.WorkDir, a.cfg.BuilderToken)
	if err != nil {
		a.log.Warn("check-agent: make a repo", "err", err)
		return change{}, nil, "The agent could not set up a repo to fetch into."
	}
	shas := []string{t.SHA}
	if from != "" {
		shas = append(shas, from)
	}
	tip, err := r.fetchWithDefault(ctx, d.CloneURL, shas...)
	if err != nil {
		a.log.Warn("check-agent: fetch", "request", d.Request, "err", err)
		return change{}, r, "Could not fetch the commits and the default branch from GitStack."
	}
	if from == "" {
		if t.Kind == TargetReview {
			// A request that names no base (one from a server that sent
			// none for a stack's bottom review): its range starts where it
			// leaves the default branch.
			mb, ok, err := r.mergeBase(ctx, tip, t.SHA)
			if err != nil || !ok {
				a.log.Warn("check-agent: merge base", "request", d.Request, "err", err)
				return change{}, r, "Could not find where the review leaves the default branch."
			}
			from = mb
		} else {
			// A push of a new ref reviews its commit against its parent.
			from = r.parentOf(ctx, t.SHA)
		}
	}
	// The prompt comes from the default branch, at the newest commit the
	// change does not include: the merge base of the commit the change
	// starts from and the default branch's tip. The commit the change
	// starts from may be the author's own (the review below in a stack, a
	// branch's earlier push), so a change can never pick the prompt that
	// judges it.
	promptAt := tip
	if from != "" {
		mb, ok, err := r.mergeBase(ctx, tip, from)
		if err != nil {
			a.log.Warn("check-agent: merge base", "request", d.Request, "err", err)
			return change{}, r, "Could not find the default branch's commit to read the check's prompt from."
		}
		if ok {
			promptAt = mb
		}
	} else if from, err = r.emptyTree(ctx); err != nil {
		// A pushed root commit: its change is everything in it.
		return change{}, r, "Could not read the pushed commit."
	}
	ch, err := r.diff(ctx, from, t.SHA, a.cfg.MaxFiles, a.cfg.MaxDiffBytes)
	if err != nil {
		a.log.Warn("check-agent: diff", "request", d.Request, "err", err)
		return change{}, r, "Could not compute the change."
	}
	ch.PromptAt = promptAt
	return ch, r, ""
}

// check reviews one check of d; ok false when the work was stopped, which
// run's deferred report covers.
func (a *Agent) check(ctx context.Context, d Delivery, c CheckSpec, ch change, r *repo, log interface {
	Warn(string, ...any)
}) (Result, bool) {
	if !promptNameRe.MatchString(c.Name) {
		return Result{Outcome: OutcomeError, Summary: fitSummary("Check " + c.Name + " can't name a prompt file: use letters, digits, '.', '_' and '-'.")}, true
	}
	path := promptDir + c.Name + ".md"
	prompt, ok, err := r.blob(ctx, ch.PromptAt, path, int64(a.cfg.MaxPromptBytes))
	switch {
	case ctx.Err() != nil:
		return Result{}, false
	case errors.Is(err, errTooLarge):
		return Result{Outcome: OutcomeError, Summary: fmt.Sprintf("%s is over %d bytes.", path, a.cfg.MaxPromptBytes)}, true
	case err != nil:
		log.Warn("check-agent: read the prompt", "check", c.Name, "err", err)
		return Result{Outcome: OutcomeError, Summary: "Could not read " + path + "."}, true
	case !ok:
		return Result{Outcome: OutcomeError, Summary: fitSummary("No prompt for this check on the default branch: land " + path + " first.")}, true
	}
	if len(ch.Files) == 0 {
		return Result{Outcome: OutcomePass, Summary: "The change touches no files."}, true
	}
	in := ReviewInput{Repo: d.Repo, Target: d.Target, Check: c, Prompt: string(prompt), Patch: ch.Patch,
		Files: ch.Files, Omitted: ch.omitted(), Cut: ch.notes() != ""}
	rev, err := a.reviewer.Review(ctx, in)
	if err != nil {
		if ctx.Err() != nil {
			return Result{}, false
		}
		log.Warn("check-agent: model call", "check", c.Name, "err", modelErrorSummary(err))
		return Result{Outcome: OutcomeError, Summary: modelErrorSummary(err)}, true
	}
	return a.result(ctx, d, c, ch, r, rev), true
}

// result is rev as the contract takes it: outcome pass or fail, declared
// labels, keyed findings within the limits, and a summary that says what
// was left out.
func (a *Agent) result(ctx context.Context, d Delivery, c CheckSpec, ch change, r *repo, rev Review) Result {
	outcome := rev.Outcome
	if outcome != OutcomePass && outcome != OutcomeFail {
		return Result{Outcome: OutcomeError, Summary: "The model's answer could not be read."}
	}
	read := func(ctx context.Context, path string) (string, bool) {
		b, ok, err := r.blob(ctx, d.Target.SHA, path, maxFingerprintFile)
		if err != nil {
			return "", false
		}
		return string(b), ok
	}
	findings, over := fitFindings(keyed(ctx, rev.Findings, read), a.cfg.MaxFindings)
	var overNote string
	if over > 0 {
		overNote = fmt.Sprintf("%d more findings left out.", over)
	}
	return Result{
		Outcome:  outcome,
		Labels:   fitLabels(c, rev.Labels),
		Findings: findings,
		Summary:  fitSummary(rev.Summary, ch.notes(), overNote),
	}
}

// cloneURLAllowed reports whether raw is on the configured GitStack: the
// same scheme and host, so the token goes nowhere else.
func (a *Agent) cloneURLAllowed(raw string) bool {
	u, err := url.Parse(raw)
	base, berr := url.Parse(a.cfg.GitStackURL)
	return err == nil && berr == nil && u.User == nil && u.Scheme == base.Scheme && strings.EqualFold(u.Host, base.Host) &&
		strings.HasPrefix(u.Path, strings.TrimRight(base.Path, "/")+"/")
}

// externalID is a check's id across its updates.
func externalID(request, name string) string {
	return capBytes("check-agent/"+request+"/"+name, MaxExternalID)
}
