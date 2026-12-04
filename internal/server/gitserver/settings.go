package gitserver

import (
	"context"
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// ConfigFiles maps a .gitstack file's repo path (".gitstack/policy.toml")
// to its contents. A file that does not exist is absent.
type ConfigFiles map[string][]byte

// Settings reads and proposes changes to the .gitstack files, which stay
// the source of truth for landing policy.
//
// A settings edit is a proposal: a review on a reserved branch, one open
// at a time, that an owner LGTMs and lands. Edits accumulate on the open
// proposal. The app renders the files from what the edit starts from
// (PendingProposal, then ReadConfig at its Source) and proposes them; the
// git side refuses with ErrStale when the proposal or the base branch
// moved in between, and the app starts over.
type Settings interface {
	// ReadConfig reads small config files at rev.
	ReadConfig(ctx context.Context, repo RepoID, rev string, paths []string) (ConfigFiles, error)
	// PendingProposal reports the open proposal on a reserved branch, if
	// any, and the commits an edit starts from. ErrNoBaseCommit when the
	// base branch has no commits.
	PendingProposal(ctx context.Context, repo RepoID, branch, baseBranch string) (Proposal, error)
	// ProposeSettings commits Files onto the reserved branch, on top of
	// the base branch's tip, and opens its review or adds a patchset to
	// the open one. The review is authored by the request's AuthorULID, the
	// system user when it is "".
	// ErrNoChange when every file already reads as proposed at Source.
	ProposeSettings(ctx context.Context, req ProposeSettingsRequest) (ProposalResult, error)
}

var (
	// ErrNoBaseCommit: the base branch has no commits, so there is
	// nothing to base a settings edit on.
	ErrNoBaseCommit = errors.New("proposal: default branch has no commits")
	// ErrNoChange: a settings edit that changes nothing.
	ErrNoChange = errors.New("no change")
)

// Proposal is where a settings edit starts.
type Proposal struct {
	// Review is the open proposal review, nil when there is none.
	Review *store.Review
	// Base is the base branch's tip.
	Base string
	// Source is what the edit starts from: the open proposal's tip, so
	// edits accumulate, else Base.
	Source string
}

// ProposeSettingsRequest is one settings edit. Files maps each path the
// edit writes to its new contents; a nil body deletes the path.
// ExpectBase and ExpectSource are the Proposal the files were rendered
// from. Message is the commit message; its first line titles a new
// review, and with Retitle also an updated one. AuthorULID authors a new
// review and pushes each patchset; "" is the system user, so an owner's
// own LGTM counts on a policy edit they asked for. A vouch edit is the
// asking writer's, so the approval rules apply to it honestly.
type ProposeSettingsRequest struct {
	Repo         RepoID
	Branch       string
	BaseBranch   string
	ExpectBase   string
	ExpectSource string
	Files        ConfigFiles
	Message      string
	Retitle      bool
	AuthorULID   string
}

// ProposalResult is the review a proposal opened or updated. Move is the
// reserved branch's move (Old "" when it was created); it happens with no
// push, so the app mirrors it itself.
type ProposalResult struct {
	ReviewID string
	Created  bool
	Move     BranchMove
}
