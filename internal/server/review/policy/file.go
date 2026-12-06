package policy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/alethi-dev/gitstack/internal/pathglob"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/repos/gitfile"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
)

// PolicyPath is the repo's owner-controlled landing policy: a [checks]
// table (the same keys as .gitstack/checks.toml), an [approvals] table, a
// [prune] table naming branches `gs repo prune` never deletes, a
// [mirror] table naming branches GitHub owns and saying what the GitHub App
// does with pull requests opened on the mirror, a [landing] table saying
// what the server does when a land turns a base branch red, a [vouch]
// table saying who may file issues and push lanes, and an [issues] table
// whose require_fixes makes a stack name an issue (--fixes) before it
// lands. It is read
// from the base branch, so the policy that applies to a land is
// the one already landed, never the one in the review being landed.
const PolicyPath = ".gitstack/policy.toml"

// MaxMinLGTMs bounds approvals.min_lgtms.
const MaxMinLGTMs = 10

// Approvals is the [approvals] table of .gitstack/policy.toml.
type Approvals struct {
	// MinLGTMs is how many active LGTMs a review needs from writers or
	// owners other than its author. 0 lets a writer land their own review
	// with no LGTM.
	MinLGTMs int
	// RequireRequestedReviewers: every requested reviewer who can approve
	// (a writer or owner other than the author) must have an active LGTM.
	RequireRequestedReviewers bool
	// OwnersBypass lets a repo owner land without meeting the rest of the
	// policy. Site admins keep the bypass even when it is off.
	OwnersBypass bool
}

// ApprovalRule is one [[approvals.rules]] entry: a changed file matching
// one of Paths (pathglob syntax; the last matching rule wins) needs
// MinLGTMs LGTMs instead of the top-level min_lgtms, and an owner's LGTM
// when OwnerLGTM is set.
type ApprovalRule struct {
	Paths     []string
	MinLGTMs  int
	OwnerLGTM bool
}

// OnRed is what the server does when a land turns a base branch's required
// checks red: the [landing] table's on_red key.
type OnRed string

const (
	// OnRedRevert re-runs the failed check once and, when it fails again,
	// reverts the land that broke the branch and lands the revert. The
	// default.
	OnRedRevert OnRed = "revert"
	// OnRedNotify only tells the authors of the land.
	OnRedNotify OnRed = "notify"
)

// PullRequests is what the GitHub App does with a pull request opened on a
// public repo's GitHub mirror: the [mirror] table's pull_requests key.
type PullRequests string

const (
	// PullRequestsImport leaves the pull request open on GitHub and imports
	// it like any other. The default.
	PullRequestsImport PullRequests = "import"
	// PullRequestsClose comments with the way to contribute through a lane
	// and closes the pull request, for a repo that takes contributions only
	// on GitStack. Private repos are never affected.
	PullRequestsClose PullRequests = "close"
)

// onRedTestFirst is the merge-queue mode the landing model reserves but
// does not build. It is refused by name, so a repo that sets it learns why.
const onRedTestFirst = "test_first"

// DefaultApprovals is the approval rule of a repo with no [approvals]
// table: no LGTM is needed, so a writer can land their own review, and
// owners bypass. A review that changes an owner-controlled file still needs
// an owner's LGTM (owners_approval_required), whatever this says.
func DefaultApprovals() Approvals {
	return Approvals{MinLGTMs: 0, OwnersBypass: true}
}

// File is the landing policy in force for a repo, read from its base
// branch: .gitstack/policy.toml, with .gitstack/checks.toml as the
// fallback for required checks, and .gitstack/policy.star when the repo
// writes its rules as code (docs/design/2026-12-03-policy-star.md).
type File struct {
	// Script is the base branch's .gitstack/policy.star, nil when it has
	// none. With a script, the approval rules come from it
	// (ScriptRequirements, EvaluateApprovals) and policy.toml may not set
	// them (scriptConflicts). A script that does not compile makes the
	// file Invalid.
	Script []byte
	// Checks is the required-checks policy.
	Checks checkpolicy.Policy
	// ChecksSource names the file Checks came from: PolicyPath,
	// checkpolicy.ConfigPath, or "" when neither configures checks.
	ChecksSource string
	// ChecksTomlIgnored: policy.toml has a [checks] table setting at least
	// one key and checks.toml exists too, so checks.toml is not read. An
	// empty [checks] table counts as absent.
	ChecksTomlIgnored bool
	// ChecksTomlExists: the branch has a .gitstack/checks.toml, whether or
	// not it is read.
	ChecksTomlExists bool
	// Approvals is the approval policy; DefaultApprovals when policy.toml
	// has no [approvals] table or is invalid.
	Approvals Approvals
	// PolicyExists: the base branch has a policy.toml.
	PolicyExists bool
	// HasApprovals: policy.toml has a valid [approvals] table.
	HasApprovals bool
	// ApprovalRules are the [[approvals.rules]] entries in file order; nil
	// when there are none or policy.toml is invalid. They live beside
	// Approvals, not in it, so Approvals stays comparable.
	ApprovalRules []ApprovalRule
	// PruneKeep are the [prune] table's keep globs (path.Match syntax):
	// branches `gs repo prune` never deletes. Nil when policy.toml has no
	// [prune] table or is invalid.
	PruneKeep []string
	// GitHubManagedGlobs are the [mirror] table's github_managed globs
	// (path.Match syntax): branches GitHub owns. GitStack never pushes them
	// to GitHub, always takes GitHub's version (moving back too), refuses
	// pushes and lands into them, and never prunes them. Nil when
	// policy.toml has no [mirror] table or is invalid.
	GitHubManagedGlobs []string
	// CIBranches and CITags are the [ci] table's globs (path.Match
	// syntax): a push to a branch CIBranches matches, other than the base
	// branch and a stack branch, and a new tag CITags matches start builds
	// on the repo's CI integrations. Nil when policy.toml has no [ci]
	// table or is invalid: no push or tag builds.
	CIBranches []string
	CITags     []string
	// PullRequests is the [mirror] table's pull_requests: PullRequestsImport
	// when it is unset or policy.toml is invalid, so a broken file never
	// starts closing pull requests.
	PullRequests PullRequests
	// HasPullRequests: policy.toml is valid and sets [mirror] pull_requests.
	HasPullRequests bool
	// OnRed is the [landing] table's on_red: OnRedRevert when policy.toml
	// has no [landing] table, OnRedNotify when policy.toml is invalid (the
	// owner's choice can't be read, so nothing is reverted).
	OnRed OnRed
	// HasLanding: policy.toml has a valid [landing] table setting on_red.
	HasLanding bool
	// RequireFixes is the [issues] table's require_fixes: a land of a stack
	// that names no issue (no issue_links row) is refused issue_required.
	// False when policy.toml has no [issues] table or is invalid.
	RequireFixes bool
	// CLA is the cla key: the repo-relative path of the contributor agreement a
	// lane's contributor must agree to before their stack lands; "" when the
	// repo asks for none. The file it names is owner-controlled.
	CLA string
	// Vouch is the [vouch] table: who may file issues and push lanes.
	// It is read on its own, so a mistake elsewhere in policy.toml (which
	// drops every other rule) never opens the gate. Meaningful only with
	// HasVouch.
	Vouch Vouch
	// HasVouch: policy.toml has a [vouch] table, valid or not. Without
	// one nothing is gated.
	HasVouch bool
	// VouchInvalid is why the [vouch] table could not be used; Vouch is
	// then the closed gate (both surfaces need a vouch). Nil when it is
	// fine or absent.
	VouchInvalid error
	// defaultBranch is never GitHub-managed, whatever the globs say.
	defaultBranch string
	// checksEnabled is the [checks] enabled key in force, nil when unset:
	// ScriptChecks keeps an explicit choice.
	checksEnabled *bool
	// Invalid is why policy.toml could not be used (a TOML error, an
	// unknown key, an out-of-range value); nil when it is fine or absent.
	// An invalid file blocks every land but a repo owner's, whose lands
	// proceed under the defaults so the fix can land. Checks then fall
	// back to checks.toml. A policy.star that does not compile is Invalid
	// too (ScriptInvalid), and holds owners to the fix path as well.
	Invalid error
	// Unavailable is why the policy could not be read at all (a git read
	// failure, not a bad file); nil when it was read. A display surface that
	// can't read the policy builds its File with UnavailableFile, and the
	// approval evaluator then blocks with policy_unavailable rather than
	// guessing the default rules. The land gate never gets here: it refuses
	// the land outright when the read fails.
	Unavailable error
}

// UnavailableFile is the policy of a repo whose policy files could not be
// read: every review reads as blocked (policy_unavailable) and checks as
// enabled with nothing that can pass.
func UnavailableFile(err error) File {
	f := DefaultFile()
	f.Unavailable = err
	f.Checks = checkpolicy.Policy{Enabled: true}
	return f
}

// DefaultFile is the policy of a repo with neither file.
func DefaultFile() File {
	return File{Approvals: DefaultApprovals(), OnRed: OnRedRevert, PullRequests: PullRequestsImport}
}

type policyConfig struct {
	CLA       *string             `toml:"cla"`
	Checks    *checkpolicy.Config `toml:"checks"`
	Approvals *approvalsConfig    `toml:"approvals"`
	Prune     *pruneConfig        `toml:"prune"`
	Mirror    *mirrorConfig       `toml:"mirror"`
	Landing   *landingConfig      `toml:"landing"`
	CI        *ciConfig           `toml:"ci"`
	Vouch     *vouchConfig        `toml:"vouch"`
	Issues    *issuesConfig       `toml:"issues"`
}

// issuesConfig is the [issues] table: what a land needs of the issues its
// stack names.
type issuesConfig struct {
	RequireFixes *bool `toml:"require_fixes"`
}

// ciConfig is the [ci] table: the pushes besides reviews and the base
// branch that start builds on the repo's CI integrations.
type ciConfig struct {
	Branches []string `toml:"branches"`
	Tags     []string `toml:"tags"`
}

type landingConfig struct {
	OnRed *string `toml:"on_red"`
}

type mirrorConfig struct {
	GitHubManaged []string `toml:"github_managed"`
	PullRequests  *string  `toml:"pull_requests"`
}

type pruneConfig struct {
	Keep []string `toml:"keep"`
}

type approvalsConfig struct {
	MinLGTMs                  *int64       `toml:"min_lgtms"`
	RequireRequestedReviewers *bool        `toml:"require_requested_reviewers"`
	OwnersBypass              *bool        `toml:"owners_bypass"`
	Rules                     []ruleConfig `toml:"rules"`
}

type ruleConfig struct {
	Paths     []string `toml:"paths"`
	MinLGTMs  *int64   `toml:"min_lgtms"`
	OwnerLGTM *bool    `toml:"owner_lgtm"`
}

// ChecksConfigError is an invalid .gitstack/checks.toml in force (no
// policy.toml [checks] table supersedes it). LoadFile returns it together
// with the rest of the policy, so a land that skips the check gate (an
// owner's --skip-checks) can still apply the approval rules, as it could
// before policy.toml existed. Every other caller treats it as an error.
type ChecksConfigError struct{ Err error }

func (e *ChecksConfigError) Error() string { return e.Err.Error() }
func (e *ChecksConfigError) Unwrap() error { return e.Err }

// LoadFile reads the landing policy from rec's base branch in one git
// process. A missing file is not an error. An invalid policy.toml is
// reported in File.Invalid, not as an error, so callers can still apply the
// owner escape hatch; an unreadable repo is an error, and so is an invalid
// checks.toml in force (a *ChecksConfigError, returned with the rest of the
// policy filled in), as it always was.
func LoadFile(ctx context.Context, bare string, rec *registry.Repo) (File, error) {
	if rec == nil {
		return DefaultFile(), nil
	}
	return LoadFileAt(ctx, bare, rec, "refs/heads/"+rec.BaseBranch())
}

// LoadFileAt is LoadFile for the policy files at rev (a commit or a full
// ref name) rather than rec's base branch, e.g. a pending settings
// proposal's tip. rec still decides whether checks default on (checkpolicy.HasCI).
func LoadFileAt(ctx context.Context, bare string, rec *registry.Repo, rev string) (File, error) {
	if rec == nil || bare == "" {
		return DefaultFile(), nil
	}
	bodies, err := readFilesAt(ctx, bare, rev, ConfigPaths...)
	if err != nil {
		return File{}, err
	}
	return FileFromConfig(configMap(bodies), rec)
}

// MaxConfigBytes caps each of the landing policy's files; over it, the
// policy is invalid. It is policy.star's own cap (policyscript
// MaxScriptBytes), far above any real config.
const MaxConfigBytes = policyscript.MaxScriptBytes

// ConfigPaths are the files the landing policy is read from, for a caller
// that reads them itself and hands the bodies to FileFromConfig: in this
// order, policy.toml, checks.toml and policy.star.
var ConfigPaths = []string{PolicyPath, checkpolicy.ConfigPath, policyscript.Path}

// configMap keys bodies, read in ConfigPaths order, by path.
func configMap(bodies [][]byte) map[string][]byte {
	m := make(map[string][]byte, len(ConfigPaths))
	for i, p := range ConfigPaths {
		if i < len(bodies) && bodies[i] != nil {
			m[p] = bodies[i]
		}
	}
	return m
}

// FileFromBodies is FileFromConfig for the bodies of policy.toml and
// checks.toml alone, with no policy.star: what a caller that does not
// judge the script (yet) reads.
func FileFromBodies(policyBody, checksBody []byte, rec *registry.Repo) (File, error) {
	return FileFromConfig(map[string][]byte{PolicyPath: policyBody, checkpolicy.ConfigPath: checksBody}, rec)
}

// FileFromConfig is the landing policy from the bodies of the ConfigPaths
// files keyed by path (an absent or nil entry is an absent file), with
// LoadFileAt's errors: an invalid checks.toml in force is a
// *ChecksConfigError returned with the rest of the policy. rec decides
// whether checks default on (checkpolicy.HasCI); nil is the default policy.
//
// A policy.star that does not compile (ScriptInvalid), or a policy.toml
// or checks.toml that sets a rule beside it (scriptConflicts), makes the
// file Invalid; EvaluateApprovals holds a script that does not compile to
// the rule of one that fails on a review. A compile the evaluator could
// not run makes the file Unavailable.
func FileFromConfig(bodies map[string][]byte, rec *registry.Repo) (File, error) {
	f := DefaultFile()
	if rec == nil {
		return f, nil
	}
	policyBody, checksBody, script := bodies[PolicyPath], bodies[checkpolicy.ConfigPath], bodies[policyscript.Path]
	f.Script = script
	f.ChecksTomlExists = checksBody != nil
	f.defaultBranch = rec.BaseBranch()
	hasCI := checkpolicy.HasCI(rec)
	var (
		checksCfg *checkpolicy.Config
		cfg       policyConfig
		perr      error
	)
	// A config file over MaxConfigBytes is refused whole: a read cuts one
	// that is far over (gitfile.MaxBody), and a cut TOML file could parse
	// with its later rules missing.
	for _, p := range ConfigPaths {
		if n := len(bodies[p]); n > MaxConfigBytes {
			perr = fmt.Errorf("%s: the file is over the limit of %d KiB", p, MaxConfigBytes>>10)
			f.PolicyExists = policyBody != nil
			policyBody, checksBody, script = nil, nil, nil
			break
		}
	}
	if policyBody != nil {
		f.PolicyExists = true
		f.Vouch, f.HasVouch, f.VouchInvalid = vouchFromBody(policyBody)
		cfg, perr = parsePolicy(policyBody)
		if perr == nil {
			perr = checkManagedDefault(cfg, rec.BaseBranch())
		}
	}
	if perr == nil && script != nil {
		perr = scriptConflicts(cfg, checksBody != nil)
		if perr == nil {
			perr = compileScript(script)
			if errors.Is(perr, policyscript.ErrUnavailable) {
				// The evaluator could not run, which says nothing of the
				// script: no one can tell what the policy asks, so the
				// verdict is policy_unavailable (try again).
				f.Unavailable, perr = perr, nil
			}
		}
	}
	if perr != nil {
		f.Invalid = perr
		f.OnRed = OnRedNotify
		// An invalid file drops every rule, but GitHub-managed branches
		// are what keep GitStack from pushing over a branch GitHub owns,
		// so the list survives any other mistake in the file.
		f.GitHubManagedGlobs = lenientGitHubManaged(policyBody)
	}
	if policyBody != nil && perr == nil {
		if cfg.Approvals != nil {
			f.Approvals = cfg.Approvals.resolve()
			f.HasApprovals = true
			f.ApprovalRules = cfg.Approvals.rules()
		}
		if cfg.Prune != nil {
			f.PruneKeep = cfg.Prune.Keep
		}
		if cfg.CI != nil {
			f.CIBranches, f.CITags = cfg.CI.Branches, cfg.CI.Tags
		}
		if cfg.Mirror != nil {
			f.GitHubManagedGlobs = cfg.Mirror.GitHubManaged
			if cfg.Mirror.PullRequests != nil {
				f.PullRequests = PullRequests(*cfg.Mirror.PullRequests)
				f.HasPullRequests = true
			}
		}
		if cfg.CLA != nil {
			f.CLA = *cfg.CLA
		}
		if cfg.Issues != nil && cfg.Issues.RequireFixes != nil {
			f.RequireFixes = *cfg.Issues.RequireFixes
		}
		if cfg.Landing != nil && cfg.Landing.OnRed != nil {
			f.OnRed = OnRed(*cfg.Landing.OnRed)
			f.HasLanding = true
		}
		// An empty [checks] table sets nothing, so it counts as absent:
		// a bare header added while migrating must not silently turn a
		// linked repo's checks.toml gate off.
		if cfg.Checks != nil && (cfg.Checks.Enabled != nil || cfg.Checks.Required != nil || cfg.Checks.Dispatch != "") {
			checksCfg = cfg.Checks
			f.ChecksSource = PolicyPath
			f.ChecksTomlIgnored = checksBody != nil
		}
	}
	if checksCfg == nil && checksBody != nil {
		cfg, err := checkpolicy.Parse(checksBody)
		if err != nil {
			f.ChecksSource = checkpolicy.ConfigPath
			return f, &ChecksConfigError{Err: err}
		}
		checksCfg = &cfg
		f.ChecksSource = checkpolicy.ConfigPath
	}
	if checksCfg != nil {
		f.Checks = checksCfg.Policy(hasCI)
		f.checksEnabled = checksCfg.Enabled
	}
	return f, nil
}

// ScriptChecks is the required-checks policy for a land, or a review's
// display, whose policy.star results ask for required (the union of
// RequiredChecks over the reviews that land together): f.Checks when f has
// no script in force (HasScript). With one, required replaces [checks]
// required, and [checks] enabled and dispatch keep their meaning: an
// explicit enabled wins, else the checks are enabled when the script asks
// for any. A check the script asks for is enforced whether or not the repo
// has CI, as [checks] enabled = true is: the script asked for it by name.
func (f File) ScriptChecks(required []string) checkpolicy.Policy {
	if !f.HasScript() {
		return f.Checks
	}
	enabled := len(required) > 0
	if f.checksEnabled != nil {
		enabled = *f.checksEnabled
	}
	return checkpolicy.Config{Enabled: &enabled, Required: required, Dispatch: f.Checks.Dispatch}.Policy(false)
}

// ChecksEnabledKey is the [checks] enabled key the policy sets, nil when it
// sets none: what the settings form writes back beside a policy.star,
// where an unset key lets the script's check(...) requirements decide
// (ScriptChecks).
func (f File) ChecksEnabledKey() *bool {
	if f.checksEnabled == nil {
		return nil
	}
	v := *f.checksEnabled
	return &v
}

// ReadConfigAt reads the landing policy files (ConfigPaths) at rev, in
// that order, for FileFromBodies or FileFromConfig: a nil body for an absent file or an unborn branch. Its
// error is the one LoadFileAt reports for an unreadable repo.
func ReadConfigAt(ctx context.Context, bare, rev string) ([][]byte, error) {
	return readFilesAt(ctx, bare, rev, ConfigPaths...)
}

// parsePolicy decodes policy.toml strictly: an unknown key or table is an
// error rather than a silently ignored rule, because a misspelled
// min_lgtms would otherwise weaken the policy without anyone noticing.
func parsePolicy(body []byte) (policyConfig, error) {
	var cfg policyConfig
	dec := toml.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return policyConfig{}, fmt.Errorf("%s: %s", PolicyPath, describeTOMLError(err))
	}
	if cfg.CLA != nil {
		if err := validCLAPath(*cfg.CLA); err != nil {
			return policyConfig{}, fmt.Errorf("%s: cla: %w", PolicyPath, err)
		}
	}
	if c := cfg.Checks; c != nil {
		if err := checkpolicy.ValidateDispatch(c.Dispatch); err != nil {
			return policyConfig{}, fmt.Errorf("%s: %w", PolicyPath, err)
		}
		if err := checkpolicy.ValidateRequired(c.Required); err != nil {
			return policyConfig{}, fmt.Errorf("%s: %w", PolicyPath, err)
		}
	}
	if a := cfg.Approvals; a != nil && a.MinLGTMs != nil {
		if n := *a.MinLGTMs; n < 0 || n > MaxMinLGTMs {
			return policyConfig{}, fmt.Errorf("%s: approvals.min_lgtms must be between 0 and %d, got %d", PolicyPath, MaxMinLGTMs, n)
		}
	}
	if a := cfg.Approvals; a != nil {
		for i, r := range a.Rules {
			if err := r.validate(); err != nil {
				return policyConfig{}, fmt.Errorf("%s: approvals.rules #%d: %w", PolicyPath, i+1, err)
			}
		}
	}
	if p := cfg.Prune; p != nil {
		for _, g := range p.Keep {
			// path.Match reports a malformed pattern only while matching,
			// so a bad glob would otherwise silently keep nothing.
			if _, err := path.Match(g, ""); g == "" || err != nil {
				return policyConfig{}, fmt.Errorf("%s: prune.keep: invalid glob %q", PolicyPath, g)
			}
		}
	}
	if c := cfg.CI; c != nil {
		for key, globs := range map[string][]string{"ci.branches": c.Branches, "ci.tags": c.Tags} {
			for _, g := range globs {
				if _, err := path.Match(g, ""); g == "" || err != nil {
					return policyConfig{}, fmt.Errorf("%s: %s: invalid glob %q", PolicyPath, key, g)
				}
			}
		}
	}
	if v := cfg.Vouch; v != nil {
		if err := v.validate(); err != nil {
			return policyConfig{}, fmt.Errorf("%s: %w", PolicyPath, err)
		}
	}
	if l := cfg.Landing; l != nil && l.OnRed != nil {
		switch v := *l.OnRed; v {
		case string(OnRedRevert), string(OnRedNotify):
		case onRedTestFirst:
			return policyConfig{}, fmt.Errorf("%s: landing.on_red = %q (land only after CI passes on the exact result) is not supported yet; use %q or %q",
				PolicyPath, v, OnRedRevert, OnRedNotify)
		default:
			return policyConfig{}, fmt.Errorf("%s: landing.on_red must be %q or %q, got %q", PolicyPath, OnRedRevert, OnRedNotify, v)
		}
	}
	if m := cfg.Mirror; m != nil {
		for _, g := range m.GitHubManaged {
			if _, err := path.Match(g, ""); g == "" || err != nil {
				return policyConfig{}, fmt.Errorf("%s: mirror.github_managed: invalid glob %q", PolicyPath, g)
			}
		}
		if v := m.PullRequests; v != nil {
			switch *v {
			case string(PullRequestsImport), string(PullRequestsClose):
			default:
				return policyConfig{}, fmt.Errorf("%s: mirror.pull_requests must be %q or %q, got %q", PolicyPath, PullRequestsImport, PullRequestsClose, *v)
			}
		}
	}
	return cfg, nil
}

// checkManagedDefault refuses a [mirror] github_managed glob that matches
// the default branch: it is what every stack lands into, so GitHub can't
// own it.
func checkManagedDefault(cfg policyConfig, defaultBranch string) error {
	if cfg.Mirror == nil || defaultBranch == "" {
		return nil
	}
	for _, g := range cfg.Mirror.GitHubManaged {
		if ok, _ := path.Match(g, defaultBranch); ok {
			return fmt.Errorf("%s: mirror.github_managed %q matches the default branch %q, which GitStack must manage", PolicyPath, g, defaultBranch)
		}
	}
	return nil
}

// ManagedChecker returns a check of whether a branch is GitHub-managed under
// the landing policy on defaultBranch, read once on first use. For the git
// side's stack-base checks (store.CheckStackBase).
func ManagedChecker(ctx context.Context, bare, defaultBranch string) func(branch string) (bool, error) {
	var (
		f    File
		err  error
		read bool
	)
	return func(branch string) (bool, error) {
		if !read {
			read = true
			var bodies [][]byte
			if bodies, err = ReadConfigAt(ctx, bare, "refs/heads/"+defaultBranch); err == nil {
				f, _ = FileFromBodies(bodies[0], bodies[1], &registry.Repo{DefaultBranch: defaultBranch})
			}
		}
		if err != nil {
			return false, err
		}
		return f.GitHubManaged(branch), nil
	}
}

// lenientGitHubManaged reads [mirror].github_managed from a policy.toml that
// failed validation (an unknown key elsewhere, an out-of-range value, a bad
// glob), keeping the well-formed globs. Unparseable TOML yields nil: the
// list can't be known, and managed-branch enforcement fails open (a push to
// such a branch is let through, and nothing stops GitStack pushing it).
func lenientGitHubManaged(body []byte) []string {
	var cfg struct {
		Mirror *mirrorConfig `toml:"mirror"`
	}
	if err := toml.Unmarshal(body, &cfg); err != nil || cfg.Mirror == nil {
		return nil
	}
	var out []string
	for _, g := range cfg.Mirror.GitHubManaged {
		if _, err := path.Match(g, ""); g != "" && err == nil {
			out = append(out, g)
		}
	}
	return out
}

// GitHubManaged reports whether a [mirror] github_managed glob matches
// branch.
// The default branch never is: a glob matching it makes the file invalid,
// and the list recovered from an invalid file still must not refuse lands
// into it.
func (f File) GitHubManaged(branch string) bool {
	if branch == f.defaultBranch {
		return false
	}
	for _, g := range f.GitHubManagedGlobs {
		if ok, _ := path.Match(g, branch); ok {
			return true
		}
	}
	return false
}

// CIBuildsBranch reports whether a push to branch starts builds: a [ci]
// branches glob matches it and it is not the default branch, which
// builds after each land instead.
func (f File) CIBuildsBranch(branch string) bool {
	if branch == f.defaultBranch {
		return false
	}
	return matchAny(f.CIBranches, branch)
}

// CIBuildsTag reports whether a new tag starts builds: a [ci] tags glob
// matches it.
func (f File) CIBuildsTag(tag string) bool { return matchAny(f.CITags, tag) }

func matchAny(globs []string, s string) bool {
	for _, g := range globs {
		if ok, _ := path.Match(g, s); ok {
			return true
		}
	}
	return false
}

// PruneKeeps reports whether a [prune] keep glob matches branch.
func (f File) PruneKeeps(branch string) bool {
	for _, g := range f.PruneKeep {
		if ok, _ := path.Match(g, branch); ok {
			return true
		}
	}
	return false
}

func (a approvalsConfig) resolve() Approvals {
	out := DefaultApprovals()
	if a.MinLGTMs != nil {
		out.MinLGTMs = int(*a.MinLGTMs)
	}
	if a.RequireRequestedReviewers != nil {
		out.RequireRequestedReviewers = *a.RequireRequestedReviewers
	}
	if a.OwnersBypass != nil {
		out.OwnersBypass = *a.OwnersBypass
	}
	return out
}

// validate checks one [[approvals.rules]] entry: paths present and every
// glob well formed, min_lgtms present and in range.
func (r ruleConfig) validate() error {
	if len(r.Paths) == 0 {
		return errors.New("paths must list at least one glob")
	}
	for _, g := range r.Paths {
		if _, err := pathglob.Compile(g); err != nil {
			return fmt.Errorf("paths: %w", err)
		}
	}
	if r.MinLGTMs == nil {
		return errors.New("min_lgtms is required")
	}
	if n := *r.MinLGTMs; n < 0 || n > MaxMinLGTMs {
		return fmt.Errorf("min_lgtms must be between 0 and %d, got %d", MaxMinLGTMs, n)
	}
	return nil
}

// rules is the table's validated [[approvals.rules]], nil when it has none.
func (a approvalsConfig) rules() []ApprovalRule {
	if len(a.Rules) == 0 {
		return nil
	}
	out := make([]ApprovalRule, 0, len(a.Rules))
	for _, r := range a.Rules {
		out = append(out, ApprovalRule{Paths: r.Paths, MinLGTMs: int(*r.MinLGTMs), OwnerLGTM: r.OwnerLGTM != nil && *r.OwnerLGTM})
	}
	return out
}

// validCLAPath checks the cla key: a file's path inside the repo, relative
// and clean, so the land reads the same file the owner meant.
func validCLAPath(p string) error {
	switch {
	case p == "":
		return errors.New("must name a file, e.g. \"CLA.md\"")
	case strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") || strings.Contains(p, "\\"):
		return fmt.Errorf("%q must be a file's path in the repo, like CLA.md or docs/CLA.md", p)
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("%q must be a clean path inside the repo", p)
	}
	return nil
}

// CLAPath is policyBody's cla key, "" when the file is absent, invalid or
// names none: what the git side reads the agreement's blob from.
func CLAPath(policyBody []byte) string {
	if policyBody == nil {
		return ""
	}
	cfg, err := parsePolicy(policyBody)
	if err != nil || cfg.CLA == nil {
		return ""
	}
	return *cfg.CLA
}

// NeedsChangedFiles reports whether the approval policy in policyBody
// will ask for a review's changed files: it has path rules, or a cla key
// whose file is owner-controlled.
func NeedsChangedFiles(policyBody []byte) bool {
	return HasPathRules(policyBody) || CLAPath(policyBody) != ""
}

// HasPathRules reports whether policyBody is a valid policy.toml with at
// least one [[approvals.rules]] entry: whether the approval policy will
// ask for a review's changed files. The git side checks it before listing
// them, so a repo without rules pays no extra diff.
func HasPathRules(policyBody []byte) bool {
	if policyBody == nil {
		return false
	}
	cfg, err := parsePolicy(policyBody)
	return err == nil && cfg.Approvals != nil && len(cfg.Approvals.Rules) > 0
}

// describeTOMLError renders a go-toml error as one readable line: the
// unknown keys for a strict-mode miss, "line N: ..." for a decode error.
func describeTOMLError(err error) string {
	var strict *toml.StrictMissingError
	if errors.As(err, &strict) {
		keys := make([]string, 0, len(strict.Errors))
		for _, e := range strict.Errors {
			keys = append(keys, strings.Join(e.Key(), "."))
		}
		if len(keys) == 1 {
			return "unknown key " + keys[0]
		}
		return "unknown keys " + strings.Join(keys, ", ")
	}
	var de *toml.DecodeError
	if errors.As(err, &de) {
		row, _ := de.Position()
		return "line " + strconv.Itoa(row) + ": " + de.Error()
	}
	return err.Error()
}

// readFilesAt reads each path at rev. A path absent from rev, or an unborn
// branch, yields a nil body. It goes through gitfile, which caches by the
// commit rev resolves to on every call, so a policy change is in force as
// soon as it lands.
func readFilesAt(ctx context.Context, bare, rev string, paths ...string) ([][]byte, error) {
	bodies, err := gitfile.ReadAt(ctx, bare, rev, paths...)
	if err != nil {
		return nil, fmt.Errorf("read landing policy: %w", err)
	}
	return bodies, nil
}
