package proposal

import (
	"context"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
)

// PolicyBranch is the reserved settings branch .gitstack/policy.toml
// proposals live on: one open review at a time, independent of
// OwnersBranch.
const PolicyBranch = "settings/policy"

// ErrBadPolicyEdit reports a PolicyEdit outside what policy.toml accepts.
var ErrBadPolicyEdit = errors.New("proposal: invalid landing policy edit")

// PolicyEdit is the repo settings page's whole Landing policy form: the
// approval rules and the required checks the proposal should leave in force.
type PolicyEdit struct {
	MinLGTMs                  int
	RequireRequestedReviewers bool
	OwnersBypass              bool
	ChecksEnabled             bool
	ChecksRequired            []string
	// RequireFixes is [issues] require_fixes.
	RequireFixes bool
}

func (e PolicyEdit) approvals() reviewpolicy.Approvals {
	return reviewpolicy.Approvals{
		MinLGTMs:                  e.MinLGTMs,
		RequireRequestedReviewers: e.RequireRequestedReviewers,
		OwnersBypass:              e.OwnersBypass,
	}
}

func (e PolicyEdit) checks() checkpolicy.Policy {
	return reviewpolicy.NormalizeChecks(checkpolicy.Policy{Enabled: e.ChecksEnabled, Required: e.ChecksRequired})
}

// ProposePolicyEdit materializes (or updates) the review on PolicyBranch
// that makes .gitstack/policy.toml say edit. Like ProposeOwnersEdit it never
// writes the base branch, and the review is authored as refs.SystemULID.
//
// The edit starts from the pending proposal's files when one is open, else
// the base branch's, and always writes the whole [approvals] table. It
// writes a [checks] table only when the source policy.toml already had one,
// or when the submitted checks differ from the checks in force at the
// source (checks.toml included), keeping the source's dispatch, which the
// form does not edit; a written [checks] table supersedes
// checks.toml, so that file is deleted in the same commit. The source's
// cla key and its [[approvals.rules]], [prune], [mirror], [landing] and
// [vouch] tables, which the form does not edit, are carried over. An invalid
// source policy.toml is replaced outright. An edit that changes no rule at a
// valid source returns ErrNoChange.
func ProposePolicyEdit(ctx context.Context, git gitserver.Settings, rec *registry.Repo, edit PolicyEdit, requestedBy *users.User) (Result, error) {
	if requestedBy == nil {
		return Result{}, errors.New("proposal: requestedBy required")
	}
	if edit.MinLGTMs < 0 || edit.MinLGTMs > reviewpolicy.MaxMinLGTMs {
		return Result{}, fmt.Errorf("%w: min_lgtms must be between 0 and %d", ErrBadPolicyEdit, reviewpolicy.MaxMinLGTMs)
	}
	return propose(ctx, git, rec, PolicyBranch, true, func(sourceRev, baseTip string) ([]FileChange, string, error) {
		src, srcChecksBroken, err := loadPolicyAt(ctx, git, rec, sourceRev)
		if err != nil {
			return nil, "", err
		}
		base, baseChecksBroken := src, srcChecksBroken
		if baseTip != sourceRev {
			if base, baseChecksBroken, err = loadPolicyAt(ctx, git, rec, baseTip); err != nil {
				return nil, "", err
			}
		}
		approvals, checks := edit.approvals(), edit.checks()
		// The form does not edit dispatch, so a written [checks] table
		// keeps the source's.
		checks.Dispatch = src.Checks.Dispatch
		checksDiffer := srcChecksBroken || !checksEqual(src.Checks, checks)
		if src.Invalid == nil && src.Approvals == approvals && !checksDiffer && src.RequireFixes == edit.RequireFixes {
			return nil, "", ErrNoChange
		}
		var table *checkpolicy.Policy
		if src.ChecksSource == reviewpolicy.PolicyPath || checksDiffer {
			table = &checks
		}
		k := kept(src, rec.BaseBranch())
		k.RequireFixes = edit.RequireFixes
		changes := []FileChange{{Path: reviewpolicy.PolicyPath, Body: reviewpolicy.Render(approvals, src.ApprovalRules, table, k)}}
		// The tree is built on the base tip, so it is the base's checks.toml
		// that would be left behind, ignored, beside the new [checks] table.
		dropChecksToml := table != nil && base.ChecksTomlExists
		if dropChecksToml {
			changes = append(changes, FileChange{Path: checkpolicy.ConfigPath, Delete: true})
		}
		subject := policySubject(base, baseChecksBroken, approvals, checks, dropChecksToml)
		if base.RequireFixes != edit.RequireFixes {
			change := "require_fixes " + strconv.FormatBool(base.RequireFixes) + " -> " + strconv.FormatBool(edit.RequireFixes)
			if subject == "landing policy: rewrite policy.toml" {
				subject = "landing policy: " + change
			} else {
				subject += ", " + change
			}
		}
		return changes, subject + "\n\nRequested-by: " + requestedBy.Handle + " via repo settings", nil
	})
}

// kept is what the form does not edit, carried over from the source
// policy: its cla key, its [prune] globs, its [mirror] table, and its
// [landing] on_red (only when the source set it, so a default is not
// written out), and its [vouch] table.
func kept(src reviewpolicy.File, defaultBranch string) reviewpolicy.Kept {
	k := reviewpolicy.Kept{
		CLA:           src.CLA,
		PruneKeep:     src.PruneKeep,
		GitHubManaged: renderableManaged(src.GitHubManagedGlobs, defaultBranch),
	}
	if src.HasPullRequests {
		k.PullRequests = src.PullRequests
	}
	if src.HasLanding {
		k.OnRed = src.OnRed
	}
	if src.HasVouch {
		// An invalid [vouch] table gates both surfaces; written back as
		// that closed gate, so an edit elsewhere never opens it.
		v := src.Vouch
		k.Vouch = &v
	}
	return k
}

// renderableManaged drops github_managed globs that match the default branch,
// which make policy.toml invalid, so a form edit of an invalid file can fix
// it without losing the other managed branches.
func renderableManaged(globs []string, defaultBranch string) []string {
	var out []string
	for _, g := range globs {
		if ok, _ := path.Match(g, defaultBranch); !ok {
			out = append(out, g)
		}
	}
	return out
}

// loadPolicyAt reads the landing policy at rev. An invalid checks.toml in
// force is not an error here: checksBroken reports it, and the proposal
// replaces it with a [checks] table.
func loadPolicyAt(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev string) (f reviewpolicy.File, checksBroken bool, err error) {
	f, err = policyFileAt(ctx, git, rec, rev)
	var checksErr *reviewpolicy.ChecksConfigError
	if errors.As(err, &checksErr) {
		return f, true, nil
	}
	if err != nil {
		return reviewpolicy.File{}, false, fmt.Errorf("proposal: read landing policy: %w", err)
	}
	return f, false, nil
}

// policyFileAt is reviewpolicy.LoadFileAt read through the git side.
func policyFileAt(ctx context.Context, git gitserver.Settings, rec *registry.Repo, rev string) (reviewpolicy.File, error) {
	if rec == nil {
		return reviewpolicy.DefaultFile(), nil
	}
	files, err := git.ReadConfig(ctx, repoID(rec), rev, reviewpolicy.ConfigPaths)
	if err != nil {
		return reviewpolicy.File{}, fmt.Errorf("read landing policy: %w", err)
	}
	return reviewpolicy.FileFromBodies(files[reviewpolicy.PolicyPath], files[checkpolicy.ConfigPath], rec)
}

func checksEqual(a, b checkpolicy.Policy) bool {
	return a.Enabled == b.Enabled && slices.Equal(a.Required, b.Required)
}

// policySubject is the proposal's commit subject and review title: every
// rule the proposal changes against the base branch's policy, e.g.
// "landing policy: min_lgtms 1 -> 0, require checks build, lint". ASCII
// only.
func policySubject(base reviewpolicy.File, baseChecksBroken bool, a reviewpolicy.Approvals, checks checkpolicy.Policy, dropChecksToml bool) string {
	var parts []string
	if base.Invalid != nil {
		parts = append(parts, "fix invalid policy.toml")
	}
	if baseChecksBroken {
		parts = append(parts, "fix invalid checks.toml")
	}
	old := base.Approvals
	if old.MinLGTMs != a.MinLGTMs {
		parts = append(parts, "min_lgtms "+strconv.Itoa(old.MinLGTMs)+" -> "+strconv.Itoa(a.MinLGTMs))
	}
	if old.RequireRequestedReviewers != a.RequireRequestedReviewers {
		parts = append(parts, "require_requested_reviewers "+strconv.FormatBool(old.RequireRequestedReviewers)+" -> "+strconv.FormatBool(a.RequireRequestedReviewers))
	}
	if old.OwnersBypass != a.OwnersBypass {
		parts = append(parts, "owners_bypass "+strconv.FormatBool(old.OwnersBypass)+" -> "+strconv.FormatBool(a.OwnersBypass))
	}
	switch {
	case !checks.Enabled && base.Checks.Enabled:
		parts = append(parts, "stop requiring checks")
	case checks.Enabled && len(checks.Required) == 0 && !checksEqual(base.Checks, checks):
		parts = append(parts, "require checks with no names")
	case checks.Enabled && !checksEqual(base.Checks, checks):
		parts = append(parts, "require checks "+checkList(checks.Required))
	}
	if len(parts) == 0 {
		if dropChecksToml {
			parts = append(parts, "move checks.toml into policy.toml")
		} else {
			parts = append(parts, "rewrite policy.toml")
		}
	}
	return "landing policy: " + strings.Join(parts, ", ")
}

// checkList names up to three checks, then how many more.
func checkList(names []string) string {
	const shown = 3
	if len(names) <= shown {
		return strings.Join(names, ", ")
	}
	return strings.Join(names[:shown], ", ") + " and " + strconv.Itoa(len(names)-shown) + " more"
}
