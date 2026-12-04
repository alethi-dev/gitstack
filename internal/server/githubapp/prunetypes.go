package githubapp

import "github.com/alethi-dev/gitstack/internal/server/repos/mirrorgit"

// The prune report the API answers is the git side's (repos/mirrorgit,
// which the git side runs pulls and prunes with), unchanged.

// PruneAction is one branch's prune outcome, as the API reports it.
type PruneAction = mirrorgit.PruneAction

// Per-branch prune outcomes (PruneAction.Action).
const (
	PruneDeleted       = mirrorgit.PruneDeleted
	PruneDeletedLocal  = mirrorgit.PruneDeletedLocal
	PruneKeptNotMerged = mirrorgit.PruneKeptNotMerged
	PruneKeptProtected = mirrorgit.PruneKeptProtected
	PruneKeptPolicy    = mirrorgit.PruneKeptPolicy
	PruneKeptDiverged  = mirrorgit.PruneKeptDiverged
	PruneError         = mirrorgit.PruneError
)

// How a merged branch was found merged (PruneAction.MergedBy).
const (
	MergedByAncestor    = mirrorgit.MergedByAncestor
	MergedByContent     = mirrorgit.MergedByContent
	MergedByPullRequest = mirrorgit.MergedByPullRequest
)
