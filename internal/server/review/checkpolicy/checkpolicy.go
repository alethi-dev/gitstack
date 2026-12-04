// Package checkpolicy evaluates the required CI checks for a review tip.
package checkpolicy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// ConfigPath is the original required-checks file. The [checks] table of
// .gitstack/policy.toml supersedes it when present.
const ConfigPath = ".gitstack/checks.toml"

type Policy struct {
	Enabled  bool
	Required []string
	// Dispatch is the workflow file GitStack starts on a review branch
	// whose tip the required checks have not run on (a land, automerge,
	// or gs checks run), "" for none: CI then runs only when GitHub's own
	// triggers start it.
	Dispatch string
}
type State string

const (
	StateDisabled State = "disabled"
	StateSuccess  State = "success"
	StatePending  State = "pending"
	StateFailure  State = "failure"
	StateMissing  State = "missing"
)

// Result is the required-check verdict for one commit. Missing names the
// required checks with no result yet: never reported, or (also in
// NoResult) whose newest run stopped without a verdict.
type Result struct {
	State                     State
	Pending, Failing, Missing []string
	// NoResult are the required checks whose newest run was cancelled or
	// went stale. Such a check is no result, never a failure: a dispatched
	// run cancels the push run of the same commit, and a re-run replaces
	// it. It blocks a land like a missing check, unless a check is still
	// running (pending: the wait goes on) or one failed.
	NoResult []string
}

// Config is the required-checks configuration: the whole of
// .gitstack/checks.toml, or the [checks] table of .gitstack/policy.toml
// (loaded by internal/server/review/policy.LoadFile, which reads both from
// the base branch).
type Config struct {
	Enabled  *bool    `toml:"enabled"`
	Required []string `toml:"required"`
	Dispatch string   `toml:"dispatch"`
}

// dispatchRe is a bare workflow file name: no directory, no spaces.
var dispatchRe = regexp.MustCompile(`^[A-Za-z0-9_.-]*[A-Za-z0-9_-]\.ya?ml$`)

// ValidateDispatch checks a dispatch value: "" (off) or a bare workflow
// file name ending in .yml or .yaml, the name GitHub's workflow dispatch
// API takes for a file in .github/workflows.
func ValidateDispatch(name string) error {
	if name == "" {
		return nil
	}
	if !dispatchRe.MatchString(name) {
		return fmt.Errorf("checks.dispatch must be a workflow file name in .github/workflows, like \"ci.yml\", got %q", name)
	}
	return nil
}

// Policy resolves cfg for a repo. A repo with CI (HasCI) defaults to
// enabled only once the config names required checks; with no required
// names there is nothing to enforce, so a repo without CI is not blocked
// from landing. An explicit `enabled = true` opts in regardless and fails
// closed until required names are added. A repo with no CI remains
// disabled unless the config enables checks.
func (c Config) Policy(hasCI bool) Policy {
	p := Policy{}
	seen := map[string]bool{}
	for _, name := range c.Required {
		name = strings.TrimSpace(name)
		if name != "" && !seen[name] {
			seen[name] = true
			p.Required = append(p.Required, name)
		}
	}
	sort.Strings(p.Required)
	p.Dispatch = c.Dispatch
	if c.Enabled != nil {
		p.Enabled = *c.Enabled
	} else {
		p.Enabled = hasCI && len(p.Required) > 0
	}
	return p
}

// Parse decodes a checks.toml body.
func Parse(body []byte) (Config, error) {
	var cfg Config
	if err := toml.Unmarshal(body, &cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", ConfigPath, err)
	}
	if err := ValidateDispatch(cfg.Dispatch); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", ConfigPath, err)
	}
	if err := ValidateRequired(cfg.Required); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", ConfigPath, err)
	}
	return cfg, nil
}

// HasCI reports whether rec has any CI to report checks, which is what an
// unset enabled key defaults on: a GitHub mirror (GitHub Actions runs on
// what it pushes), a CI integration, or a removed mirror's kept gate
// (registry.Repo.ChecksGateKept), so checks only GitHub reported fail
// closed rather than stop counting.
func HasCI(rec *registry.Repo) bool {
	return rec != nil && ((rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled) || rec.CIIntegrations > 0 || rec.ChecksGateKept)
}

// Evaluate is the required-check verdict for one commit's checks, each
// integration's newest report of each check (the checks table keeps one
// row per integration and name). A required name is read from every
// integration that reported it (RequiredOutcome). Precedence: a required
// check that never reported makes the commit missing; then any failure;
// then any check still running (pending); then any check whose newest
// runs were all cancelled or went stale (missing, listed in NoResult too).
func Evaluate(p Policy, cs []checks.Check) Result {
	if !p.Enabled {
		return Result{State: StateDisabled}
	}
	// The required names are the authoritative policy. Inferring the policy
	// from whichever checks happened to report would let a newly added workflow
	// disappear from the gate until its first successful run.
	if len(p.Required) == 0 {
		return Result{State: StateMissing}
	}
	res := Result{State: StateSuccess}
	var unreported []string
	for _, name := range p.Required {
		o, ok := RequiredOutcome(name, cs)
		switch {
		case !ok:
			unreported = append(unreported, name)
		case o == checks.OutcomeFail:
			res.Failing = append(res.Failing, name)
		case o == checks.OutcomeRunning:
			res.Pending = append(res.Pending, name)
		case o.NoResult():
			res.NoResult = append(res.NoResult, name)
		}
	}
	switch {
	case len(unreported) > 0:
		res.State = StateMissing
		res.Missing = append(unreported, res.NoResult...)
	case len(res.Failing) > 0:
		res.State = StateFailure
	case len(res.Pending) > 0:
		res.State = StatePending
	case len(res.NoResult) > 0:
		res.State = StateMissing
		res.Missing = append([]string(nil), res.NoResult...)
	}
	sort.Strings(res.Failing)
	sort.Strings(res.Pending)
	sort.Strings(res.Missing)
	sort.Strings(res.NoResult)
	return res
}

// Matches reports whether c is a report of the required name: a check of
// that name from any integration, or, for a name pinned to a connector
// kind ("buildkite:deploy", checks.ParseName), only from an integration
// of that kind, so no other integration can satisfy it. A run from a fork
// (checks.Check.FromFork) is never one: its job came from the fork's own
// workflow files, so whoever opened the pull request decides its result.
func Matches(required string, c checks.Check) bool {
	return !c.FromFork && Reports(required, c)
}

// Reports reports whether c is a check of the name, read as Matches reads
// it but counting a fork's run too: what a display lists, never what
// gates a land.
func Reports(name string, c checks.Check) bool {
	kind, check := checks.ParseName(name)
	return c.CheckName == check && (kind == "" || c.Kind == kind)
}

// ValidateRequired checks the required names: a name pinned to a
// connector kind must name a check after the colon.
func ValidateRequired(names []string) error {
	for _, n := range names {
		if kind, name := checks.ParseName(strings.TrimSpace(n)); kind != "" && strings.TrimSpace(name) == "" {
			return fmt.Errorf("checks.required: %q names no check after %q; write it as \"%s:<check name>\"", n, kind+":", kind)
		}
	}
	return nil
}

// RequiredOutcome is the verdict on one required name from every
// integration that reported it, false when none did. An integration's
// failure fails it, so a passing report from one never hides another's
// failure; then any run still going keeps it running; then any pass (a
// skip counts as one) passes it; otherwise every run stopped without a
// verdict, and the outcome says which way (cancelled or stale).
func RequiredOutcome(name string, cs []checks.Check) (checks.Outcome, bool) {
	return outcome(name, cs, Matches)
}

// ReportedOutcome is RequiredOutcome over every report of the name, a
// fork's runs included (Reports): what a display shows of a check that
// gates nothing.
func ReportedOutcome(name string, cs []checks.Check) (checks.Outcome, bool) {
	return outcome(name, cs, Reports)
}

func outcome(name string, cs []checks.Check, match func(string, checks.Check) bool) (checks.Outcome, bool) {
	var found, running, passed bool
	var stopped checks.Outcome
	for _, c := range cs {
		if !match(name, c) {
			continue
		}
		found = true
		switch o := c.Outcome; {
		case o == checks.OutcomeFail:
			return checks.OutcomeFail, true
		case o == checks.OutcomeRunning:
			running = true
		case o.NoResult():
			stopped = o
		default:
			passed = true
		}
	}
	switch {
	case !found:
		return "", false
	case running:
		return checks.OutcomeRunning, true
	case passed:
		return checks.OutcomePass, true
	}
	return stopped, true
}

// LandBlocker is the land_blocked_by code a check result imposes on landing
// ("checks_failed", "checks_pending", "checks_missing"), or "" when the
// checks allow it. Shared by the JSON API's capability decoration and the
// review page's server render so both report the same blocker.
func LandBlocker(r Result) string {
	switch r.State {
	case StateFailure:
		return "checks_failed"
	case StatePending:
		return "checks_pending"
	case StateMissing:
		return "checks_missing"
	}
	return ""
}
