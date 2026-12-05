package httpapi

import (
	"context"
	"errors"
	"slices"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/landing"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// The CLA gate: a repo whose policy.toml names a CLA lands a
// contributor's lane only once the lane's owner agreed to the CLA file the
// base branch has at land time, whoever authored its commits: author
// emails are self-declared and a maintainer's is public, so who a commit
// names as its author never excuses the agreement. Separately, every
// commit must be authored with an email of the lane owner's account or a
// writer's; any other author, or none ("Name <>"), refuses the land. A
// noreply address (GitHub's or GitStack's) counts only as the lane
// owner's: anyone can type a writer's, which they never verified, so a
// writer's noreply is a stranger's.

// claAuthors returns the first commit author email that is neither the
// lane owner's nor a writer's, an empty one included; ok is false when
// there is one.
func claAuthors(emails []string, owns, writer func(string) bool) (stranger string, ok bool) {
	for _, email := range emails {
		if email == "" || (!owns(email) && !writer(email)) {
			return email, false
		}
	}
	return "", true
}

// claFacts is what the CLA rule reads about one land of a lane, gathered
// by the land gate (claGate) or for the review page's check
// (decorateCLA).
type claFacts struct {
	// Path is policy.toml's cla key; Blob, the CLA file's blob on the base
	// the land builds on ("" when the base has none).
	Path, Blob string
	// OwnerHandle names the lane's owner; TargetID, the review landing.
	OwnerHandle, TargetID string
	// Emails are the land's commit author emails, "" for a commit with
	// none; Owns and Writer say whose an email is.
	Emails       []string
	Owns, Writer func(email string) bool
	// OwnerEmails are the owner's emails a commit may be authored with,
	// which the refusal names; nil unless it goes to the owner themself
	// (claEmails.shownTo).
	OwnerEmails []string
	OwnerAgreed bool
}

// claVerdict is the CLA rule, the one the land gate and the review page's
// CLA check both read: nil when the land may go on, else why not.
func claVerdict(f claFacts) *landing.LandErr {
	details := map[string]any{"review_id": f.TargetID, "cla": f.Path}
	if stranger, ok := claAuthors(f.Emails, f.Owns, f.Writer); !ok {
		who := "as " + stranger
		if stranger == "" {
			who = "with no email"
		}
		details["author_email"] = stranger
		if len(f.OwnerEmails) > 0 {
			details["accepted_emails"] = f.OwnerEmails
		}
		details["settings_url"] = "/settings#account"
		details["required_action"] = "the contributor recommits with an email of their GitStack account (gs amend --reset-author)"
		return &landing.LandErr{Status: 409, Code: "cla_author_mismatch",
			Msg: "a commit is authored " + who + ", which isn't the contributor's or a maintainer's", Details: details}
	}
	if f.Blob == "" {
		return &landing.LandErr{Status: 409, Code: "cla_missing",
			Msg: "the landing policy names " + f.Path + " as the CLA, which the base branch does not have", Details: details}
	}
	if !f.OwnerAgreed {
		details["required_action"] = "the contributor agrees to " + f.Path + " on the review page"
		return &landing.LandErr{Status: 409, Code: "cla_required",
			Msg: "@" + f.OwnerHandle + " hasn't agreed to " + f.Path, Details: details}
	}
	return nil
}

// claGate is one land's CLA check, with what it reads injected.
type claGate struct {
	// Path is policy.toml's cla key; "" for none.
	Path string
	// Blob is the CLA file's blob on the base the land builds on; "" when
	// the base has no such file. BlobErr is why it could not be read.
	Blob    string
	BlobErr error
	// Owner is the lane owner's ULID, OwnerHandle their handle.
	Owner, OwnerHandle string
	TargetID           string
	Reviews            []gitserver.LandingReview
	// Owns and Writer report whether a commit author email is the lane
	// owner's or a repo writer's; OwnerEmails are the lane owner's, for
	// the refusal, when it goes to the owner (claEmails.shownTo).
	Owns        func(email string) bool
	Writer      func(email string) bool
	OwnerEmails []string
	// Agreed reports whether user agreed to blob.
	Agreed func(user, blob string) (bool, error)
}

// check is the gate's verdict: nil to let the land go on. It reads what
// the land carries and asks claVerdict.
func (g claGate) check() *landing.LandErr {
	if g.Path == "" {
		return nil
	}
	details := map[string]any{"review_id": g.TargetID, "cla": g.Path}
	f := claFacts{Path: g.Path, Blob: g.Blob, OwnerHandle: g.OwnerHandle, TargetID: g.TargetID,
		Owns: g.Owns, Writer: g.Writer, OwnerEmails: g.OwnerEmails}
	for _, lr := range g.Reviews {
		switch {
		case errors.Is(lr.AuthorEmailsErr, gitserver.ErrEmptyAuthorEmail):
			f.Emails = append(f.Emails, "")
		case lr.AuthorEmailsErr != nil:
			return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading the commit authors of " + lr.Review.ReviewID + " failed: " + lr.AuthorEmailsErr.Error(), Details: details}
		default:
			f.Emails = append(f.Emails, lr.AuthorEmails...)
		}
	}
	if g.BlobErr != nil {
		return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading " + g.Path + " failed: " + g.BlobErr.Error(), Details: details}
	}
	if g.Blob != "" {
		agreed, err := g.Agreed(g.Owner, g.Blob)
		if err != nil {
			return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading CLA agreements failed: " + err.Error(), Details: details}
		}
		f.OwnerAgreed = agreed
	}
	return claVerdict(f)
}

// claEmails are the predicates the gate holds commit authors to: the
// lane owner's emails, and any writer's of rec.
type claEmails struct {
	owns, writer func(string) bool
	ownerEmails  []string
}

// shownTo is the owner's emails as a CLA check or refusal seen by viewer
// may name them: only the owner sees their own addresses, which are
// private to their account. Anyone else, a maintainer landing the lane
// included, gets nil, and learns only that a commit's author must be one
// of the contributor's account emails.
func (e claEmails) shownTo(viewer, owner string) []string {
	if viewer == "" || viewer != owner {
		return nil
	}
	return e.ownerEmails
}

func (s *Server) claEmails(ctx context.Context, rec *registry.Repo, owner string) (claEmails, error) {
	author, err := s.reviewAuthor(ctx, owner)
	if err != nil {
		return claEmails{}, err
	}
	var writers []reviewAuthor
	for _, ulid := range reviewpolicy.Approvers(rec, s.orgApprovers(ctx, rec)) {
		if ulid == owner {
			continue
		}
		w, err := s.reviewAuthor(ctx, ulid)
		if err != nil {
			return claEmails{}, err
		}
		writers = append(writers, w)
	}
	// The owner's accepted emails, for the refusal: their account's, their
	// verified ones, and the email the commits the server writes for them
	// carry (users.CommitIdentity: their choice, else a noreply address),
	// so an account with no email of its own has one to commit with. An
	// address another user holds too is left out, as the gate leaves it
	// out (reviewAuthor), and so is a GitStack noreply address a provider
	// vouched for: the refusal never names one it would refuse.
	var mine []string
	add := func(email string) {
		if email == "" || slices.Contains(mine, email) {
			return
		}
		if held, err := s.users.EmailHeldByOthers(ctx, owner, email); err != nil || held {
			return
		}
		mine = append(mine, email)
	}
	u, _ := s.users.ByULID(ctx, owner)
	if u != nil {
		add(u.Email)
	}
	verified, err := users.CommitEmails(ctx, s.users, owner)
	if err != nil {
		return claEmails{}, err
	}
	for _, e := range verified {
		add(e)
	}
	if _, chosen := users.CommitIdentity(u, verified, s.cfg.NoreplyHost()); chosen != "" && !slices.Contains(mine, chosen) {
		mine = append(mine, chosen)
	}
	return claEmails{
		owns: func(email string) bool { return author.handleOf(email) != "" },
		writer: func(email string) bool {
			return !users.IsNoreply(email) &&
				slices.ContainsFunc(writers, func(w reviewAuthor) bool { return w.handleOf(email) != "" })
		},
		ownerEmails: mine,
	}, nil
}

// claLandErr runs the CLA gate on a planned land of a batch whose
// policy.star asks for the agreement at cla (signed(); "" for none).
func (s *Server) claLandErr(ctx context.Context, rec *registry.Repo, cla string, plan gitserver.LandPlan) *landing.LandErr {
	st, err := refs.ParseStackKey(plan.Branch)
	if cla == "" || err != nil {
		return nil
	}
	if !st.IsLane() {
		return s.claPRLandErr(ctx, rec, cla, plan)
	}
	who, err := s.claEmails(ctx, rec, st.Lane)
	if err != nil {
		log.WarnContext(ctx, "cla gate: commit emails", "repo", rec.QualifiedName(), "err", err)
		return &landing.LandErr{Status: 500, Code: "cla_state", Msg: "reading account emails failed",
			Details: map[string]any{"review_id": plan.TargetReviewID}}
	}
	return claGate{
		Path: cla, Blob: plan.CLABlob, BlobErr: plan.CLABlobErr,
		Owner: st.Lane, OwnerHandle: s.resolveIdentity(ctx, st.Lane).Handle, TargetID: plan.TargetReviewID, Reviews: plan.Reviews,
		Owns: who.owns, Writer: who.writer, OwnerEmails: who.shownTo(plan.LanderULID, st.Lane),
		Agreed: func(user, blob string) (bool, error) {
			return s.cla.Agreed(ctx, rec.Namespace, rec.Name, user, blob)
		},
	}.check()
}
