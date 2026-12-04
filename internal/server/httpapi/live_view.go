package httpapi

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/moderation"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// A review as one caller sees it, layered onto the git-derived aggregate
// by LiveReviewAggregate: the repo's moderation (decorateModeration) and a
// contributor's lane (decorateLane). agg is a copy LiveReviewAggregate
// owns, whose slices may be shared with the aggregate cache, so they are
// replaced, never written. Each writes what it decided into key, for the
// response ETag, varying by caller only where what the caller is served
// does.

// viewer is the caller with what the decorations ask of them.
type viewer struct {
	user               *users.User // nil when signed out
	canWrite, canAdmin bool
}

func (s *Server) viewerOf(ctx context.Context, rec *registry.Repo, callerULID string) viewer {
	var v viewer
	if callerULID == "" {
		return v
	}
	if u, ok := s.users.ByULID(ctx, callerULID); ok {
		v.user = s.withOrgMemberships(ctx, u)
		v.canWrite, v.canAdmin = authz.CanWrite(v.user, rec), authz.CanAdmin(v.user, rec)
	}
	return v
}

func (v viewer) is(ulid string) bool { return v.user != nil && ulid != "" && v.user.ULID == ulid }

// decorateModeration applies the repo's moderation to agg for v:
//   - a hidden comment (a maintainer hid it, or its author is blocked) has
//     no body, except for a maintainer and its own author;
//   - a blocked user's LGTMs are not served, and the rest that the landing
//     policy never counts are marked NonMember;
//   - a blocked caller may not comment or LGTM;
//   - without write, threads resolve only on one's own lane, and a
//     signed-in non-member may LGTM someone else's open review;
//   - a maintainer may hide comments, and a repo owner block or unblock
//     the comment authors without write.
func (s *Server) decorateModeration(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, v viewer, key *strings.Builder) error {
	hidden, err := s.blocks.HiddenIn(ctx, rec.Namespace, rec.Name)
	if err != nil {
		return err
	}
	hideComments(agg, hidden, v, key)
	s.markLGTMs(ctx, rec, agg, hidden, key)

	caps := &agg.Capabilities
	caps.CanHideComments = v.canWrite
	if v.user != nil && hidden.Authors[v.user.ULID] {
		caps.Blocked, caps.CanComment, caps.CanLGTM = true, false, false
		key.WriteString("blk;")
	}
	// A denounced account may not comment or LGTM either, so it sees why
	// before it types rather than after.
	if v.user != nil && !v.canWrite && !caps.Blocked {
		if r := s.vouch.Check(ctx, rec, v.user, vouch.SurfaceComments); r != nil && r.Code == vouch.CodeDenounced {
			caps.Denounced, caps.CanComment, caps.CanLGTM = true, false, false
			key.WriteString("vd;")
		}
	}
	caps.CanResolveThreads = v.user != nil && (v.canWrite || ownLane(agg.BranchName, v.user))
	if !caps.CanResolveThreads {
		caps.ResolvableThreadIDs, caps.ReopenableThreadIDs = []string{}, []string{}
	}
	fmt.Fprintf(key, "rt:%t;", caps.CanResolveThreads)
	if v.user != nil && !v.canWrite && !caps.Blocked && !caps.Denounced && authz.CanRead(v.user, rec) &&
		agg.Status == store.StatusOpen && !caps.IsPRSynced {
		active := slices.ContainsFunc(agg.LGTMs, func(l aggregate.LGTM) bool {
			return v.is(l.Reviewer.ULID) && l.Status == "active" && !l.Withdrawn
		})
		own := v.is(agg.Author.ULID) || ownLane(agg.BranchName, v.user)
		caps.CanLGTM, caps.CanWithdrawLGTM = !own && !active, active
		fmt.Fprintf(key, "nl:%t:%t;", caps.CanLGTM, caps.CanWithdrawLGTM)
	}
	if v.canAdmin {
		s.blockLists(ctx, rec, agg, hidden, v, key)
	}
	return nil
}

func hideComments(agg *aggregate.Aggregate, hidden moderation.Hidden, v viewer, key *strings.Builder) {
	if hidden.Empty() {
		return
	}
	var comments []aggregate.Comment
	for i, c := range agg.Comments {
		if !hidden.Comments[c.CommentID] && !hidden.Authors[c.Author.ULID] {
			continue
		}
		if comments == nil {
			comments = append([]aggregate.Comment(nil), agg.Comments...)
		}
		comments[i].Hidden = true
		served := v.canWrite || v.is(c.Author.ULID)
		if !served {
			comments[i].Body, comments[i].BodyHTML = "", ""
		}
		fmt.Fprintf(key, "h%s:%t;", c.CommentID, served)
	}
	if comments != nil {
		agg.Comments = comments
	}
}

func (s *Server) markLGTMs(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, hidden moderation.Hidden, key *strings.Builder) {
	if len(agg.LGTMs) == 0 {
		return
	}
	// The org's members as the aggregate read them, on this request.
	var members []string
	if agg.OrgApprovers != nil {
		members = *agg.OrgApprovers
	} else {
		members = s.orgApprovers(ctx, rec)
	}
	approvers := reviewpolicy.Approvers(rec, members)
	unknownPusher := agg.Approval != nil && agg.Approval.UnknownPusher
	lgtms := make([]aggregate.LGTM, 0, len(agg.LGTMs))
	for _, l := range agg.LGTMs {
		if hidden.Authors[l.Reviewer.ULID] {
			key.WriteString("x" + l.Reviewer.ULID)
			continue
		}
		l.NonMember = unknownPusher || !slices.Contains(approvers, l.Reviewer.ULID)
		if l.NonMember {
			key.WriteString("n" + l.Reviewer.ULID)
		}
		lgtms = append(lgtms, l)
	}
	agg.LGTMs = lgtms
}

func (s *Server) blockLists(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, hidden moderation.Hidden, v viewer, key *strings.Builder) {
	caps := &agg.Capabilities
	seen := map[string]bool{v.user.ULID: true}
	for _, c := range agg.Comments {
		author := c.Author.ULID
		if author == "" || seen[author] {
			continue
		}
		seen[author] = true
		if hidden.Authors[author] {
			caps.BlockedAuthors = append(caps.BlockedAuthors, author)
		} else if u, ok := s.users.ByULID(ctx, author); ok && !authz.CanWrite(s.withOrgMemberships(ctx, u), rec) {
			caps.BlockableAuthors = append(caps.BlockableAuthors, author)
		}
	}
	if len(caps.BlockableAuthors)+len(caps.BlockedAuthors) > 0 {
		fmt.Fprintf(key, "b:%v:%v;", caps.BlockableAuthors, caps.BlockedAuthors)
	}
}

// decorateLane applies what a contributor's lane changes for v: no
// auto-merge, its standing under the repo's CLA (agg.CLA, and no land
// while the land would wait on it), its CI approval (decorateLaneCI), and,
// for a writer whose land starts the lane's checks, LaneStartsCI in place
// of a plain CI run, which a lane never gets. A pull request's review gets
// only its CI approval.
func (s *Server) decorateLane(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, v viewer, key *strings.Builder) error {
	st, err := refs.ParseStackKey(agg.BranchName)
	if err != nil || !st.IsLane() {
		if agg.Origin == "github-pr" {
			return s.decorateLaneCI(ctx, rec, agg, v, key)
		}
		return nil
	}
	caps := &agg.Capabilities
	caps.CanSetAutomerge = false
	if err := s.decorateCLA(ctx, rec, agg, st.Lane, v, key); err != nil {
		return err
	}
	if err := s.decorateLaneCI(ctx, rec, agg, v, key); err != nil {
		return err
	}
	if len(caps.LandTargets) == 0 {
		return nil
	}
	targets := append([]aggregate.LandTarget(nil), caps.LandTargets...)
	for i := range targets {
		targets[i].CanRunCI = false
		if targets[i].ReviewID == agg.ReviewID {
			caps.LaneStartsCI = v.canWrite && agg.Status == store.StatusOpen && !targets[i].CIRequested &&
				targets[i].LandBlockedBy != nil && *targets[i].LandBlockedBy == "checks_missing" && s.ciRunnable(rec)
		}
	}
	caps.LandTargets = targets
	fmt.Fprintf(key, "lc:%t;", caps.LaneStartsCI)
	return nil
}

// decorateCLA is agg's standing under rec's CLA for v, when owner is the
// contributor whose agreement its land needs: a lane's owner, or the
// account linked to a pull request's author (decoratePRCLA).
func (s *Server) decorateCLA(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, owner string, v viewer, key *strings.Builder) error {
	cla, err := s.CLAState(ctx, rec, agg.BaseBranch, owner, agg.ReviewID)
	if err != nil || cla.Path == "" || cla.Blob == "" {
		return err
	}
	open := agg.Status == store.StatusOpen
	handle := s.resolveIdentity(ctx, owner).Handle
	agg.CLA = &aggregate.CLAStatus{Path: cla.Path, URL: cla.URL, Blob: cla.Blob, Agreed: cla.Agreed,
		Owner: handle, CanAgree: !cla.Agreed && v.is(owner) && open}
	fmt.Fprintf(key, "cla:%s:%t:%t;", cla.Blob, agg.CLA.Agreed, agg.CLA.CanAgree)
	if !open {
		return nil
	}
	// The CLA check is the land gate's own verdict (claVerdict) on the
	// commits a land would carry.
	emails, err := s.laneAuthorEmails(ctx, rec, agg)
	if err != nil {
		return err
	}
	who, err := s.claEmails(ctx, rec, owner)
	if err != nil {
		return err
	}
	verdict := claVerdict(claFacts{Path: cla.Path, Blob: cla.Blob, OwnerHandle: handle, TargetID: agg.ReviewID,
		Emails: emails, Owns: who.owns, Writer: who.writer, OwnerAgreed: cla.Agreed})
	agg.CLA.State = aggregate.CheckPassing
	if verdict != nil {
		agg.CLA.State, agg.CLA.Detail, agg.CLA.Waiting = aggregate.CheckFailing, verdict.Msg, true
		if verdict.Code == "cla_author_mismatch" {
			stranger, _ := verdict.Details["author_email"].(string)
			agg.CLA.UnknownAuthor = cmp.Or(stranger, aggregate.NoAuthorEmail)
			// The owner's emails are theirs alone to see
			// (claEmails.shownTo): a maintainer gets the verdict without
			// the addresses.
			if v.is(owner) {
				agg.CLA.AcceptedEmails = who.ownerEmails
			}
		}
		if caps := &agg.Capabilities; caps.CanLand {
			caps.CanLand, caps.LandBlockedBy = false, strPtr(verdict.Code)
		}
	}
	fmt.Fprintf(key, "clc:%s:%s:%v;", agg.CLA.State, agg.CLA.Detail, agg.CLA.AcceptedEmails)
	return nil
}
