package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// A review imported from a GitHub pull request is a contributor's work
// like a lane is, so a repo whose policy.toml names a CLA holds it to the
// same gate (claGate). Its contributor is the GitStack account linked to
// the pull request's author, found by GitHub user id, which a rename
// keeps. A review keeps that author after an eject, so an ejected pull
// request is gated too. A writer's own pull request needs no agreement,
// as a writer's own branch needs none.

// prContributor is the author of a review imported from a pull request.
type prContributor struct {
	// ULID is their GitStack account; "" when no account is linked to
	// their GitHub account.
	ULID string
	// Login is their GitHub login, as the pull request recorded it.
	Login string
}

// prContributorOf is rev's pull request author, and whether the CLA
// gate holds rev to their agreement: false for a review not imported from
// a pull request and for one a writer of rec wrote.
func (s *Server) prContributorOf(ctx context.Context, rec *registry.Repo, rev *store.Review) (prContributor, bool, error) {
	if rev == nil || (rev.OriginAuthorID == 0 && rev.OriginAuthor == "") {
		return prContributor{}, false, nil
	}
	c := prContributor{Login: rev.OriginAuthor}
	if rev.OriginAuthorID != 0 {
		u, ok, err := s.users.ByGitHubID(ctx, rev.OriginAuthorID)
		if err != nil {
			return c, false, err
		}
		if ok {
			c.ULID = u.ULID
		}
	}
	if c.ULID != "" && slices.Contains(reviewpolicy.Approvers(rec, s.orgApprovers(ctx, rec)), c.ULID) {
		return c, false, nil
	}
	return c, true, nil
}

// prAuthorKey groups a land's reviews by their pull request's author: the
// GitHub user id, or the login for a review recorded without one; "" for
// a review not imported from a pull request.
func prAuthorKey(rev store.Review) string {
	switch {
	case rev.OriginAuthorID != 0:
		return strconv.FormatInt(rev.OriginAuthorID, 10)
	case rev.OriginAuthor != "":
		return "login:" + strings.ToLower(rev.OriginAuthor)
	}
	return ""
}

// claPRLandErr is the CLA gate on a land of an owner branch: each pull
// request author whose reviews it carries must have agreed, and those
// reviews' commits must be authored as them or a writer, as on a lane.
// Reviews not imported from a pull request were pushed by a writer and
// need nothing.
func (s *Server) claPRLandErr(ctx context.Context, rec *registry.Repo, file reviewpolicy.File, plan gitserver.LandPlan) *landing.LandErr {
	var keys []string
	groups := map[string][]gitserver.LandingReview{}
	for _, lr := range plan.Reviews {
		k := prAuthorKey(lr.Review)
		if k == "" {
			continue
		}
		if _, ok := groups[k]; !ok {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], lr)
	}
	for _, k := range keys {
		reviews := groups[k]
		c, needed, err := s.prContributorOf(ctx, rec, &reviews[0].Review)
		if err != nil {
			return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading the pull request author's account failed: " + err.Error(),
				Details: map[string]any{"review_id": plan.TargetReviewID}}
		}
		if !needed {
			continue
		}
		if c.ULID == "" {
			return claNeedsAccount(file.CLA, c.Login, plan.TargetReviewID, s.reviewPageURL(rec, reviews[0].Review.ReviewID))
		}
		who, err := s.claEmails(ctx, rec, c.ULID)
		if err != nil {
			return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading account emails failed",
				Details: map[string]any{"review_id": plan.TargetReviewID}}
		}
		if lerr := (claGate{
			Path: file.CLA, Blob: plan.CLABlob, BlobErr: plan.CLABlobErr,
			Owner: c.ULID, OwnerHandle: s.resolveIdentity(ctx, c.ULID).Handle, TargetID: plan.TargetReviewID, Reviews: reviews,
			Owns: who.owns, Writer: who.writer, OwnerEmails: who.shownTo(plan.LanderULID, c.ULID),
			Agreed: func(user, blob string) (bool, error) {
				return s.cla.Agreed(ctx, rec.Namespace, rec.Name, user, blob)
			},
		}).check(); lerr != nil {
			return lerr
		}
	}
	return nil
}

// prMergeCLAErr is the CLA gate on merging the pull request review
// reviewID mirrors into base: a pull request lands by a merge on GitHub, not a
// native land, so the gate runs here on the commits from its base to its
// latest patchset. nil when the merge may go on. merger is who merges;
// the refusal names the author's emails only to the author.
func (s *Server) prMergeCLAErr(ctx context.Context, rec *registry.Repo, base, reviewID, merger string) *landing.LandErr {
	state := func(msg string, err error) *landing.LandErr {
		return &landing.LandErr{Status: 500, Code: "cla_state", Msg: msg + ": " + err.Error(), Details: map[string]any{"review_id": reviewID}}
	}
	if file, err := s.CLAState(ctx, rec, base, "", reviewID); err != nil {
		return state("reading the CLA failed", err)
	} else if file.Path == "" {
		return nil
	}
	loaded, err := s.reviews.Review(ctx, repoID(rec), reviewID)
	if err != nil {
		return state("reading the review failed", err)
	}
	rev := &loaded.Review
	c, needed, err := s.prContributorOf(ctx, rec, rev)
	if err != nil {
		return state("reading the pull request author's account failed", err)
	}
	if !needed || len(rev.Patchsets) == 0 {
		return nil
	}
	cla, err := s.CLAState(ctx, rec, rev.BaseBranch, c.ULID, reviewID)
	if err != nil {
		return state("reading the CLA failed", err)
	}
	if cla.Path == "" {
		return nil
	}
	if c.ULID == "" {
		return claNeedsAccount(cla.Path, c.Login, reviewID, s.reviewPageURL(rec, reviewID))
	}
	emails, err := s.commitAuthorEmails(ctx, rec, rev.BaseBranch, rev.Patchsets[len(rev.Patchsets)-1].TipSHA)
	if err != nil {
		return state("reading the commit authors failed", err)
	}
	who, err := s.claEmails(ctx, rec, c.ULID)
	if err != nil {
		return state("reading account emails failed", err)
	}
	return claVerdict(claFacts{Path: cla.Path, Blob: cla.Blob, OwnerHandle: s.resolveIdentity(ctx, c.ULID).Handle, TargetID: reviewID,
		Emails: emails, Owns: who.owns, Writer: who.writer, OwnerEmails: who.shownTo(merger, c.ULID), OwnerAgreed: cla.Agreed})
}

// claNeedsAccount refuses a land whose pull request author has no
// GitStack account to agree to the CLA with.
func claNeedsAccount(path, login, targetID, reviewURL string) *landing.LandErr {
	who := "this pull request's author"
	if login != "" {
		who = "@" + login + " on GitHub"
	}
	return &landing.LandErr{Status: 409, Code: "cla_needs_account",
		Msg: who + " hasn't agreed to " + path + "; they sign in to GitStack with GitHub and agree on the review page",
		Details: map[string]any{"review_id": targetID, "cla": path, "github_login": login, "review_url": reviewURL,
			"required_action": "the pull request's author signs in to GitStack with GitHub and agrees to " + path + " on the review page"}}
}

// reviewPageURL is the absolute URL of review id's page in rec.
func (s *Server) reviewPageURL(rec *registry.Repo, id string) string {
	return strings.TrimRight(s.cfg.PublicURL, "/") + "/" + rec.Namespace + "/" + rec.Name + "/reviews/" + id
}

// decoratePRCLA is decorateCLA for an owner branch's review imported from
// a pull request whose author's agreement its land needs; while the check
// fails, the pull request can't be merged from GitStack. With no account
// linked to the author, the CLA check fails naming their GitHub login, and
// nobody can agree until they sign in with GitHub.
func (s *Server) decoratePRCLA(ctx context.Context, rec *registry.Repo, agg *aggregate.Aggregate, v viewer, key *strings.Builder) error {
	if st, err := refs.ParseStackKey(agg.BranchName); err != nil || st.IsLane() {
		return nil
	}
	c, needed, err := s.prContributorOf(ctx, rec, &store.Review{OriginAuthor: agg.OriginAuthor, OriginAuthorID: agg.OriginAuthorID})
	if err != nil || !needed {
		return err
	}
	if c.ULID != "" {
		if err := s.decorateCLA(ctx, rec, agg, c.ULID, v, key); err != nil {
			return err
		}
		if agg.CLA != nil && agg.CLA.Waiting {
			agg.Capabilities.CanMergePR = false
		}
		return nil
	}
	cla, err := s.CLAState(ctx, rec, agg.BaseBranch, "", agg.ReviewID)
	if err != nil || cla.Path == "" || cla.Blob == "" {
		return err
	}
	agg.CLA = &aggregate.CLAStatus{Path: cla.Path, URL: cla.URL, Blob: cla.Blob}
	if agg.Status == store.StatusOpen {
		refusal := claNeedsAccount(cla.Path, c.Login, agg.ReviewID, "")
		agg.CLA.State, agg.CLA.Detail, agg.CLA.Waiting = aggregate.CheckFailing, refusal.Msg, true
		if caps := &agg.Capabilities; caps.CanLand {
			caps.CanLand, caps.LandBlockedBy = false, strPtr(refusal.Code)
		}
		agg.Capabilities.CanMergePR = false
	}
	fmt.Fprintf(key, "clp:%s:%s:%s;", cla.Blob, agg.CLA.State, c.Login)
	return nil
}
