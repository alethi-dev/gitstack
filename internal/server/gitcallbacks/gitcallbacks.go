// Package gitcallbacks is the app's in-process answer to the git side's
// questions (gitserver.Callbacks): who may push, what the registry knows
// about a repo, and what to do after a push. It delegates to the same
// billing, plans, storage, users, registry and GitHub code the hook server
// called directly before the boundary existed (issue #303), so the git
// side imports none of them.
//
// The contract says the decision callbacks fail closed: an error refuses.
// Where the push path has always let a push through on an internal lookup
// failure, this implementation keeps that by answering Allow with no
// error, and each such site says so.
package gitcallbacks

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/account/newaccount"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/account/reposizes"
	"github.com/alethi-dev/gitstack/internal/server/account/storage"
	"github.com/alethi-dev/gitstack/internal/server/account/syncmeter"
	"github.com/alethi-dev/gitstack/internal/server/activity"
	"github.com/alethi-dev/gitstack/internal/server/adminstate"
	"github.com/alethi-dev/gitstack/internal/server/automerge"
	"github.com/alethi-dev/gitstack/internal/server/billing"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/issues"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/cirun"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// Deps are the app stores and services the callbacks delegate to. Any may
// be nil, which leaves that concern inert, as when it is not configured:
// no registry means every repo's base branch is "main", no resolver or
// users store means no plan gate and no admin, no bus means no live
// updates, no mirror means no mirror pushes, CI sweeps or mirror warnings,
// no meter means pushes are not counted, no provider means no mirror
// credentials. Git is the git side the mirror's CI sweeps read through.
type Deps struct {
	Repos registry.Store
	Users users.Store
	// OrgMembers gives the pusher's org memberships, which carry write on
	// their orgs' repos (authz.CanWrite); nil gives none, so an org member
	// without a grant of their own pushes only to their lane.
	OrgMembers interface {
		MembershipsFor(ctx context.Context, userULID string) map[string]string
	}
	Resolver *billing.Resolver
	Bus      *events.Bus
	Mirror   *githubapp.Mirror
	Meter    *syncmeter.Meter
	// Lands decides lands (ApproveLand); nil refuses every land.
	Lands LandGate
	// Tickets keeps the mirror pushes each stack operation queued, for the
	// operation's caller; nil keeps none.
	Tickets  *MirrorTickets
	Provider githubapp.Provider
	Git      ciSweeper
	// Sizes keeps the repo sizes the git side reports; nil drops them.
	Sizes *reposizes.Store
	// Measure measures, on the git side, the repos the namespace read-only
	// gate finds with no reported size; nil measures nothing.
	Measure storage.Measurer
	// AdmitFetch is the check every fetch from GitHub into a repo passes
	// first (its size cap, the data volume's free space), asked for the
	// fetch a land makes; nil admits every fetch.
	AdmitFetch func(ctx context.Context, repo gitserver.RepoID) error
	// Activity counts each accepted push on the pusher's contribution
	// chart; nil counts nothing.
	Activity *activity.Recorder
	// Commits is kicked whenever a repo's default branch moves, to count
	// its new commits for the chart's Commits mode; nil counts nothing.
	Commits *activity.CommitIndex
	// NewAccounts caps a new account's lane pushes a day; nil caps nothing.
	NewAccounts *newaccount.Limiter
	// Moderation is the repos' block lists: a blocked user's pushes are
	// refused. Nil blocks no one.
	Moderation *moderation.Store
	// Automerge is the stacks' automerge flags: a change that moves a
	// pinned review tip, or adds a review to a pinned stack, turns the
	// flag off (disarmStalePin). Nil leaves the flags alone; the automerge
	// land still refuses a stale pin.
	Automerge *automerge.Store
	// CIEvents queues the builds a ref move starts on the repo's CI
	// integrations (the base branch after a land, [ci] branch pushes and
	// tags); nil queues none.
	CIEvents CIEvents
	// Integrations are the repos' integrations and tokens: a push by an
	// integration's token is decided by its scopes. Nil refuses them.
	Integrations *integrations.Store
	// Audit records what integrations' tokens push; nil records nothing.
	Audit *adminstate.AuditWriter
	// Vouch is the repos' vouch gate: with a [vouch] policy, lane pushes
	// need a vouch or are refused to a denounced account. Nil gates
	// nothing.
	Vouch *vouch.Gate
	// Issues links a stack to the issues its manifest names under fixes,
	// as a push records it (package issues); nil links nothing.
	Issues IssueLinks
	// PushPolicy queues the push(p) evaluations of the refs a push or
	// land moved (package pushpolicy); nil queues none.
	PushPolicy PushPolicy
	// PolicyEvals queues a stack whose reviews an operation changed, for
	// the HTTP node's policy-eval job to run policy.star on and plan its
	// checks (package policyevals); nil queues none.
	PolicyEvals PolicyEvals
}

// PushPolicy queues push(p) for moved refs. It runs while the operation
// that moved them may still hold the repo's lock, so it only writes rows;
// a job evaluates them.
type PushPolicy interface {
	RefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved)
}

// PolicyEvals queues stacks for evaluation. It runs while the operation
// that changed them may still hold the repo's lock, so it only writes a
// row.
type PolicyEvals interface {
	Enqueue(ctx context.Context, repoID, stack string) error
}

// IssueLinks checks the issue references a push adds and writes the links
// a pushed manifest names. LinkFixes and UnlinkFixes run while the push
// publishes, so they only write rows.
type IssueLinks interface {
	// CheckRefs refuses a reference no tracker of rec answers to, or whose
	// key its tracker refuses, with the error to show.
	CheckRefs(ctx context.Context, rec registry.Repo, refs []string) error
	// LinkFixes and UnlinkFixes record by on the issues' timelines.
	LinkFixes(ctx context.Context, rec registry.Repo, branch string, fixes []string, by issues.Pusher)
	// UnlinkFixes drops the links of the references the push took out
	// (dropped), unless one it kept names the same issue.
	UnlinkFixes(ctx context.Context, rec registry.Repo, branch string, dropped, kept []string, by issues.Pusher)
}

// CIEvents queues CI builds for moved refs. It runs while the operation
// that moved them may still hold the repo's lock, so it only writes the
// requests; a job delivers them.
type CIEvents interface {
	CIRefsMoved(ctx context.Context, rec registry.Repo, e gitserver.BranchesMoved)
}

// ciSweeper is the part of the git side (gitserver.GitHub) the mirror's CI
// sweeps (cirun.Sweep) read and retire requests through.
type ciSweeper interface {
	StaleCIRequests(ctx context.Context, repo gitserver.RepoID) (map[string]string, error)
	DropCIRequest(ctx context.Context, repo gitserver.RepoID, reviewID, sha string) error
}

// Callbacks implements gitserver.Callbacks in-process.
type Callbacks struct {
	cfg *config.Config
	d   Deps
	// storageCache is this instance's storage-measurement cache,
	// deliberately a second instance rather than httpapi's: the two share
	// no object graph. httpapi invalidates its own cache after a
	// receive-pack and after a repo delete (httpapi.deleteRepoStorage);
	// this one only expires, so a pool reading here lags by up to
	// storage.TTL.
	//
	// IT LAGS IN BOTH DIRECTIONS, and they are not equally benign. On
	// GROWTH it holds the pre-push total, so it UNDER-counts, which ALLOWS.
	// On SHRINK it holds the pre-delete total, so it OVER-counts, which
	// REFUSES, and it refuses precisely the user who just did what the
	// refusal told them to do.
	//
	// That is accepted rather than fixed. This cache cannot be invalidated
	// from httpapi's delete path without inventing a cross-node
	// invalidation channel. On the normal path the transport check in
	// httpapi/git.go admits or refuses first and IS invalidated on delete,
	// so the user is unblocked immediately in the single-process
	// deployment. The whole gate is advisory (off unless
	// GITSTACK_PLAN_ENFORCE, admin-bypassed, fail-open) and both directions
	// self-heal within one TTL.
	//
	// With Deps.Sizes wired (#303) the gate reads the sizes the git side
	// reports, fresh on every check, and this cache serves only the repos
	// with no report yet, so the lag above is gone for every reported repo.
	storageCache *storage.Cache
}

var _ gitserver.Callbacks = (*Callbacks)(nil)

// New returns the callbacks for cfg over d.
func New(cfg *config.Config, d Deps) *Callbacks {
	return &Callbacks{cfg: cfg, d: d, storageCache: storage.NewCache()}
}

// errNotWired is ApproveLand's error when no land gate (Deps.Lands) is wired.
var errNotWired = errors.New("gitcallbacks: not wired yet")

// AuthorizePush is the ref access check (refAccess), then the plan gate
// on a push, with the site-admin bypass, checked in that order: the admin
// lookup first, then the namespace's read-only state. It never returns an error: an unknown or unreadable
// pusher is simply not an admin (fail closed on the bypass), and every
// failure to read the plan or usage lets the push through (fail open on
// the gate), as the hook did before the boundary.
func (c *Callbacks) AuthorizePush(ctx context.Context, req gitserver.PushAuthorization) (gitserver.Verdict, error) {
	allow := gitserver.Verdict{Allow: true}
	// An archived repo takes no push from anyone: writers, lane
	// contributors, integrations and site admins alike, so this comes
	// before every branch below.
	if rec, found := c.repo(ctx, req.Repo); found && rec.Archived() {
		return archivedVerdict(rec, true), nil
	}
	ns, name, ok := c.repoName(ctx, req.Repo)
	if !ok {
		return allow, nil
	}
	if id, ok := strings.CutPrefix(req.PusherULID, gitserver.IntegrationActorPrefix); ok {
		if v := c.integrationPushAccess(ctx, ns, name, req, id); v != nil {
			return *v, nil
		}
	} else if v := c.refAccess(ctx, ns, name, req); v != nil {
		return *v, nil
	}
	if len(req.UnrelatedBranches) > 0 {
		if rec, found := c.repo(ctx, req.Repo); found {
			if v := c.unrelatedHistoryVerdict(ctx, rec, req.UnrelatedBranches); v != nil {
				return *v, nil
			}
		}
	}
	if v := c.checkFixes(ctx, req); v != nil {
		return *v, nil
	}
	if laneOnly(req.Refs) {
		// The namespace's plan and storage gate is the owner's: a push
		// that writes only lanes is the contributor's, and the lane caps
		// (pre-receive) bound it instead.
		return allow, nil
	}
	if c.pusherIsAdmin(ctx, req.PusherULID) {
		return allow, nil
	}
	reason := c.repoReadOnlyReason(ctx, ns, req.Repo)
	if reason == nil {
		return allow, nil
	}
	if reason.Trial() {
		return gitserver.Verdict{Code: "trial_ended", Message: c.rejectTrialEnded(reason)}, nil
	}
	return gitserver.Verdict{Code: "plan_readonly", Message: rejectPlanReadOnly(reason)}, nil
}

// repoReadOnlyReason mirrors httpapi.Server.repoReadOnlyReason: the
// namespace's reason, and for a private repo on the hosted service its
// namespace's ended trial too. A repo the registry cannot find is checked
// as the namespace alone.
func (c *Callbacks) repoReadOnlyReason(ctx context.Context, ns string, id gitserver.RepoID) *billing.ReadOnlyReason {
	if c.cfg == nil || !c.cfg.Hosted || !c.cfg.Plans.Enforce || c.d.Resolver == nil {
		return c.namespaceReadOnlyReason(ctx, ns)
	}
	rec, ok := c.repo(ctx, id)
	if !ok || rec.Visibility != registry.VisibilityPrivate {
		return c.namespaceReadOnlyReason(ctx, ns)
	}
	return c.d.Resolver.PrivateRepoReadOnlyReason(ctx, ns, c.usage(), time.Now())
}

// rejectTrialEnded is the push refusal for a private repo whose
// namespace's trial ended. The literal token "gs-trial-ended:" is the
// machine tag internal/gs/push/diagnose.go matches; it MUST remain the
// exact first token of the first line, as "gs-plan-readonly:" is.
func (c *Callbacks) rejectTrialEnded(reason *billing.ReadOnlyReason) string {
	return "gs-trial-ended: " + reason.TrialSentence() + ".\n" + reason.TrialRemedy(c.cfg.PublicURL) + "\n"
}

// pusherIsAdmin reports whether the pushing user is a site admin. Site
// admins bypass every plan gate. Fails closed (false) when the actor is
// unknown: an empty pusher ULID (no authenticated session reached
// receive-pack), a lookup failure or no users store never grants the
// bypass.
func (c *Callbacks) pusherIsAdmin(ctx context.Context, pusherULID string) bool {
	if c.d.Users == nil || pusherULID == "" {
		return false
	}
	u, ok := c.d.Users.ByULID(ctx, pusherULID)
	return ok && u != nil && u.IsAdmin
}

// namespaceReadOnlyReason mirrors httpapi.Server.namespaceReadOnlyReason:
// nil means writable, including when enforcement is off or no resolver is
// wired. A plan the resolver could not read also fails open
// (ReadOnlyReason): never lock a namespace out of writes over an internal
// lookup failure.
//
// It returns the REASON rather than a bool so the rejection can name the
// quota that was hit.
func (c *Callbacks) namespaceReadOnlyReason(ctx context.Context, ns string) *billing.ReadOnlyReason {
	if c.cfg == nil || !c.cfg.Plans.Enforce || c.d.Resolver == nil {
		return nil
	}
	return c.d.Resolver.ReadOnlyReason(ctx, ns, c.usage())
}

// registryUsage adapts the registry and storage cache to
// billing.UsageSource.
//
// The count caps are enforced on the API side, at the action that grows
// them; the push path needs no count.
type registryUsage struct {
	storage storage.Counter
}

// NamespaceStorageBytes is the namespace's storage pool consumption. This
// runs on every push, so it is cached, and an incomplete measurement
// returns 0 rather than freezing a namespace over a failed directory read.
func (u registryUsage) NamespaceStorageBytes(ctx context.Context, ns string) int64 {
	n, err := u.storage.NamespaceBytes(ctx, ns)
	if err != nil {
		log.WarnContext(ctx, "namespace storage incomplete; read-only check fails open", "ns", ns, "err", err)
		return 0
	}
	return n
}

// usage builds the UsageSource for one check. The Counter value is cheap;
// the cache it carries is this instance's, so the TTL is process-wide.
func (c *Callbacks) usage() registryUsage {
	counter := storage.Counter{Repos: c.d.Repos, Measure: c.d.Measure, Cache: c.storageCache}
	if c.d.Sizes != nil {
		counter.Reported = c.d.Sizes
	}
	return registryUsage{storage: counter}
}

// rejectPlanReadOnly is the push refusal for a namespace that is over its
// plan limits. The literal token "gs-plan-readonly:" is the machine tag
// internal/gs/push/diagnose.go parses to render the CLI's friendly
// three-option message; it MUST remain the exact first token of the first
// line. No "remote: " prefix: git adds one per line when it relays hook
// stderr to the client.
//
// The limit clause and its quantified detail come from
// billing.ReadOnlyReason, the same source httpapi's two renderers compose.
// A nil reason keeps the original generic sentence.
func rejectPlanReadOnly(reason *billing.ReadOnlyReason) string {
	msg := "gs-plan-readonly: this namespace is " + reason.Clause() + " and is read-only.\n"
	if d := reason.Detail(); d != "" {
		msg += d + ".\n"
	}
	return msg + "email " + plans.ContactEmail + " to raise the limit, or export or delete repos to get under it\n"
}

// repo looks repo up in the registry by its id (registry.Resolve), so a
// RepoID made before a rename finds the renamed repo and never one that
// took its old name. ok is false when there is no registry, the ID is
// malformed, or no such repo is registered.
func (c *Callbacks) repo(ctx context.Context, id gitserver.RepoID) (*registry.Repo, bool) {
	return registry.Resolve(ctx, c.d.Repos, id)
}

// repoName is the repo's current name (registry.CurrentName): the
// callbacks key name-keyed rows and messages on it, never on the name a
// RepoID was made with.
func (c *Callbacks) repoName(ctx context.Context, id gitserver.RepoID) (ns, name string, ok bool) {
	return registry.CurrentName(ctx, c.d.Repos, id)
}

// RepoPolicy returns the registry's base branch and mirror link for repo.
// A repo the registry does not know (or no registry at all) answers with
// the "main" default and no error, as the hook always did.
func (c *Callbacks) RepoPolicy(ctx context.Context, repo gitserver.RepoID) (gitserver.RepoPolicy, error) {
	rec, ok := c.repo(ctx, repo)
	if !ok {
		return gitserver.RepoPolicy{BaseBranch: "main"}, nil
	}
	return gitserver.RepoPolicy{BaseBranch: rec.BaseBranch(), MirrorLinked: mirrorEnabled(rec), Archived: rec.Archived(),
		UnrelatedHistoryCheck: rec.TookOverName}, nil
}

// unrelatedHistoryVerdict refuses a push to rec that moves branches to
// history unrelated to rec's, rec having taken over the name of a renamed
// repo: the push most likely comes from a clone of that repo, still
// pointed at its old name. It names where that repo is now (taken).
func (c *Callbacks) unrelatedHistoryVerdict(ctx context.Context, rec *registry.Repo, branches []string) *gitserver.Verdict {
	taken, err := c.d.Repos.TakenOver(ctx, rec.ID)
	if err != nil || len(taken) == 0 {
		return nil
	}
	now := taken[0].RepoNamespace + "/" + taken[0].RepoName
	// No "remote: " prefix: git adds one to each line it relays.
	msg := "error: unrelated_history: " + strings.Join(branches, ", ") + " shares no history with " + rec.QualifiedName() + ".\n" +
		"This name belonged to the repo now at " + now + "; your clone may still point here.\n" +
		"Point it at that repo: gs remote set-url origin " + c.cloneURL(now) + "\n" +
		"An owner of " + rec.QualifiedName() + " can turn this check off in its settings.\n"
	v := refuse("unrelated_history", msg)
	v.Status = http.StatusConflict
	return v
}

// cloneURL is the clone URL of the repo qual ("ns/name") on this server,
// or qual itself when the server's public URL is unknown.
func (c *Callbacks) cloneURL(qual string) string {
	if c.cfg == nil || c.cfg.PublicURL == "" {
		return qual
	}
	return strings.TrimSuffix(c.cfg.PublicURL, "/") + "/" + qual + ".git"
}

// archivedVerdict refuses a write to rec, an archived repo. A push's text
// leads with the machine tag gs matches (internal/gs/push/diagnose.go),
// with no "remote: " prefix: git adds one per line.
func archivedVerdict(rec *registry.Repo, push bool) gitserver.Verdict {
	msg := rec.QualifiedName() + " is archived, so it is read-only"
	if push {
		msg = gitserver.RepoArchivedTag + " " + msg + "\nan owner can unarchive it: gs repo unarchive " + rec.QualifiedName() + "\n"
	}
	return gitserver.Verdict{Status: http.StatusConflict, Code: gitserver.RepoArchivedCode, Message: msg}
}

// ResolveIdentity returns the user's handle, admin bit, and the git author
// of the commits the server writes for them (users.ResolveCommitIdentity):
// the name and email they chose in Settings, else their GitHub noreply
// address when GitHub is connected, else GitStack's on this server's
// public host. Post-as-self plays no part: it governs GitHub write-backs,
// which need the user's token; an author line needs none.
func (c *Callbacks) ResolveIdentity(ctx context.Context, userULID string) (gitserver.Identity, error) {
	if c.d.Users == nil {
		return gitserver.Identity{}, errors.New("gitcallbacks: no users store")
	}
	u, ok := c.d.Users.ByULID(ctx, userULID)
	if !ok || u == nil {
		return gitserver.Identity{}, errors.New("gitcallbacks: unknown user " + userULID)
	}
	name, email := users.ResolveCommitIdentity(ctx, c.d.Users, u, c.cfg.NoreplyHost())
	return gitserver.Identity{Handle: u.Handle, Name: name, Email: email, IsAdmin: u.IsAdmin}, nil
}

// MirrorCredentials returns the repo's mirror remote with a fresh
// installation token (see MirrorRemote).
func (c *Callbacks) MirrorCredentials(ctx context.Context, repo gitserver.RepoID) (gitserver.Remote, error) {
	return MirrorRemote{Repos: c.d.Repos, Provider: c.d.Provider}.MirrorCredentials(ctx, repo)
}

// LandMirror answers from the registry's GitHub link, the mirror queue's
// lease bases and the fetch gate. A repo that pushes nothing to GitHub (no
// link, mirroring off, or no mirror queue wired) answers with no Remote,
// and so does one whose fetch the gate refuses, with the reason.
func (c *Callbacks) LandMirror(ctx context.Context, repo gitserver.RepoID, branch string) (gitserver.LandMirror, error) {
	rec, ok := c.repo(ctx, repo)
	if !ok || c.d.Mirror == nil || !mirrorEnabled(rec) {
		return gitserver.LandMirror{}, nil
	}
	if c.d.AdmitFetch != nil {
		if err := c.d.AdmitFetch(ctx, repo); err != nil {
			return gitserver.LandMirror{FetchRefused: err.Error()}, nil
		}
	}
	remote, err := c.MirrorCredentials(ctx, repo)
	if err != nil {
		return gitserver.LandMirror{}, err
	}
	if !remote.Enabled || remote.URL == "" {
		return gitserver.LandMirror{}, nil
	}
	return gitserver.LandMirror{Remote: remote.URL, Known: c.d.Mirror.KnownTips(ctx, *rec)["refs/heads/"+branch]}, nil
}

// MirrorFailures lists the mirror refs whose last push failed. Silent (no
// failures, no error) when no mirror is wired, the repo is unknown, its
// link is unconfigured or disabled, or the status read fails.
func (c *Callbacks) MirrorFailures(ctx context.Context, repo gitserver.RepoID) ([]gitserver.MirrorFailure, error) {
	if c.d.Mirror == nil {
		return nil, nil
	}
	rec, ok := c.repo(ctx, repo)
	if !ok || !mirrorEnabled(rec) {
		return nil, nil
	}
	statuses, err := c.d.Repos.ListGitHubMirrorRefStatus(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return nil, nil
	}
	var out []gitserver.MirrorFailure
	for _, st := range statuses {
		// A pull request's branch is never mirrored, so a failure left
		// from before that rule never clears: it is not reported.
		if strings.TrimSpace(st.Error) == "" || githubapp.IsPRRef(st.Ref) {
			continue
		}
		out = append(out, gitserver.MirrorFailure{Ref: st.Ref, At: st.At, Error: st.Error})
	}
	return out, nil
}

// Publish runs the app's side effects for an event, synchronously, before
// the git side replies. Every handler is best-effort and logs its own
// failures, so Publish never returns an error.
func (c *Callbacks) Publish(ctx context.Context, ev gitserver.Event) error {
	switch e := ev.(type) {
	case gitserver.ReviewsChanged:
		c.reviewsChanged(e)
		c.disarmStalePin(ctx, e)
		c.linkFixes(ctx, e)
		c.queuePolicyEval(ctx, e)
	case gitserver.BranchesMoved:
		c.kickCommitIndex(ctx, e)
		c.ciRefsMoved(ctx, e)
		c.pushPolicyRefsMoved(ctx, e)
		if e.Cause == gitserver.CausePush {
			c.branchesMoved(ctx, e)
		} else {
			c.stackMoved(ctx, e)
		}
	case gitserver.ServerCommits:
		c.serverCommits(ctx, e)
	case gitserver.RepoSize:
		return c.repoSize(ctx, e)
	}
	return nil
}

// queuePolicyEval queues the stack of an operation that moved its
// reviews' tips or reshaped it (a push, a land, a restack, an abandon),
// so policy.star runs on its open reviews and the planner asks for and
// cancels their checks (Deps.PolicyEvals). An edit of a title or of
// reviewers queues nothing: the script's verdict on it can wait for a read.
func (c *Callbacks) queuePolicyEval(ctx context.Context, e gitserver.ReviewsChanged) {
	if c.d.PolicyEvals == nil || e.Repo.ID == "" || e.Branch == "" || (len(e.Patchsets) == 0 && !e.StackChanged) {
		return
	}
	if err := c.d.PolicyEvals.Enqueue(ctx, e.Repo.ID, e.Branch); err != nil {
		log.WarnContext(ctx, "queue a policy evaluation", "repo", e.Repo.String(), "branch", e.Branch, "err", err)
	}
}

// checkFixes refuses a push whose manifest adds an issue reference the
// repo can't resolve: an unknown prefix (the refusal lists the repo's
// prefixes) or a key its tracker refuses. Resolving is syntax only; a
// lookup failure lets the push through, as the push path does elsewhere.
func (c *Callbacks) checkFixes(ctx context.Context, req gitserver.PushAuthorization) *gitserver.Verdict {
	if c.d.Issues == nil || len(req.Fixes) == 0 {
		return nil
	}
	rec, ok := c.repo(ctx, req.Repo)
	if !ok {
		return nil
	}
	err := c.d.Issues.CheckRefs(ctx, *rec, req.Fixes)
	var unknown *issues.UnknownPrefixError
	var bad *issues.BadKeyError
	switch {
	case errors.As(err, &unknown):
		return &gitserver.Verdict{Code: "issue_prefix_unknown", Message: "remote: error: --fixes " + unknown.Error() + "\n"}
	case errors.As(err, &bad):
		return &gitserver.Verdict{Code: "issue_ref_invalid", Message: "remote: error: --fixes " + bad.Error() + "\n"}
	case err != nil:
		log.WarnContext(ctx, "pre-receive: check issue references; letting the push through", "repo", rec.QualifiedName(), "err", err)
	}
	return nil
}

// linkFixes writes the issue links of the issues a recorded push's
// manifest names under fixes, and drops those of the issues it took out
// (Deps.Issues).
func (c *Callbacks) linkFixes(ctx context.Context, e gitserver.ReviewsChanged) {
	if c.d.Issues == nil || (len(e.Fixes) == 0 && len(e.Unfixed) == 0) {
		return
	}
	rec, ok := c.repo(ctx, e.Repo)
	if !ok {
		return
	}
	by := pusherOf(e.Reviews)
	if len(e.Fixes) > 0 {
		c.d.Issues.LinkFixes(ctx, *rec, e.Branch, e.Fixes, by)
	}
	if len(e.Unfixed) > 0 {
		c.d.Issues.UnlinkFixes(ctx, *rec, e.Branch, e.Unfixed, e.Fixes, by)
	}
}

// pusherOf is who a push's links are recorded as: the stack's top open
// review and its author.
func pusherOf(reviews []gitserver.ReviewRecord) issues.Pusher {
	var by issues.Pusher
	top := -1
	for _, r := range reviews {
		if r.Review.Status == store.StatusOpen && r.Review.PositionInStack > top {
			top = r.Review.PositionInStack
			by = issues.Pusher{ULID: r.Review.AuthorULID, ReviewID: r.Review.ReviewID}
		}
	}
	return by
}

// serverCommits records the commits the git side wrote authored as a
// person (server_commits), which the chart's commit index reads. The git
// side publishes it before the moves that kick the index.
func (c *Callbacks) serverCommits(ctx context.Context, e gitserver.ServerCommits) {
	commits := make([]activity.ServerCommit, len(e.Commits))
	for i, sc := range e.Commits {
		commits[i] = activity.ServerCommit{SHA: sc.SHA, UserULID: sc.UserULID}
	}
	c.d.Activity.RecordServerCommits(ctx, e.Repo.ID, commits)
}

// reviewsChanged fans review.updated and review.stack_changed out to SSE
// subscribers, on topics keyed by the repo's id as the HTTP server's are
// (events.ReviewTopic).
func (c *Callbacks) reviewsChanged(e gitserver.ReviewsChanged) {
	if c.d.Bus == nil || e.Repo.ID == "" {
		return
	}
	repoID := e.Repo.ID
	for _, ps := range e.Patchsets {
		payload, _ := json.Marshal(map[string]any{
			"review_id": ps.ReviewID,
			"patchset":  ps.Num,
			"kind":      ps.Kind,
		})
		c.d.Bus.Publish(
			events.Event{Name: "review.updated", Payload: payload},
			events.ReviewTopic(repoID, ps.ReviewID),
			events.BranchTopic(repoID, e.Branch),
			events.RepoTopic(repoID),
		)
	}
	if e.StackChanged {
		payload, _ := json.Marshal(map[string]any{
			"branch": e.Branch,
		})
		c.d.Bus.Publish(
			events.Event{Name: "review.stack_changed", Payload: payload},
			events.BranchTopic(repoID, e.Branch),
			events.RepoTopic(repoID),
		)
	}
}

// branchesMoved meters an accepted push, then enqueues the moved branches
// and tags for the GitHub mirror and retires stale CI requests.
// Publish calls it only for a push (CausePush).
func (c *Callbacks) branchesMoved(ctx context.Context, e gitserver.BranchesMoved) {
	ns, _, ok := e.Repo.NamespaceName()
	if !ok {
		return
	}
	// A push that moved only lanes is the contributor's, not one of the
	// namespace's sync operations: lane objects count against the contributor.
	if len(e.Moves) > 0 || len(e.Lanes) == 0 {
		c.recordPushSyncOp(ctx, ns)
	} else {
		c.d.NewAccounts.Record(ctx, e.ActorULID, newaccount.KindLanePush, 1)
	}
	c.recordPushActivity(e)
	if c.d.Repos == nil {
		return
	}
	rec, found := c.repo(ctx, e.Repo)
	if !found {
		return
	}
	if c.d.Mirror == nil {
		return
	}
	c.d.Mirror.EnqueueRepo(ctx, *rec, append(mirrorUpdates(e.Moves), tagMirrorUpdates(e.Tags)...))
	// A push that re-tips a review retires its CI request. A tag push
	// carries nothing else, so it re-tips nothing.
	if c.d.Git != nil && len(e.Tags) == 0 {
		cirun.Sweep(ctx, c.d.Git, *rec, c.d.Mirror)
	}
}

// ciRefsMoved queues the CI builds a ref move starts (Deps.CIEvents), for
// a repo with CI integrations.
func (c *Callbacks) ciRefsMoved(ctx context.Context, e gitserver.BranchesMoved) {
	if c.d.CIEvents == nil || c.d.Repos == nil || (e.Cause != gitserver.CausePush && e.Cause != gitserver.CauseLand) {
		return
	}
	if rec, found := c.repo(ctx, e.Repo); found && rec.CIIntegrations > 0 {
		c.d.CIEvents.CIRefsMoved(ctx, *rec, e)
	}
}

// pushPolicyRefsMoved queues push(p) for the refs a push or land moved
// (Deps.PushPolicy).
func (c *Callbacks) pushPolicyRefsMoved(ctx context.Context, e gitserver.BranchesMoved) {
	if c.d.PushPolicy == nil || c.d.Repos == nil || (e.Cause != gitserver.CausePush && e.Cause != gitserver.CauseLand) {
		return
	}
	if rec, found := c.repo(ctx, e.Repo); found {
		c.d.PushPolicy.RefsMoved(ctx, *rec, e)
	}
}

// recordPushSyncOp meters ONE sync operation for one accepted push against
// the namespace's monthly ceiling (#216).
//
// SYNC OPERATION 1 of 2: one push. Metered here and nowhere else, because
// only the git side's post-receive knows whether a push was accepted, and
// it publishes BranchesMoved (Cause push) exactly once per accepted push.
// The smart-HTTP transport cannot tell: a pre-receive decline, a
// non-fast-forward "ng" report-status, and a receive-pack that dies with
// exit 128 all come back as HTTP 200, so metering on the transport's 2xx
// would charge quota for pushes that visibly failed.
//
// ONE per push, not one per patchset: a push that carves thirteen reviews
// is one operation, same as a push that carves none.
//
// Best-effort: a metering failure is logged, never propagated. This runs
// AFTER the push has been accepted.
func (c *Callbacks) recordPushSyncOp(ctx context.Context, ns string) {
	if c.d.Meter == nil {
		return
	}
	if err := c.d.Meter.Add(ctx, ns, syncmeter.KindPush, 1); err != nil {
		log.WarnContext(ctx, "record push sync usage", "ns", ns, "err", err)
	}
}

// recordPushActivity counts an accepted push on the pusher's contribution
// chart. Only the hook publishes pushes, and the server's own writes (land
// and rebase patchsets, pushed by "server") never pass through it; a push
// with no authenticated pusher counts for nobody. Best-effort, like the
// meter, and written after the hook answers (activity.Recorder.Later).
func (c *Callbacks) recordPushActivity(e gitserver.BranchesMoved) {
	if e.ActorULID == "" || e.ActorULID == serverActor {
		return
	}
	if strings.HasPrefix(e.ActorULID, gitserver.IntegrationActorPrefix) {
		// An integration is no person with a contribution chart: its
		// push goes to the audit log instead.
		c.auditIntegrationPush(e)
		return
	}
	c.d.Activity.Later(func(ctx context.Context) {
		c.d.Activity.RecordPush(ctx, e.ActorULID, e.Repo.ID, e.At)
	})
}

// auditIntegrationPush records a push an integration's token made, with
// the refs it moved, attributed to the integration.
func (c *Callbacks) auditIntegrationPush(e gitserver.BranchesMoved) {
	if c.d.Audit == nil {
		return
	}
	var refsMoved []string
	for _, m := range e.Moves {
		refsMoved = append(refsMoved, "refs/heads/"+m.Branch+" "+m.New)
	}
	for _, t := range e.Tags {
		refsMoved = append(refsMoved, "refs/tags/"+t.Name+" "+t.New)
	}
	if err := c.d.Audit.Write(context.Background(), adminstate.AuditRecord{
		ActorULID: e.ActorULID, Action: "integration.push", TargetType: "repo", TargetID: e.Repo.ID,
		Args: map[string]any{"repo": e.Repo.String(), "refs": refsMoved},
	}); err != nil {
		log.Warn("audit an integration push", "repo", e.Repo.String(), "err", err)
	}
}

// kickCommitIndex queues the repo for the commit index when the event
// moved its default branch, whatever the cause: a push, a land, a
// restack, a repair or a land's catch-up pull. The index walks the new
// commits in the background, so the operation never waits for it.
func (c *Callbacks) kickCommitIndex(ctx context.Context, e gitserver.BranchesMoved) {
	if c.d.Commits == nil || len(e.Moves) == 0 {
		return
	}
	rec, ok := c.repo(ctx, e.Repo)
	if !ok {
		return
	}
	base := rec.BaseBranch()
	for _, m := range e.Moves {
		if m.Branch == base {
			c.d.Commits.Kick(activity.CommitTarget{Repo: e.Repo, Branch: base})
			return
		}
	}
}

// serverActor is the pusher the server's own patchsets record.
const serverActor = "server"

// mirrorEnabled reports whether rec mirrors to GitHub (the GitHub half of
// checkpolicy.HasCI).
func mirrorEnabled(rec *registry.Repo) bool {
	return rec.GitHubLink.Configured() && rec.GitHubLink.MirrorEnabled
}

// mirrorUpdates is the GitHub mirror's half of moves. A lane's move is never
// one: lane code reaches GitHub only through a land.
func mirrorUpdates(moves []gitserver.BranchMove) []githubapp.RefUpdate {
	out := make([]githubapp.RefUpdate, 0, len(moves))
	for _, m := range moves {
		if refs.IsLaneKey(m.Branch) {
			continue
		}
		out = append(out, githubapp.RefUpdate{Old: m.Old, New: m.New, Ref: "refs/heads/" + m.Branch, Expect: m.Lease})
	}
	return out
}

// tagMirrorUpdates is the GitHub mirror's half of a push's tags. A create
// expects GitHub to lack the tag, and a delete leases on the tag's last
// confirmed object (the queue's lease base, else the object GitStack had),
// so a tag that differs on GitHub is never overwritten or removed.
func tagMirrorUpdates(tags []gitserver.TagMove) []githubapp.RefUpdate {
	out := make([]githubapp.RefUpdate, 0, len(tags))
	sha := func(s string) string {
		if s == "" {
			return githubapp.ZeroSHA
		}
		return s
	}
	for _, t := range tags {
		out = append(out, githubapp.RefUpdate{Old: sha(t.Old), New: sha(t.New), Ref: "refs/tags/" + t.Name})
	}
	return out
}
