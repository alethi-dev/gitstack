package aggregate

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/manifest"
	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/render/markdown"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/projection"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

var (
	ErrInvalidFilter       = errors.New("filter must be human|agent|all")
	ErrInvalidViewPatchset = errors.New("view_patchset must be a positive integer")
	ErrUnknownReview       = errors.New("unknown review")
	ErrUnknownPatchset     = errors.New("unknown patchset")
)

// GetReview returns the aggregate snapshot for ns/name/reviewID. Empty
// filter defaults to "all". Empty viewPatchsetQ means "latest". callerULID
// drives capability computation; pass "" for the unauthenticated view.
//
// The git half (the review record, its projection, manifest, siblings,
// comment placement and landing policy files) is one
// gitserver.ReviewReads.Snapshot; users, markdown and capabilities are
// computed here. Built aggregates are cached per request shape and served
// again while the snapshot's ETag still matches.
//
// Returns (aggregate, etag, nil) on success.
func GetReview(
	ctx context.Context,
	deps Deps,
	ns, name, reviewID string,
	viewPatchsetQ, filter, callerULID string,
) (*Aggregate, string, error) {
	reviews := deps.reviewReads()
	// The registry record names the repo to the git side (by its stable
	// id) and carries its policy branch and access. With no record the
	// git side answers ErrRepoNotFound.
	var rec *registry.Repo
	if deps.Repos != nil {
		if r, ok := deps.Repos.Get(ctx, ns, name); ok && r != nil {
			rec = r
		}
	}
	repo := gitserver.RepoIDFor("", ns, name)
	if rec != nil {
		repo = rec.RepoID()
	}
	deps.repo = rec
	if filter == "" {
		filter = "all"
	}
	viewPS, psErr := parseViewPatchset(viewPatchsetQ)
	if psErr != nil || (filter != "all" && filter != "human" && filter != "agent") {
		// A review that does not exist outranks a bad query.
		if _, err := reviews.Review(ctx, repo, reviewID); err != nil {
			if errors.Is(err, gitserver.ErrReviewNotFound) || errors.Is(err, gitserver.ErrRepoNotFound) {
				return nil, "", snapshotErr(err)
			}
			return nil, "", fmt.Errorf("load_review: %w", err)
		}
		if psErr != nil {
			return nil, "", psErr
		}
		return nil, "", ErrInvalidFilter
	}
	policyBranch, access := "", ""
	if rec != nil {
		policyBranch = rec.BaseBranch()
		// The members' accounts are kept for the read of the review's
		// people below.
		var us users.Store
		if deps.Users != nil {
			us = keepingUsers{Store: deps.Users, d: &deps}
		}
		orgApprovers, err := reviewpolicy.OrgApprovers(ctx, rec, deps.OrgMembersOf, us)
		if err != nil {
			log.WarnContext(ctx, "review: org members", "repo", rec.QualifiedName(), "err", err)
		}
		deps.orgApprovers, deps.orgApproversErr = &orgApprovers, err
		access = accessKey(ctx, deps, rec, callerULID)
	}

	// The caller decides the capabilities the body carries, so two
	// viewers of one review never share a validator: a client that held
	// one account's copy would otherwise 304 onto it as another.
	caller := LookupCaller(ctx, deps, callerULID)
	if caller.ULID != "" && deps.CallerAgent != nil {
		caller.Agent = deps.CallerAgent(ctx)
	}
	// access is in the key: a grant, org role or org membership change
	// moves no git state, so the snapshot ETag alone would keep serving the
	// old capabilities and approval verdicts. The caller's admin flag and
	// GitHub link move no git state either, so they are in the key too.
	cacheKey := reviewAggregateCacheKey(repo.ID+"\x00"+repo.String(), reviewID, viewPatchsetQ, filter, callerULID) + "\x00" + access + "\x00" + callerKey(caller)
	cached, hit := getCachedReviewAggregate(cacheKey)
	req := gitserver.SnapshotRequest{
		Repo: repo, ReviewID: reviewID, Patchset: viewPS,
		BaseBranch: policyBranch, Filter: filter,
	}
	if hit {
		req.IfNoneMatch = cached.gitETag
	}
	snap, err := reviews.Snapshot(ctx, req)
	if hit && errors.Is(err, gitserver.ErrNotModified) {
		if checksCurrent(ctx, deps, rec, cached) {
			return cached.agg, cached.etag, nil
		}
		// The git state holds, but a check result the scripts read moved:
		// build it again.
		req.IfNoneMatch = ""
		snap, err = reviews.Snapshot(ctx, req)
	}
	if err != nil {
		return nil, "", snapshotErr(err)
	}
	rev := &snap.Record.Review

	proj := snap.Projection
	branchManifest := snap.Manifest
	siblings := make([]*store.Review, len(snap.Siblings))
	for i := range snap.Siblings {
		siblings[i] = &snap.Siblings[i].Review
	}
	stackLGTMs := map[string]map[string]projection.LGTM{reviewID: proj.LGTMs}
	// StackThreads is restricted to manifest-listed siblings so its inputs
	// coincide with what the snapshot ETag hashes (stack user refs + sibling
	// meta tips are gathered from the manifest) — an off-manifest sibling
	// could otherwise change without moving the ETag, serving a stale rail.
	inManifest := map[string]bool{}
	if branchManifest != nil {
		for _, r := range branchManifest.Reviews {
			inManifest[r.ReviewID] = true
		}
	}
	// Every user the aggregate names, read in one query: the caller, the
	// review's author, lander, reviewers and pushers, and the authors of
	// its comments, LGTMs and re-review requests and of the stack's
	// threads.
	deps = deps.WithUsers(ctx, snapshotUsers(callerULID, rev, proj, siblings, snap.SiblingProjections, inManifest))
	var stackThreads []StackThread
	for _, sib := range siblings {
		if sib == nil || sib.ReviewID == reviewID {
			continue
		}
		sibProj := snap.SiblingProjections[sib.ReviewID]
		stackLGTMs[sib.ReviewID] = sibProj.LGTMs
		if inManifest[sib.ReviewID] {
			stackThreads = append(stackThreads, siblingStackThreads(ctx, deps, sib, sibProj, filter)...)
		}
	}
	// The PR author's accounts live outside git, so they are in the ETag:
	// linking a GitHub account changes which LGTMs count.
	deps.prAuthors = readPRAuthors(ctx, deps.Users, func(ctx context.Context, id string) (*store.Review, error) {
		r, err := reviews.Review(ctx, repo, id)
		if err != nil {
			return nil, err
		}
		return &r.Review, nil
	}, rev, siblings)
	etagAccess := access + "|" + callerKey(caller)
	if k := prAuthorsKey(deps.prAuthors); k != "" {
		etagAccess += "|" + k
	}
	etag := reviewETag(snap.ETag, shownPatchset(rev, viewPS), filter, etagAccess)
	sortStackThreads(stackThreads, branchManifest)
	comments := proj.Comments
	effective := projection.ApplyAutoUnresolve(comments, proj.Resolution)

	apiComments := make([]Comment, 0, len(comments))
	for _, c := range comments {
		if !matchesFilter(c.ClientKind, filter) {
			continue
		}
		threadID := c.ParentID
		if threadID == "" {
			threadID = c.ID
		}
		row := Comment{
			CommentID:  c.ID,
			ReviewID:   reviewID,
			Author:     resolveIdentity(ctx, deps, c.Author),
			Body:       c.Body,
			BodyHTML:   renderBody(ctx, c.ID, c.Body),
			Anchor:     c.Anchor,
			CreatedAt:  c.CreatedAt,
			Edited:     c.Edited,
			ParentID:   c.ParentID,
			ClientKind: c.ClientKind,
			ToolName:   c.ToolName,
		}
		if dp, ok := snap.Display[c.ID]; ok {
			row.Display = &dp
		}
		if t, ok := effective[threadID]; ok {
			row.Thread = Thread{Resolved: t.Resolved}
		}
		apiComments = append(apiComments, row)
	}

	lgtms := make([]LGTM, 0, len(proj.LGTMs))
	for _, l := range proj.LGTMs {
		lgtms = append(lgtms, LGTM{
			Reviewer:          resolveIdentity(ctx, deps, l.Reviewer),
			Status:            l.Status,
			Withdrawn:         l.Withdrawn,
			GrantedAtPatchset: l.GrantedAtPatchset,
			LatestCreatedAt:   l.LatestCreatedAt,
			OpID:              l.OpID,
			ClientKind:        l.ClientKind,
		})
	}

	reReviews := make([]ReReview, 0, len(proj.ReReviewRequests))
	for _, rr := range proj.ReReviewRequests {
		reReviews = append(reReviews, ReReview{
			Addressee: resolveIdentity(ctx, deps, rr.Addressee),
			Author:    resolveIdentity(ctx, deps, rr.Author),
			Message:   rr.Message,
			CreatedAt: rr.CreatedAt,
			OpID:      rr.OpID,
		})
	}

	stackSize := 0
	if branchManifest != nil {
		stackSize = len(branchManifest.Reviews)
	}

	// The landing policy and the owner-controlled-file checks came with
	// the snapshot; the capabilities and the approval verdicts below share
	// them.
	deps.touches = snap.TouchesConfig
	deps.policyChanges = snap.PolicyChanges
	deps.scripts = map[string]reviewpolicy.ScriptFns{}
	checksRead := false
	deps.checksRead = &checksRead
	deps.checkResults = map[string]map[string]policyscript.CheckResult{}
	deps.landedBase = snap.LandedBase
	rec, hasRepo := effectiveReviewRepoRecord(deps, rev)
	// The checks version is read before any script reads a check result,
	// so a result recorded while the aggregate is built moves the version
	// past the one cached with it and the next request builds again. Read
	// after the build, the version could already count a result the
	// aggregate did not see, and the stale copy would pass as current.
	var checksVersion string
	var checksVersionErr error
	checksVersioned := false
	if hasRepo {
		f := landingPolicyFromSnapshot(snap, rec)
		deps.landingPolicy = &f
		open := stackOpenReviews(rev, siblings)
		if deps.ChecksVersion != nil && (f.HasScript() || advisoryShown(rec, rev)) {
			checksVersion, checksVersionErr = deps.ChecksVersion(ctx, rec, openReviewIDs(open))
			checksVersioned = true
		}
		primeStackScripts(ctx, deps, f, open)
	}
	caps := computeCapabilities(ctx, deps, rev, comments, effective, proj.LGTMs,
		branchManifest, siblings, caller, stackLGTMs)
	var approval *Approval
	var stackApproved map[string]bool
	var stackLGTMCounts map[string]int
	var policyWarnings []reviewpolicy.Need
	var scriptChecks map[string][]string
	var scriptSpecs map[string][]checkpolicy.Spec
	var pending map[string][]string
	var openIDs []string
	if hasRepo {
		stackApproved = map[string]bool{}
		stackLGTMCounts = map[string]int{}
		open := stackOpenReviews(rev, siblings)
		var err error
		scriptChecks, scriptSpecs, pending, err = stackScriptChecks(ctx, deps, *deps.landingPolicy, open)
		if err != nil {
			return nil, "", err
		}
		if advisoryShown(rec, rev) && stackReady(rev, siblings, branchManifest, snap.ReadyThrough)[rev.ReviewID] {
			// A ready review that changes policy.star shows its own
			// script's extra checks, which never gate (decision 17).
			if adv := scriptFuncsOf(ctx, deps, *deps.landingPolicy, rev).Advisory(rev); len(adv) > 0 {
				if scriptSpecs == nil {
					// No script on the base: the review adds the first.
					scriptSpecs = map[string][]checkpolicy.Spec{}
				}
				scriptSpecs[rev.ReviewID] = append(slices.Clone(scriptSpecs[rev.ReviewID]), adv...)
			}
		}
		openIDs = openReviewIDs(open)
		for _, r := range open {
			if r.Status != store.StatusOpen {
				continue
			}
			st := reviewApproval(ctx, deps, rec, *deps.landingPolicy, r, stackLGTMs[r.ReviewID])
			stackApproved[r.ReviewID] = st.Approved()
			stackLGTMCounts[r.ReviewID] = st.LGTMs
			if r.ReviewID == rev.ReviewID {
				waiting := st.Waiting
				if waiting == nil {
					waiting = []string{}
				}
				approval = &Approval{Approved: st.Approved(), LGTMs: st.LGTMs, LGTMsNeeded: st.Needed,
					WaitingOn: waiting, OwnerLGTMNeeded: st.OwnerLGTMNeeded, Summary: st.Summary(),
					Unmeetable: st.Unmeetable, UnknownPusher: st.UnknownPusher,
					SelfApproved:  reviewpolicy.SelfApprovedHandles(st, deps.resolveUser(ctx)),
					PolicyBlocked: st.Code == reviewpolicy.CodePolicyBlocked, Needs: st.Needs(), Pending: pending[r.ReviewID]}
				policyWarnings = st.WarnNeeds
			}
		}
	}

	var policyGroups []policyscript.Group
	var policyReviewers bool
	var stateMembers []registry.OrgMember
	if hasRepo {
		stateMembers, _ = deps.orgMembers(ctx, rec)
		if fn := scriptFuncsOf(ctx, deps, *deps.landingPolicy, rev).Script; fn != nil && deps.landingPolicy.HasScript() && rev.Status == store.StatusOpen {
			if res, err := fn(); err == nil {
				policyGroups, policyReviewers = res.Groups, reviewpolicy.ReturnsReviewers(res)
			}
		}
	}
	reviewerStateList := reviewerStates(ctx, deps, rec, stateMembers, rev, proj.LGTMs, comments, effective, policyGroups)

	resp := &Aggregate{
		ReviewID:         rev.ReviewID,
		Repo:             rev.Repo,
		BranchName:       rev.BranchName,
		BaseBranch:       rev.BaseBranch,
		PositionInStack:  rev.PositionInStack,
		StackSize:        stackSize,
		Title:            rev.Title,
		Status:           rev.Status,
		CreatedAt:        rev.CreatedAt,
		UpdatedAt:        rev.UpdatedAt(),
		ActivityAt:       rev.ActivityAt(proj.LastOpAt),
		DefaultMergeKind: store.LandKind(rev.DefaultMergeKind),
		LandedAt:         rev.LandedAt,
		LandedMergeKind:  rev.LandedMergeKind,
		LandedCommitSHA:  rev.LandedCommitSHA,
		LandedBaseSHA:    landedBase(rev, snap.LandedBase),
		LandedBy:         ResolveLander(ctx, deps, rev.LandedByULID),
		LandID:           rev.LandID,
		AbandonedAt:      rev.AbandonedAt,
		AbandonedReason:  rev.AbandonedReason,
		Origin:           rev.Origin,
		OriginRef:        rev.OriginRef,
		OriginAuthor:     rev.OriginAuthor,
		OriginAuthorID:   rev.OriginAuthorID,
		Author:           resolveIdentity(ctx, deps, rev.AuthorULID),
		Reviewers:        ResolveReviewers(ctx, deps, rev.ReviewerULIDs),
		ReviewerStates:   reviewerStateList,
		PolicyReviewers:  policyReviewers,
		Patchsets:        toAPIPatchsets(ctx, deps, rev.Patchsets),
		Comments:         apiComments,
		LGTMs:            lgtms,
		ReReviewRequests: reReviews,
		Manifest:         branchManifest,
		Capabilities:     caps,
		StackThreads:     stackThreads,
		Approval:         approval,
		StackApproved:    stackApproved,
		StackLGTMs:       stackLGTMCounts,
		OrgApprovers:     deps.orgApprovers,
		PolicyWarnings:   policyWarnings,
		ScriptChecks:     scriptChecks,
		ScriptSpecs:      scriptSpecs,
		ReadyThrough:     snap.ReadyThrough,
	}
	if rev.Status == store.StatusOpen {
		resp.StackReady = stackReady(rev, siblings, branchManifest, snap.ReadyThrough)
		resp.Ready = resp.StackReady[rev.ReviewID]
		resp.Findings = listFindings(deps.checkResults[rev.ReviewID], approval)
	}
	if resp.Reviewers == nil {
		resp.Reviewers = []Identity{}
	}
	if st := snap.Stat; st != nil {
		added, removed, files := st.Added, st.Removed, st.Files
		resp.Additions, resp.Deletions, resp.ChangedFiles = &added, &removed, &files
	}
	// A stack with a PR author is not cached: the PR author's accounts live
	// outside git, so no snapshot ETag covers them.
	checksKey := ""
	if checksRead {
		// The scripts read check results, which no git state covers: the
		// cached copy holds only while they do, and the ETag moves with
		// them. A script read them with no version taken before it did,
		// or the version could not be read: served, but not kept.
		switch {
		case deps.ChecksVersion == nil:
			checksKey = "unversioned"
		case !checksVersioned || checksVersionErr != nil:
			if checksVersionErr != nil {
				log.WarnContext(ctx, "review aggregate: read the checks version", "review", reviewID, "err", checksVersionErr)
			}
			return resp, reviewETag(snap.ETag, shownPatchset(rev, viewPS), filter, etagAccess+"|uncached"), nil
		default:
			checksKey = "checks:" + checksVersion
		}
		etag = reviewETag(snap.ETag, shownPatchset(rev, viewPS), filter, etagAccess+"|"+checksKey)
	}
	// A build its request's cancellation cut short is served but not kept:
	// a read that failed for that reason can fail closed (a killed git diff
	// reads as a change to an owner-controlled file) or open (a policy
	// script that could not run shows no checks), and the cache would serve
	// that to every later view until the snapshot ETag moves. htmx cancels
	// a review page's refresh whenever a newer one starts.
	if len(deps.prAuthors) == 0 && ctx.Err() == nil {
		putCachedReviewAggregate(cacheKey, resp, snap.ETag, etag, checksKey, openIDs)
	}
	return resp, etag, nil
}

// checksCurrent reports whether cached, which the git state still
// matches, may be served: its scripts read no check result, or the check
// results they read are as they were (Deps.ChecksVersion).
func checksCurrent(ctx context.Context, deps Deps, rec *registry.Repo, cached reviewAggregateCacheEntry) bool {
	if cached.checksKey == "" || deps.ChecksVersion == nil {
		return true
	}
	v, err := deps.ChecksVersion(ctx, rec, cached.checkReviews)
	return err == nil && "checks:"+v == cached.checksKey
}

// snapshotUsers is the ULIDs an aggregate of rev resolves to identities,
// each once.
func snapshotUsers(callerULID string, rev *store.Review, proj projection.ReviewProjection,
	siblings []*store.Review, sibProjs map[string]projection.ReviewProjection, inManifest map[string]bool,
) []string {
	seen := map[string]bool{}
	var out []string
	add := func(ulids ...string) {
		for _, u := range ulids {
			if u != "" && !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	add(callerULID, rev.AuthorULID, rev.LandedByULID)
	add(rev.ReviewerULIDs...)
	for _, p := range rev.Patchsets {
		add(p.PushedByULID)
	}
	for _, c := range proj.Comments {
		add(c.Author)
	}
	for _, l := range proj.LGTMs {
		add(l.Reviewer)
	}
	for _, rr := range proj.ReReviewRequests {
		add(rr.Addressee, rr.Author)
	}
	for _, sib := range siblings {
		if sib == nil || sib.ReviewID == rev.ReviewID || !inManifest[sib.ReviewID] {
			continue
		}
		for _, c := range sibProjs[sib.ReviewID].Comments {
			if c.ParentID == "" {
				add(c.Author)
			}
		}
	}
	return out
}

// snapshotErr maps a git-side read error onto GetReview's sentinels.
func snapshotErr(err error) error {
	switch {
	case errors.Is(err, gitserver.ErrReviewNotFound):
		return ErrUnknownReview
	case errors.Is(err, gitserver.ErrPatchsetNotFound):
		return ErrUnknownPatchset
	case errors.Is(err, gitserver.ErrRepoNotFound):
		return fmt.Errorf("repo path: %w", err)
	}
	return err
}

// landingPolicyFromSnapshot is the landing policy on rec's base branch, from
// the files the snapshot read. When they could not be read (a git failure,
// not a bad file, which FileFromConfig reports in File.Invalid) it is
// reviewpolicy.UnavailableFile, so the page shows the land blocked
// (policy_unavailable) instead of guessing the default rules.
func landingPolicyFromSnapshot(snap gitserver.ReviewSnapshot, rec *registry.Repo) reviewpolicy.File {
	if snap.ConfigErr != nil {
		log.Warn("review capabilities: landing policy unreadable", "repo", rec.QualifiedName(), "err", snap.ConfigErr)
		return reviewpolicy.UnavailableFile(snap.ConfigErr)
	}
	return reviewpolicy.FileFromConfig(snap.Config, rec)
}

// siblingStackThreads converts a sibling review's projection into slim
// thread-root rows for the stack-wide comment rail. Replies are folded
// into their root; the human/agent filter applies to thread roots (a
// thread whose root is filtered out drops entirely, matching the rail's
// root-only links on the current review).
func siblingStackThreads(ctx context.Context, deps Deps, sib *store.Review, proj projection.ReviewProjection, filter string) []StackThread {
	effective := projection.ApplyAutoUnresolve(proj.Comments, proj.Resolution)
	var rows []StackThread
	for _, c := range proj.Comments {
		if c.ParentID != "" || !matchesFilter(c.ClientKind, filter) {
			continue
		}
		row := StackThread{
			CommentID:   c.ID,
			ReviewID:    sib.ReviewID,
			ReviewTitle: sib.Title,
			Author:      resolveIdentity(ctx, deps, c.Author),
			Anchor:      c.Anchor,
			CreatedAt:   c.CreatedAt,
		}
		if t, ok := effective[c.ID]; ok {
			row.Resolved = t.Resolved
		}
		rows = append(rows, row)
	}
	return rows
}

// sortStackThreads orders rows by stack position (manifest order), then
// creation time, so the rail reads in the same order as the stack nav.
// Rows are collected from manifest-listed siblings only, so the position
// lookup always hits; the miss branches are defensive.
func sortStackThreads(rows []StackThread, m *manifest.Manifest) {
	pos := map[string]int{}
	if m != nil {
		for i, r := range m.Reviews {
			pos[r.ReviewID] = i
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		pi, iok := pos[rows[i].ReviewID]
		pj, jok := pos[rows[j].ReviewID]
		if iok != jok {
			return iok
		}
		if pi != pj {
			return pi < pj
		}
		if rows[i].ReviewID != rows[j].ReviewID {
			return rows[i].ReviewID < rows[j].ReviewID
		}
		if rows[i].CreatedAt != rows[j].CreatedAt {
			return rows[i].CreatedAt < rows[j].CreatedAt
		}
		return rows[i].CommentID < rows[j].CommentID
	})
}

// renderBody calls markdown.Render and swallows any error: we never block a
// GET on a render failure. On error the wire value is "" and the widget
// falls back to escape-printing Body, and we log a warning so a persistent
// goldmark/bluemonday failure on a particular body is visible to ops.
func renderBody(ctx context.Context, commentID, body string) string {
	out, err := markdown.Render(commentID, body)
	if err != nil {
		log.WarnContext(ctx, "markdown render failed",
			"comment_id", commentID, "err", err)
		return ""
	}
	return out
}

// accessKey is what decides the caller's access to rec and whose LGTMs
// count outside git: whether the repo is archived, the repo's owner and
// grants, the caller's role in the owning org, and the org members whose
// LGTM counts.
func accessKey(ctx context.Context, deps Deps, rec *registry.Repo, callerULID string) string {
	role := ""
	if deps.OrgMembershipsFor != nil && callerULID != "" {
		role = deps.OrgMembershipsFor(ctx, callerULID)[rec.Namespace]
	}
	return "archived:" + rec.ArchivedAt + "|" + rec.OwnerULID + "|" + strings.Join(rec.OwnerCollabs, ",") + "|" +
		strings.Join(rec.WriteCollabs, ",") + "|" + strings.Join(rec.ReadCollabs, ",") + "|" + role + "|" +
		orgMembersKey(ctx, deps, rec)
}

// orgMembersKey is the org members for the access key, "unread" when their
// list could not be read: the capabilities then grant no only-owner
// waiver, and must not be served again once it can be.
func orgMembersKey(ctx context.Context, deps Deps, rec *registry.Repo) string {
	members, err := deps.orgMembers(ctx, rec)
	if err != nil {
		return "unread"
	}
	return reviewpolicy.OrgMembersKey(members)
}

// callerKey is what of the caller the body's capabilities read: who they
// are ("anonymous" when signed out), whether they are a site admin, and
// the GitHub account that can make them a PR's author.
func callerKey(c CallerUser) string {
	if c.ULID == "" {
		return "caller:anonymous"
	}
	return "caller:" + c.ULID + "|admin:" + strconv.FormatBool(c.IsAdmin) +
		"|gh:" + strconv.FormatInt(c.GitHubID, 10) + "," + c.GitHubLogin + "|agent:" + strconv.FormatBool(c.Agent)
}

// shownPatchset is the patchset an aggregate's comment placement is
// computed against: viewPS, or the latest for 0, so a request for the
// latest and one naming its number share an ETag.
func shownPatchset(rev *store.Review, viewPS int) int {
	if viewPS == 0 && len(rev.Patchsets) > 0 {
		return rev.Patchsets[len(rev.Patchsets)-1].Num
	}
	return viewPS
}

// parseViewPatchset parses the view_patchset query: 0 for "" (the latest).
func parseViewPatchset(q string) (int, error) {
	if q == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(q)
	if err != nil || n <= 0 {
		return 0, ErrInvalidViewPatchset
	}
	return n, nil
}

func matchesFilter(clientKind, filter string) bool {
	return projection.MatchesFilter(clientKind, filter)
}

func parsePredecessor(s string) *Predecessor {
	if s == "" {
		return nil
	}
	slash := strings.IndexByte(s, '/')
	if slash <= 1 {
		return nil
	}
	reviewID := s[:slash]
	num, err := strconv.Atoi(s[slash+1:])
	if err != nil {
		return nil
	}
	return &Predecessor{ReviewID: reviewID, PatchsetNum: num}
}

func toAPIPatchsets(ctx context.Context, deps Deps, rows []store.Patchset) []Patchset {
	out := make([]Patchset, len(rows))
	for i, p := range rows {
		out[i] = Patchset{
			Num:           p.Num,
			Kind:          p.Kind,
			TipSHA:        p.TipSHA,
			TipTreeSHA:    p.TipTreeSHA,
			BaseSHA:       p.BaseSHA,
			BaseTreeSHA:   p.BaseTreeSHA,
			CommitSHAs:    p.CommitSHAs,
			OldTipSHA:     p.OldTipSHA,
			Predecessor:   parsePredecessor(p.Predecessor),
			BranchPushID:  p.BranchPushID,
			CreatedAt:     p.CreatedAt,
			PushedBy:      resolveIdentity(ctx, deps, p.PushedByULID),
			PushedByAgent: p.PushedByAgent,
			RewriteID:     p.RewriteID,
		}
	}
	return out
}

// readPRAuthors reads, by review id, the accounts linked to the GitHub
// author of rev and of each sibling mirrored from a pull request, and the
// authors of the reviews an abandon absorbed into each (load reads those;
// reviewpolicy.PRAuthors): the authors the capabilities and approval
// verdicts leave out. It reads only for a review with a PR author or an
// absorb; a failed read is logged and leaves them out.
func readPRAuthors(ctx context.Context, us users.Store, load func(ctx context.Context, reviewID string) (*store.Review, error),
	rev *store.Review, siblings []*store.Review,
) map[string][]string {
	out := map[string][]string{}
	p := reviewpolicy.NewPRAuthors(us).WithReviews(load)
	for _, r := range append([]*store.Review{rev}, siblings...) {
		if r != nil && (r.OriginAuthor != "" || len(reviewpolicy.AbsorbedReviewIDs(r)) > 0) {
			out[r.ReviewID] = p.Of(ctx, r)
		}
	}
	return out
}

// prAuthorsKey is deps.prAuthors as an ETag part: each review id, sorted,
// as RID=ULID,ULID, joined with ";". It is "" for a native stack that
// absorbed no abandoned review.
func prAuthorsKey(m map[string][]string) string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id + "=" + strings.Join(m[id], ",")
	}
	return strings.Join(parts, ";")
}
