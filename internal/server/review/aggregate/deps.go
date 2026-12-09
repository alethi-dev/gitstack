package aggregate

import (
	"context"
	"maps"
	"slices"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/gitserver/local"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// Deps is the injection seam for GetReview: the git side's review reads,
// the users store (for identity resolution), and the repos store (for
// ns/name → owner lookups by callers that need them). Both stores are
// read-only from reviewapi's perspective.
type Deps struct {
	Repos registry.Store
	Users users.Store
	// Reviews is the git side's review reads, which GetReview builds every
	// aggregate from. Nil reads RepoRoot in-process (gitserver/local).
	Reviews gitserver.ReviewReads
	// RepoRoot is the bare-repo root, for a caller that runs beside the
	// repos (tests): it backs Reviews when it is nil. App code sets that
	// instead and leaves it "".
	RepoRoot string

	// IntegrationLabel names an integration for the comments its token
	// wrote ("Buildkite acme/api"); nil or "" shows "integration".
	IntegrationLabel func(ctx context.Context, id string) string

	// OrgMembershipsFor returns the caller's org handle→role map, the same
	// data the auth path loads onto users.User. Capability computation builds
	// a synthetic user from the caller ULID, so org-derived access is
	// invisible unless it is threaded in here. Nil means no org grants.
	//
	// Accepted staleness: capability results are cached under the git-ETag
	// key (see GetReview in get.go), so a membership change does not refresh
	// cached capabilities until the next git write moves the ETag. Mutating
	// endpoints re-check fresh state at write time, so this is display-only
	// staleness — the same accepted class as repo-visibility flips.
	OrgMembershipsFor func(ctx context.Context, userULID string) map[string]string

	// CallerAgent reports whether the request's caller used an agent's
	// token (CallerUser.Agent). Nil reads every caller as a person, as a
	// browser session always is.
	CallerAgent func(ctx context.Context) bool

	// OrgMembersOf lists an org's members (the org membership store's
	// ListByOrgChecked), so the approval policy counts their LGTMs on the
	// org's repos (reviewpolicy.OrgApprovers). A failed read is an error.
	// Nil counts no org member.
	OrgMembersOf func(ctx context.Context, orgHandle string) ([]registry.OrgMember, error)

	// ReviewChecks reads what a review's per-review checks reported at its
	// tip, for policy.star's r.checks (httpapi's ReviewCheckResults); nil,
	// or a nil func returned for a repo with no builder, reads none.
	ReviewChecks func(ctx context.Context, rec *registry.Repo, rev *store.Review) reviewpolicy.CheckReader
	// ChecksVersion is a stamp of the per-review check requests, results
	// and dismissals of the reviews named: a cached aggregate whose
	// scripts read r.checks is served again only while it holds. Nil
	// serves such an aggregate until the git state moves.
	ChecksVersion func(ctx context.Context, rec *registry.Repo, reviewIDs []string) (string, error)

	// repo is the review's repo as GetReview resolved it from the request,
	// which the capabilities and the landing policy are computed for. The
	// name stored in a review record never picks the repo: after a rename
	// it names no repo, and after the old name is reused it names another.
	// Nil outside GetReview: no capability is granted then.
	repo *registry.Repo
	// landingPolicy is the landing policy of the snapshot GetReview built
	// from, so capabilities and the approval verdicts share one read. Nil
	// outside GetReview: reviewPolicyFile then reads it as the default.
	landingPolicy *reviewpolicy.File
	// orgApprovers is reviewpolicy.OrgApprovers for the review's repo, as
	// GetReview read it once for the capabilities, the approval verdicts
	// and the cache key. Nil outside GetReview: orgMembers reads it then.
	orgApprovers *[]registry.OrgMember
	// orgApproversErr is the error of the read behind orgApprovers.
	orgApproversErr error
	// touches is the snapshot's TouchesConfig: which reviews change an
	// owner-controlled .gitstack file.
	touches map[string]bool
	// policyChanges is the snapshot's PolicyChanges: what each review
	// changes, for policy.star.
	policyChanges map[string]gitserver.PolicyChange
	// scripts memoizes each review's policy.star funcs (scriptFuncsOf), so
	// the capabilities, the approval verdicts and the required checks run
	// the script once per review. Nil outside GetReview: nothing is kept.
	scripts map[string]reviewpolicy.ScriptFns
	// landedBase is the snapshot's LandedBase: where a rebase land's
	// commits start, "" when unknown.
	landedBase string
	// prAuthors lists, by review id, the accounts linked to the GitHub
	// author of each review of the stack mirrored from a pull request
	// (reviewpolicy.PRAuthors), as GetReview read them once. Nil outside
	// GetReview: no review has PR authors then.
	prAuthors map[string][]string
	// checksRead is set once a review's policy.star read r.checks (its
	// input held results, or its result is provisional): the aggregate
	// then depends on check results, which no git state covers. Nil
	// outside GetReview.
	checksRead *bool
	// checkResults keeps, by review id, the per-review check results its
	// policy.star read, for the findings the aggregate lists.
	checkResults map[string]map[string]policyscript.CheckResult
	// users is the users GetReview read in one query (WithUsers), by
	// ULID, nil for a ULID it read and found no user for. A ULID not in it
	// is read alone.
	users map[string]*users.User
}

// WithUsers returns d with the users ulids name read in one query
// (users.Store.ByULIDs), so resolving them reads nothing more. A ULID d
// read already is not read again. When the read fails each is read
// alone, as before.
func (d Deps) WithUsers(ctx context.Context, ulids []string) Deps {
	if d.Users == nil {
		return d
	}
	var want []string
	for _, u := range ulids {
		if _, ok := d.users[u]; !ok && !slices.Contains(want, u) {
			want = append(want, u)
		}
	}
	if len(want) == 0 {
		return d
	}
	ulids = want
	found, err := d.Users.ByULIDs(ctx, ulids)
	if err != nil {
		log.WarnContext(ctx, "review aggregate: read users", "err", err)
		return d
	}
	loaded := make(map[string]*users.User, len(ulids)+len(d.users))
	maps.Copy(loaded, d.users)
	for _, u := range ulids {
		loaded[u] = found[u]
	}
	d.users = loaded
	return d
}

// keepingUsers is d.Users with ByULIDs read through d.WithUsers, so the
// users it reads (an org's members, for OrgApprovers) are kept in d and
// GetReview's read of the review's people skips them.
type keepingUsers struct {
	users.Store
	d *Deps
}

func (k keepingUsers) ByULIDs(ctx context.Context, ulids []string) (map[string]*users.User, error) {
	*k.d = k.d.WithUsers(ctx, ulids)
	if k.d.users == nil {
		return k.Store.ByULIDs(ctx, ulids)
	}
	out := make(map[string]*users.User, len(ulids))
	for _, u := range ulids {
		if x, ok := k.d.users[u]; !ok {
			// The read failed: read them alone, as OrgApprovers did.
			return k.Store.ByULIDs(ctx, ulids)
		} else if x != nil {
			out[u] = x
		}
	}
	return out, nil
}

// UserByULID is d.Users.ByULID, answered from the users WithUsers read
// when it read ulid.
func (d Deps) UserByULID(ctx context.Context, ulid string) (*users.User, bool) {
	if u, ok := d.users[ulid]; ok {
		return u, u != nil
	}
	if d.Users == nil {
		return nil, false
	}
	return d.Users.ByULID(ctx, ulid)
}

// resolveUser is reviewpolicy.UserResolver answering a ULID from the
// users WithUsers read (UserByULID), so the approval policy and a
// policy.star's input resolve the review's people without reading them
// again.
func (d Deps) resolveUser(ctx context.Context) func(string) (string, string, bool) {
	fallback := reviewpolicy.UserResolver(ctx, d.Users)
	return func(entry string) (string, string, bool) {
		if u, ok := d.users[entry]; ok && u != nil {
			return u.ULID, u.Handle, true
		}
		return fallback(entry)
	}
}

// prAuthorsOf is the accounts linked to r's PR author, as GetReview read
// them.
func (d Deps) prAuthorsOf(r *store.Review) []string {
	return d.prAuthors[r.ReviewID]
}

// reviewAuthors is who counts as r's author (reviewpolicy.ReviewAuthors).
func (d Deps) reviewAuthors(r *store.Review) []string {
	return reviewpolicy.ReviewAuthors(r, d.prAuthorsOf(r))
}

// orgMembers is the members of rec's org whose LGTM the approval policy
// counts: the list GetReview read, else read now. The error is the read's,
// for ApprovalInput.OrgMembersUnread.
func (d Deps) orgMembers(ctx context.Context, rec *registry.Repo) ([]registry.OrgMember, error) {
	if d.orgApprovers != nil {
		return *d.orgApprovers, d.orgApproversErr
	}
	return reviewpolicy.OrgApprovers(ctx, rec, d.OrgMembersOf, d.Users)
}

// reviewReads is Deps.Reviews, or the in-process reads over RepoRoot.
func (d Deps) reviewReads() gitserver.ReviewReads {
	if d.Reviews != nil {
		return d.Reviews
	}
	return local.New(d.RepoRoot)
}

// CallerUser is the in-package Users-store row reviewapi needs for
// capability checks. Defined here so reviewapi can compute caps without
// exposing users.User in its public API.
type CallerUser struct {
	ULID    string
	Handle  string
	Name    string
	IsAdmin bool
	// GitHubID and GitHubLogin are the caller's linked GitHub user id and
	// last seen login, 0 and "" when they never connected GitHub. They
	// tell a PR-synced review's author apart, since GitHub lets no one
	// review their own pull request.
	GitHubID    int64
	GitHubLogin string
	// Agent: the caller used an agent's token (gs login --agent), which a
	// policy.star with AGENTS_BYPASS = False holds to its rules.
	Agent bool
}

// LookupCaller fetches the CallerUser for ulid via deps.Users. Returns the
// zero value when ulid is empty or not found.
func LookupCaller(ctx context.Context, deps Deps, ulid string) CallerUser {
	if ulid == "" || deps.Users == nil {
		return CallerUser{}
	}
	u, ok := deps.UserByULID(ctx, ulid)
	if !ok || u == nil {
		return CallerUser{}
	}
	return CallerUser{
		ULID:        u.ULID,
		Handle:      u.Handle,
		Name:        u.DisplayName,
		IsAdmin:     u.IsAdmin,
		GitHubID:    u.GitHubID,
		GitHubLogin: u.GitHubLogin,
	}
}
