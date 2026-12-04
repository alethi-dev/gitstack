package server

import (
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// GitHubImportListingRequest asks Options.GitHubImportListing for what the
// import page shows Caller.
type GitHubImportListingRequest struct {
	Caller *users.User
	// Refresh skips the short-lived cache of GitHub's answers, so an app
	// the user just installed or a repository they just granted shows up.
	Refresh bool
}

// GitHubImportListing is every GitHub account the signed-in user can see
// through the GitStack app, each with the state that decides whether its
// repositories can be imported and, when they can, the repositories with
// what the preflight needs.
type GitHubImportListing struct {
	// Reconnect means the user's GitHub sign-in can't be used: it expired,
	// they revoked it, or the stored token can't be decrypted. Nothing
	// below can be checked until they authorize again, so Accounts is
	// empty and the page shows one reconnect banner.
	Reconnect bool
	Accounts  []GitHubImportAccount
}

// GitHubImportAccountState is the one thing an account row says about
// importing from it.
type GitHubImportAccountState string

const (
	// ImportAccountReady accounts list their repositories: the user's own
	// account, an org already on GitStack they belong to (or, as an admin
	// of the GitHub org, will join on import), or an org new to GitStack
	// that importing creates.
	ImportAccountReady GitHubImportAccountState = "ready"
	// ImportAccountAppNotInstalled: GitHub says the user is a member of an
	// org the app is not installed on.
	ImportAccountAppNotInstalled GitHubImportAccountState = "app_not_installed"
	// ImportAccountNotMemberHere: the org exists on GitStack and the user
	// is not a member: an owner removed them, or they are a plain member of
	// the GitHub org, whom only an org owner or admin adds.
	ImportAccountNotMemberHere GitHubImportAccountState = "not_member_here"
	// ImportAccountNoSeat: the user, an admin of the GitHub org, would join
	// the org on import, but it has no free member seat on its plan.
	ImportAccountNoSeat GitHubImportAccountState = "no_seat"
	// ImportAccountOutsideCollaborator: GitHub lists the org's installation
	// to the user but does not confirm them as a member.
	ImportAccountOutsideCollaborator GitHubImportAccountState = "outside_collaborator"
	// ImportAccountOtherUser: another person's account, visible because the
	// user collaborates on one of its repositories.
	ImportAccountOtherUser GitHubImportAccountState = "other_user"
	// ImportAccountNameUnavailable: the org's login can't become a GitStack
	// namespace (reserved, taken by a user, or held by a deleted account's
	// repositories).
	ImportAccountNameUnavailable GitHubImportAccountState = "name_unavailable"
	// ImportAccountSSORequired: the org enforces SAML SSO the user has not
	// authorized for GitStack.
	ImportAccountSSORequired GitHubImportAccountState = "sso_required"
	// ImportAccountUnverified: GitHub would not say whether the user is a
	// member (the app lacks the Members permission, or GitHub failed).
	ImportAccountUnverified GitHubImportAccountState = "unverified"
	// ImportAccountUnavailable: the installation's repositories could not
	// be listed (suspended, or GitHub failed).
	ImportAccountUnavailable GitHubImportAccountState = "unavailable"
	// ImportAccountNeedsOrgAdmin: the org is not on GitStack yet, and the
	// user is a plain member of it on GitHub; only an admin of it there can
	// create it here.
	ImportAccountNeedsOrgAdmin GitHubImportAccountState = "needs_org_admin"
)

// GitHubImportAccount is one GitHub account on the import page.
type GitHubImportAccount struct {
	Login string
	// AvatarURL is the account's GitHub avatar; "" shows its initial.
	// GitHubID is the account's GitHub id; 0 when unknown.
	AvatarURL string
	GitHubID  int64
	// Org is true for an organization, false for a personal account.
	Org   bool
	State GitHubImportAccountState
	// InstallationID is the app's installation on the account; 0 when the
	// app is not installed there.
	InstallationID int64
	// AllRepos: the installation covers every repository of the account.
	AllRepos bool
	// Namespace is where its repositories import: the user's handle or the
	// org's handle.
	Namespace string
	// NewOrg: the org is not on GitStack yet and importing creates it, with
	// the user as owner.
	NewOrg bool
	// Role is the user's role in an existing GitStack org; "" when they are
	// not a member yet and join on import.
	Role string
	// ConfigureURL is the installation's settings page on GitHub; ActionURL
	// is where the state's button goes (install, authorize SSO).
	ConfigureURL string
	ActionURL    string
	// Detail carries the state's specifics: why a name is unavailable.
	Detail string
	// Plan is the destination namespace's plan and usage; set for ready
	// accounts and for the no-seat state.
	Plan  GitHubImportPlan
	Repos []GitHubImportRepo
}

// GitHubImportPlan is a destination namespace's plan limits and what it
// already uses, for the plan-fit preflight. Limits use 0 for unlimited.
type GitHubImportPlan struct {
	// Tier is the plans.Tier name ("free", "pro", "max").
	Tier string
	// Enforced is false when the server does not enforce plans; the limits
	// below are then all 0.
	Enforced bool
	MaxRepos int
	Repos    int
	// PoolBytes is the namespace storage pool; UsedBytes what it holds now.
	PoolBytes int64
	UsedBytes int64
	// RepoCapBytes is the effective per-repository cap: the tighter of the
	// operator's and the plan's. RepoCapIsPlan says the plan's is the one
	// that binds, so the page names the plan rather than the server.
	RepoCapBytes  int64
	RepoCapIsPlan bool
	MaxMembers    int
	Members       int
}

// GitHubImportRepoBlock says why a repository can't be selected.
type GitHubImportRepoBlock string

const (
	ImportRepoImported    GitHubImportRepoBlock = "imported"
	ImportRepoNameTaken   GitHubImportRepoBlock = "name_taken"
	ImportRepoTooLarge    GitHubImportRepoBlock = "too_large"
	ImportRepoNameInvalid GitHubImportRepoBlock = "name_invalid"
	// ImportRepoTrialEnded: a private repo, and the destination's trial of
	// private repos ended on the free plan.
	ImportRepoTrialEnded GitHubImportRepoBlock = "trial_ended"
	// ImportRepoNotAdmin: GitHub says the user can see the repository but
	// is not its admin; importing makes the importer its admin here.
	ImportRepoNotAdmin GitHubImportRepoBlock = "not_admin"
)

// GitHubImportRepo is one repository an account offers.
type GitHubImportRepo struct {
	Owner         string
	Name          string
	RepoID        int64
	Private       bool
	Archived      bool
	Fork          bool
	DefaultBranch string
	// SizeBytes is GitHub's reported size; 0 when unknown.
	SizeBytes int64
	PushedAt  time.Time
	// Blocked is why it can't be imported; "" when it can.
	Blocked GitHubImportRepoBlock
	// ImportedAs is the GitStack ns/name already linked to it.
	ImportedAs string
}

// FullName is the repository's owner/name on GitHub.
func (r GitHubImportRepo) FullName() string { return r.Owner + "/" + r.Name }
