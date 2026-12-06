package proposal

import (
	"context"
	"errors"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// PolicyBranch is the reserved settings branch the landing policy's
// proposals live on: one open review at a time.
const PolicyBranch = "settings/policy"

// ErrPolicyExists reports a starting policy proposed for a repo whose base
// branch has a .gitstack/policy.star already: a starter never replaces a
// script, which changes in a review like any file.
var ErrPolicyExists = errors.New("proposal: the base branch has " + policyscript.Path)

// ProposePolicyScript materializes (or updates) the review on PolicyBranch
// that adds .gitstack/policy.star with script, a starting policy from the
// repo settings page (docs/design/2026-12-05-policy-star-checks.md, Policy
// settings). Like every settings proposal it never writes the base branch;
// the review is authored as refs.SystemULID, with requestedBy in a
// Requested-by trailer, so the owner who asked can LGTM it. title is the
// commit's subject, and the review's: proposing another starter while the
// review is open replaces the script and retitles it. ErrPolicyExists when
// the base branch has a script; ErrNoChange when the open review already
// proposes this one.
func ProposePolicyScript(ctx context.Context, git gitserver.Settings, rec *registry.Repo, script []byte, title string, requestedBy *users.User) (Result, error) {
	if requestedBy == nil {
		return Result{}, errors.New("proposal: requestedBy required")
	}
	if len(script) == 0 {
		return Result{}, errors.New("proposal: empty policy script")
	}
	return propose(ctx, git, rec, PolicyBranch, true, func(_, baseTip string) ([]FileChange, string, error) {
		base, err := policyFileAt(ctx, git, rec, baseTip)
		if err != nil {
			return nil, "", fmt.Errorf("proposal: read landing policy: %w", err)
		}
		if base.Script != nil {
			return nil, "", ErrPolicyExists
		}
		return []FileChange{{Path: policyscript.Path, Body: script}},
			title + "\n\nRequested-by: " + requestedBy.Handle + " via repo settings", nil
	})
}
