package autorevert

import "strings"

// A required check can fail before it tests anything: a download for a
// tool went down, a runner could not start a service container, a cache
// service timed out. That failure says nothing about the land, so the
// watcher counts it as no result: it re-runs the job, and when setup keeps
// failing it only tells people (ReasonSetup). It never reverts on one,
// unless the land changed what setup reads (below).
//
// The rule has to fail safe. A failure counts as setup only when every
// step that failed is positively known to be setup (setupStep, for GitHub
// Actions; for Buildkite, a job that exited with its setup exit status,
// buildkite.SetupExitCode, which a pipeline's scripts use for setup
// failures alone). A failed
// step it does not recognize, a job whose steps all succeeded, or steps it
// could not read for good (ErrNoSteps) all count as a real failure, as
// before. So a `run:` step that runs the build, a linter or the tests can
// only make a check red: it is setup only when its name says so with
// SetupStepPrefix. A job with no steps at all never got a runner, and
// counts as setup.
//
// Setup can also fail because of the land itself: a toolchain bump in
// go.mod, a new pin in ui/.nvmrc, a bad action ref in a workflow, a change
// to a Buildkite pipeline's install script. So when
// the land changes a file CI setup reads (cisetup.Reads), its setup
// failures count as real failures, under the usual rules. The list is a
// fixed, small default that fits most repos; a land it misses ends with a
// comment that says to check its tooling change, never with a revert.

// Step is one step of a GitHub Actions job, as GitHub lists it: the name
// the runner shows (the workflow's `name:`, "Run <action>@<ref>" for an
// unnamed `uses:` step, "Run <first line of the command>" for an unnamed
// `run:` step, or one of the runner's own steps) and how it ended, ""
// while GitHub has not recorded that yet.
type Step struct {
	Number     int
	Name       string
	Conclusion string
}

// SetupStepPrefix marks a workflow step as setup by its name, for a `run:`
// step that only installs tools (a download with a fallback, say). It is
// a promise in the workflow file that the step builds and tests nothing.
const SetupStepPrefix = "Setup: "

// runnerSteps are the steps the Actions runner adds around a job's own:
// starting the runner and the job's service containers, and tearing them
// down. "Set up runner" is the step Blacksmith's runners add.
var runnerSteps = map[string]bool{
	"Set up job":            true,
	"Set up runner":         true,
	"Initialize containers": true,
	"Stop containers":       true,
	"Complete runner":       true,
	"Complete job":          true,
}

// setupOwners are the action owners whose setup-* actions are trusted to
// only install a tool: GitHub's own and those ci.yml uses (oven-sh/setup-bun).
var setupOwners = map[string]bool{"actions": true, "oven-sh": true}

// StepsComplete reports whether GitHub has recorded how every step ended.
// A job's steps can lag behind its conclusion; until they catch up they
// say nothing, and are read again later.
func StepsComplete(steps []Step) bool {
	for _, s := range steps {
		if s.Conclusion == "" {
			return false
		}
	}
	return true
}

// FailedInSetup reports whether a failed job failed only in setup: at
// least one step failed (or was cut off by a timeout), and every such step
// is a setup step; or it has no steps at all, because it never got a
// runner. Callers check StepsComplete first.
func FailedInSetup(steps []Step) bool {
	if len(steps) == 0 {
		return true
	}
	failed := false
	for _, s := range steps {
		switch s.Conclusion {
		case "failure", "cancelled", "timed_out":
		default:
			continue
		}
		if !setupStep(s.Name) {
			return false
		}
		failed = true
	}
	return failed
}

// setupStep reports whether a step, by the name the runner gives it, only
// sets up: one of the runner's own steps, a step named with
// SetupStepPrefix, or an unnamed `uses:` step of an action that only
// fetches the code, installs a tool or restores a cache (actions/checkout,
// actions/cache, and a setup-* action of an owner in setupOwners, such as
// actions/setup-go or oven-sh/setup-bun), along with that action's post
// step. Any other action counts as work (golangci/golangci-lint-action runs
// the linter), and so does a `uses:` step the workflow gave a name: "Set
// up Go" could be anything. A name with a space after "Run " is an unnamed
// `run:` step's command, never an action.
func setupStep(name string) bool {
	if runnerSteps[name] {
		return true
	}
	name = strings.TrimPrefix(name, "Post ")
	if strings.HasPrefix(name, SetupStepPrefix) {
		return true
	}
	action, ok := strings.CutPrefix(name, "Run ")
	if !ok {
		return false
	}
	if strings.ContainsAny(action, " \t") {
		return false
	}
	action, _, ok = strings.Cut(action, "@")
	if !ok {
		return false
	}
	parts := strings.Split(action, "/")
	if len(parts) < 2 || parts[0] == "" || parts[0] == "." {
		return false
	}
	owner, repo := parts[0], parts[1]
	switch {
	case owner == "actions" && (repo == "checkout" || repo == "cache"):
		return true
	case setupOwners[owner] && strings.HasPrefix(repo, "setup-"):
		return true
	}
	return false
}
