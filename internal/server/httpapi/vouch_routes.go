package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
	trustdown "github.com/alethi-dev/gitstack/internal/vouch"
)

// The vouch API (docs/design/2026-11-24-vouch.md): GET .../vouch reads the
// repo's trust list (and, with ?user=, one person's standing); POST
// .../vouch has a writer vouch for, denounce or remove someone, which opens
// a review editing the list, authored by them, with automerge on unless
// they turn it off.

// registerVouchRoutes mounts the vouch API on the per-repo subtree: anyone
// who can read the repo reads the list (it is a file in the repo), and only
// a writer changes it.
func (s *Server) registerVouchRoutes(r chi.Router) {
	r.With(s.requirePerm(authz.PermRead)).Get("/vouch", s.handleVouchGet)
	r.With(s.requirePerm(authz.PermWrite)).Post("/vouch", s.handleVouchPost)
}

// VouchEntry is one entry of the list.
type VouchEntry struct {
	// Entry is the handle as the file spells it ("github:alice", "-" not
	// included); Status is "vouched" or "denounced".
	Entry   string `json:"entry"`
	Status  string `json:"status"`
	Details string `json:"details,omitempty"`
	// Handle and AvatarURL are the account the entry names, when exactly
	// one does.
	Handle    string `json:"handle,omitempty"`
	AvatarURL string `json:"avatar_url,omitempty"`
	// Source is the denounce_from repo an imported denounce comes from,
	// "" for the repo's own list. An imported entry is changed in its
	// own repo, not here.
	Source string `json:"source,omitempty"`
}

// VouchImport is one denounce_from repo.
type VouchImport struct {
	Repo      string `json:"repo"`
	Path      string `json:"path,omitempty"`
	Denounces int    `json:"denounces"`
	// Skipped says why its list is not applied; "" when it is.
	Skipped string `json:"skipped,omitempty"`
}

// VouchReview is an open review editing the list.
type VouchReview struct {
	ReviewID string `json:"review"`
	URL      string `json:"url"`
	Title    string `json:"title"`
	Author   string `json:"author,omitempty"`
	// TurnsOn: the review adds the [vouch] table, gating Require.
	TurnsOn bool     `json:"turns_on,omitempty"`
	Require []string `json:"require,omitempty"`
	// Vouches, Denounces and Removes name whom it vouches for, denounces
	// and drops ("@alice" for an account, else the entry).
	Vouches   []string `json:"vouches,omitempty"`
	Denounces []string `json:"denounces,omitempty"`
	Removes   []string `json:"removes,omitempty"`
}

// VouchStanding is one person's standing in the list.
type VouchStanding struct {
	// User is who was asked about, as given; Handle their account's
	// handle when they have one.
	User   string `json:"user"`
	Handle string `json:"handle,omitempty"`
	// Entry is the line GitStack would write for them.
	Entry string `json:"entry"`
	// Status is "vouched", "denounced" or "unknown"; Source, the
	// denounce_from repo that denounced them ("" for this repo's list).
	Status string `json:"status"`
	Source string `json:"source,omitempty"`
	// Writer: they have write, so the gate never asks them. GET .../vouch
	// answers it to a repo admin, or to someone asking about themself.
	Writer bool `json:"writer,omitempty"`
	// Pending is an open vouch review that would vouch for them, when
	// they are not vouched yet; PendingURL its page.
	Pending    string `json:"pending,omitempty"`
	PendingURL string `json:"pending_url,omitempty"`
	// Enabled: the repo's policy has a [vouch] table.
	Enabled bool `json:"enabled"`
	// Details is the deciding entry's details or reason.
	Details string `json:"details,omitempty"`
	// File is the trust list (where an entry for them goes); FileExists,
	// whether the base branch has it.
	File       string `json:"file,omitempty"`
	FileExists bool   `json:"file_exists,omitempty"`
	// Require is what the gate asks a vouch for; Request where to ask as
	// written ("#1") and RequestURL its link.
	Require    []string `json:"require,omitempty"`
	Request    string   `json:"request,omitempty"`
	RequestURL string   `json:"request_url,omitempty"`
}

// VouchState is GET .../vouch.
type VouchState struct {
	// Enabled: the policy has a [vouch] table, so the gate is on.
	Enabled bool     `json:"enabled"`
	Require []string `json:"require"`
	// File is the list's path (where the next entry goes); Exists, whether
	// the base branch has it.
	File       string `json:"file"`
	Exists     bool   `json:"exists"`
	RequestURL string `json:"request_url,omitempty"`
	Request    string `json:"request,omitempty"`
	// Platform is this server's accounts' platform name ("gitstack").
	Platform string `json:"platform"`
	// Invalid is why the [vouch] table could not be used (both surfaces
	// are then gated).
	Invalid string         `json:"invalid,omitempty"`
	Entries []VouchEntry   `json:"entries"`
	Imports []VouchImport  `json:"imports,omitempty"`
	Reviews []VouchReview  `json:"reviews"`
	User    *VouchStanding `json:"user,omitempty"`
}

// VouchRequest is POST .../vouch.
type VouchRequest struct {
	// User is a GitStack handle ("alice", "@alice"), written as that
	// account's entry, or "platform:name", written as given.
	User string `json:"user"`
	// Action is "vouch", "denounce" or "remove".
	Action string `json:"action"`
	// Reason is the vouch's details or the denounce's reason, public in
	// the file.
	Reason string `json:"reason"`
	// Automerge lands the review once it meets the repo's approval rules;
	// nil is true.
	Automerge *bool `json:"automerge"`
}

// VouchResult is POST .../vouch's answer.
type VouchResult struct {
	ReviewID  string `json:"review"`
	URL       string `json:"url"`
	Entry     string `json:"entry"`
	Created   bool   `json:"created"`
	Automerge bool   `json:"automerge"`
}

func (s *Server) handleVouchGet(w http.ResponseWriter, r *http.Request) {
	rec := ctxRepo(r)
	st, err := s.VouchState(r.Context(), rec)
	if err != nil {
		writeVouchStateErr(r.Context(), w, err)
		return
	}
	if q := strings.TrimSpace(r.URL.Query().Get("user")); q != "" {
		standing, err := s.VouchStandingOf(r.Context(), rec, q)
		if err != nil {
			writeVouchErr(r.Context(), w, err)
			return
		}
		// Who has write is the collaborator list's, which only a repo
		// admin reads (handleRepoGet): anyone else learns it only about
		// themself. A scoped token is answered as a non-admin, as
		// handleRepoGet answers it, whatever its user may do.
		_, scoped := scopedOf(r)
		if u := ctxUser(r); (scoped || !authz.CanAdmin(u, rec)) && (u == nil || standing.Handle == "" || u.Handle != standing.Handle) {
			standing.Writer = false
		}
		st.User = &standing
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleVouchPost(w http.ResponseWriter, r *http.Request) {
	var req VouchRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "bad_request", "invalid JSON")
		return
	}
	res, err := s.VouchAct(r.Context(), ctxRepo(r), ctxUser(r), req)
	if err != nil {
		writeVouchErr(r.Context(), w, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, res)
}

func writeVouchErr(ctx context.Context, w http.ResponseWriter, err error) {
	var refusal *apiRefusal
	if errors.As(err, &refusal) {
		writeErr(w, refusal.status, refusal.code, refusal.msg)
		return
	}
	writeInternalErr(ctx, w, "vouch", err)
}

func writeVouchStateErr(ctx context.Context, w http.ResponseWriter, err error) {
	if errors.Is(err, vouch.ErrTooLarge) {
		writeErr(w, http.StatusServiceUnavailable, vouch.CodeUnavailable, "the trust list is over 1 MiB, so it is treated as unreadable")
		return
	}
	writeVouchErr(ctx, w, err)
}

// VouchState reads rec's trust list for a page or a command that shows it.
func (s *Server) VouchState(ctx context.Context, rec *registry.Repo) (VouchState, error) {
	out := VouchState{Platform: s.vouch.Platform(), Entries: []VouchEntry{}, Reviews: []VouchReview{}, Require: []string{}}
	list, err := s.vouch.ReadList(ctx, rec)
	if err != nil {
		return out, err
	}
	if list == nil {
		out.File = vouch.DefaultWritePath
		return out, nil
	}
	out.Enabled, out.File, out.Exists = list.Enabled, list.WritePath(), list.Path != ""
	if list.Enabled {
		out.Require = append(out.Require, list.Policy.Require...)
		out.RequestURL = s.vouch.RequestURL(rec, list.Policy.Request)
		out.Request = list.Policy.Request
	}
	if list.Invalid != nil {
		out.Invalid = list.Invalid.Error()
	}
	// The repo's own entries and the denounces it imports, as one list by
	// name, each matched to its account with one lookup.
	lines := trustdown.Entries(list.Lines)
	sources := make([]string, len(lines))
	for _, imp := range list.Imports {
		out.Imports = append(out.Imports, VouchImport{Repo: imp.Repo, Path: imp.Path, Denounces: len(imp.Denounces), Skipped: imp.Skipped})
		for _, l := range imp.Denounces {
			lines, sources = append(lines, l), append(sources, imp.Repo)
		}
	}
	matches, err := s.vouch.Resolve(ctx, lines)
	if err != nil {
		return out, err
	}
	for i, m := range matches {
		e := VouchEntry{Entry: m.Line.Handle().String(), Status: string(trustdown.StatusVouched), Details: m.Line.Details, Source: sources[i]}
		if m.Line.Kind == trustdown.Denounced {
			e.Status = string(trustdown.StatusDenounced)
		}
		if m.Account != nil {
			e.Handle, e.AvatarURL = m.Account.Handle, m.Account.AvatarURL
		}
		out.Entries = append(out.Entries, e)
	}
	slices.SortStableFunc(out.Entries, func(a, b VouchEntry) int {
		return strings.Compare(strings.ToLower(entryName(a)), strings.ToLower(entryName(b)))
	})
	out.Reviews, err = s.openVouchReviews(ctx, rec, list.Commit)
	return out, err
}

// entryName is what an entry sorts by: its account's handle, else its
// username.
func entryName(e VouchEntry) string {
	if e.Handle != "" {
		return e.Handle
	}
	return trustdown.ParseHandle(e.Entry).Username
}

// vouchNamer names trust list entries by the account each names, "@alice",
// for vouch review titles and the settings page; an entry naming no
// account is named as written (a GitHub one by its login).
func (s *Server) vouchNamer() proposal.Namer {
	return func(ctx context.Context, lines []trustdown.Line) ([]string, error) {
		matches, err := s.vouch.Resolve(ctx, lines)
		if err != nil || len(matches) != len(lines) {
			return nil, err
		}
		out := make([]string, len(matches))
		for i, m := range matches {
			switch {
			case m.Account != nil:
				out[i] = "@" + m.Account.Handle
			case !m.Line.HasPlatform || m.Line.Platform == trustdown.DefaultPlatform:
				out[i] = m.Line.Username
			default:
				out[i] = m.Line.Handle().String()
			}
		}
		return out, nil
	}
}

// openVouchRecords are the open reviews on vouch branches, newest first.
func (s *Server) openVouchRecords(ctx context.Context, rec *registry.Repo) ([]*store.Review, error) {
	records, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{Status: store.StatusOpen})
	if err != nil {
		return nil, err
	}
	var out []*store.Review
	for i := len(records) - 1; i >= 0; i-- {
		if rv := records[i].Review; strings.HasPrefix(rv.BranchName, proposal.VouchBranchPrefix) {
			out = append(out, &rv)
		}
	}
	return out, nil
}

// reviewTip is a review's latest patchset tip, "" for none.
func reviewTip(rv *store.Review) string {
	if len(rv.Patchsets) == 0 {
		return ""
	}
	return rv.Patchsets[len(rv.Patchsets)-1].TipSHA
}

// openVouchReviews are the open reviews on vouch branches, newest first,
// each with what it does against the base branch tip baseTip.
func (s *Server) openVouchReviews(ctx context.Context, rec *registry.Repo, baseTip string) ([]VouchReview, error) {
	records, err := s.openVouchRecords(ctx, rec)
	if err != nil {
		return nil, err
	}
	out := []VouchReview{}
	for _, rv := range records {
		vr := VouchReview{ReviewID: rv.ReviewID, URL: s.vouchReviewURL(rec, rv.ReviewID), Title: rv.Title}
		if u, ok := s.users.ByULID(ctx, rv.AuthorULID); ok && u != nil {
			vr.Author = u.Handle
		}
		if tip := reviewTip(rv); tip != "" && baseTip != "" {
			c, err := proposal.DescribeVouchReview(ctx, s.settings, rec, tip, baseTip, s.vouchNamer())
			if err != nil {
				log.WarnContext(ctx, "vouch: describe review", "repo", rec.QualifiedName(), "review", rv.ReviewID, "err", err)
			} else {
				vr.TurnsOn, vr.Require = c.TurnsOn, c.Require
				vr.Vouches, vr.Denounces, vr.Removes = c.Vouch, c.Denounce, c.Remove
			}
		}
		out = append(out, vr)
	}
	return out, nil
}

// pendingVouch is the open vouch review that would vouch for u, "" for
// none.
func (s *Server) pendingVouch(ctx context.Context, rec *registry.Repo, u *users.User) (string, error) {
	records, err := s.openVouchRecords(ctx, rec)
	if err != nil {
		return "", err
	}
	for _, rv := range records {
		tip := reviewTip(rv)
		if tip == "" {
			continue
		}
		at, err := s.vouch.ListAt(ctx, rec, tip)
		if err != nil {
			return "", err
		}
		st, err := at.Standing(ctx, s.vouch, u)
		if err != nil {
			return "", err
		}
		if st.Status == trustdown.StatusVouched {
			return rv.ReviewID, nil
		}
	}
	return "", nil
}

func (s *Server) vouchReviewURL(rec *registry.Repo, reviewID string) string {
	base := ""
	if s.cfg != nil {
		base = strings.TrimRight(s.cfg.PublicURL, "/")
	}
	return base + "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name) + "/reviews/" + reviewID
}

// vouchTarget is who a vouch request names: an account (by handle) or an
// explicit platform:name entry.
type vouchTarget struct {
	label   string
	account *users.User
	entry   trustdown.Handle
	also    []trustdown.Handle
}

func (s *Server) vouchTarget(ctx context.Context, user string) (vouchTarget, error) {
	user = strings.TrimSpace(user)
	if user == "" {
		return vouchTarget{}, &apiRefusal{http.StatusBadRequest, "bad_request", "user is required"}
	}
	if strings.Contains(user, ":") {
		h := trustdown.ParseHandle(user)
		if err := proposal.ValidVouchHandle(h); err != nil {
			return vouchTarget{}, &apiRefusal{http.StatusBadRequest, "bad_request", user + " is not a GitStack handle or a platform:name entry"}
		}
		return vouchTarget{label: h.String(), entry: h}, nil
	}
	handle := strings.ToLower(strings.TrimPrefix(user, "@"))
	u, ok := s.users.ByHandle(ctx, handle)
	if !ok || u == nil {
		return vouchTarget{}, &apiRefusal{http.StatusNotFound, "user_not_found", "no GitStack user @" + handle + "; name someone not on GitStack as platform:name, like github:" + handle}
	}
	t := vouchTarget{label: "@" + u.Handle, account: u, entry: trustdown.ParseHandle(s.vouch.EntryFor(u))}
	for _, h := range s.vouch.Names(u) {
		if h != t.entry {
			t.also = append(t.also, h)
		}
	}
	return t, nil
}

// VouchStandingOf is user's standing in rec's trust list.
func (s *Server) VouchStandingOf(ctx context.Context, rec *registry.Repo, user string) (VouchStanding, error) {
	t, err := s.vouchTarget(ctx, user)
	if err != nil {
		return VouchStanding{}, err
	}
	out := VouchStanding{User: user, Entry: t.entry.String(), Status: string(trustdown.StatusUnknown)}
	list, err := s.vouch.ReadList(ctx, rec)
	if err != nil || list == nil {
		return out, err
	}
	out.Enabled = list.Enabled
	out.File, out.FileExists = list.WritePath(), list.Path != ""
	if list.Enabled {
		out.Require, out.Request = list.Policy.Require, list.Policy.Request
		out.RequestURL = s.vouch.RequestURL(rec, list.Policy.Request)
	}
	if t.account != nil {
		out.Handle = t.account.Handle
		out.Writer = authz.CanWrite(t.account, rec)
		st, err := list.Standing(ctx, s.vouch, t.account)
		if err != nil {
			return out, err
		}
		out.Status, out.Source, out.Details = string(st.Status), st.Source, st.Entry.Details
		if list.Enabled && st.Status != trustdown.StatusVouched && st.Source == "" {
			if out.Pending, err = s.pendingVouch(ctx, rec, t.account); err != nil {
				return out, err
			}
			if out.Pending != "" {
				out.PendingURL = s.vouchReviewURL(rec, out.Pending)
			}
		}
		return out, nil
	}
	out.Status = string(trustdown.Check(list.Lines, t.entry, trustdown.DefaultPlatform))
	if out.Status != string(trustdown.StatusDenounced) {
		for _, imp := range list.Imports {
			if _, ok := trustdown.Find(imp.Denounces, t.entry, trustdown.DefaultPlatform); ok {
				out.Status, out.Source = string(trustdown.StatusDenounced), imp.Repo
				break
			}
		}
	}
	return out, nil
}

// VouchAct has actor vouch for, denounce or remove req.User: it opens (or
// adds to) actor's vouch review and, unless req.Automerge is false, turns
// automerge on for it, so with no LGTM required it lands at once. The
// caller has checked actor may write rec.
func (s *Server) VouchAct(ctx context.Context, rec *registry.Repo, actor *users.User, req VouchRequest) (VouchResult, error) {
	if actor == nil {
		return VouchResult{}, &apiRefusal{http.StatusUnauthorized, "unauthorized", ""}
	}
	action := proposal.VouchAction(req.Action)
	switch action {
	case proposal.VouchAdd, proposal.VouchDenounce, proposal.VouchRemove:
	default:
		return VouchResult{}, &apiRefusal{http.StatusBadRequest, "bad_request", `action must be "vouch", "denounce" or "remove"`}
	}
	reason := strings.TrimSpace(req.Reason)
	if err := proposal.ValidVouchDetails(reason); err != nil {
		return VouchResult{}, &apiRefusal{http.StatusBadRequest, "bad_request", "the reason must be one line of at most 500 characters"}
	}
	if action == proposal.VouchRemove {
		reason = ""
	}
	t, err := s.vouchTarget(ctx, req.User)
	if err != nil {
		return VouchResult{}, err
	}
	if action == proposal.VouchAdd {
		// A denounce another repo's list makes here outlives any vouch in
		// this one: refuse rather than open a review that changes nothing.
		standing, err := s.VouchStandingOf(ctx, rec, req.User)
		if err != nil {
			return VouchResult{}, err
		}
		if standing.Source != "" {
			return VouchResult{}, &apiRefusal{http.StatusConflict, "denounced_elsewhere",
				t.label + " is denounced in " + standing.Source + ", which a vouch here does not lift"}
		}
	}
	res, err := proposal.ProposeVouchEdit(ctx, s.settings, rec, proposal.VouchEdit{Action: action, Entry: t.entry, Also: t.also, Details: reason, Name: s.vouchNamer()}, actor)
	switch {
	case errors.Is(err, proposal.ErrAlreadyVouched):
		return VouchResult{}, &apiRefusal{http.StatusConflict, "already_vouched", t.label + " is already vouched"}
	case errors.Is(err, proposal.ErrAlreadyDenounced):
		return VouchResult{}, &apiRefusal{http.StatusConflict, "already_denounced", t.label + " is already denounced"}
	case errors.Is(err, proposal.ErrNotListed):
		return VouchResult{}, &apiRefusal{http.StatusConflict, "not_listed", t.label + " is not in the trust list"}
	case errors.Is(err, proposal.ErrNoChange):
		return VouchResult{}, &apiRefusal{http.StatusConflict, "no_change", "the trust list already says that"}
	case errors.Is(err, proposal.ErrNoBaseCommit):
		return VouchResult{}, &apiRefusal{http.StatusConflict, "empty_repo", rec.QualifiedName() + " has no commits yet"}
	case errors.Is(err, proposal.ErrBadVouchEdit):
		return VouchResult{}, &apiRefusal{http.StatusBadRequest, "bad_request", strings.TrimPrefix(err.Error(), "proposal: invalid vouch edit: ")}
	case err != nil:
		return VouchResult{}, err
	}
	s.mirrorProposal(ctx, rec, res)
	automergeOn := s.vouchAutomerge(ctx, rec, res, req.Automerge == nil || *req.Automerge)
	return VouchResult{ReviewID: res.ReviewID, URL: s.vouchReviewURL(rec, res.ReviewID), Entry: t.entry.String(), Created: res.Created, Automerge: automergeOn}, nil
}

// vouchAutomerge sets automerge on a vouch review's branch as on asks and
// reports whether it is on: with no LGTM required, a vouch then lands at
// once, as Vouch's one-comment flow does.
func (s *Server) vouchAutomerge(ctx context.Context, rec *registry.Repo, res proposal.Result, on bool) bool {
	if s.automerge == nil {
		return false
	}
	if err := s.automerge.SetEnabled(ctx, rec.Namespace, rec.Name, res.Branch, on, time.Now()); err != nil {
		log.WarnContext(ctx, "vouch: set automerge", "repo", rec.QualifiedName(), "review", res.ReviewID, "err", err)
		return false
	}
	if on {
		go s.evaluateAutomerge(context.WithoutCancel(ctx), rec.Namespace, rec.Name, res.Branch)
	}
	return on
}

// mirrorProposal tells the GitHub mirror about a proposal's branch move,
// which happened with no push (the UI's enqueueProposalMirror does the
// same for settings edits).
func (s *Server) mirrorProposal(ctx context.Context, rec *registry.Repo, res proposal.Result) {
	if s.mirror == nil {
		return
	}
	old := res.OldBranchTip
	if old == "" {
		old = githubapp.ZeroSHA
	}
	s.mirror.EnqueueRepo(ctx, *rec, []githubapp.RefUpdate{{Old: old, New: res.NewBranchTip, Ref: "refs/heads/" + res.Branch}})
}

// VouchOn proposes turning the gate on: the [vouch] table and, in the
// same review, a vouch for each of seed (account handles). The review is
// actor's vouch review, with automerge on, as every vouch review has.
// proposal.ErrVouchOn when the policy has [vouch] or an open vouch review
// already adds it. The caller has checked actor may change the landing
// policy.
func (s *Server) VouchOn(ctx context.Context, rec *registry.Repo, actor *users.User, require []string, request string, seed []string) (proposal.Result, error) {
	if pending, err := s.pendingVouchOn(ctx, rec); err != nil {
		return proposal.Result{}, err
	} else if pending != "" {
		return proposal.Result{ReviewID: pending}, proposal.ErrVouchOn
	}
	on := proposal.VouchOn{Require: require, Request: request, Name: s.vouchNamer()}
	for _, handle := range seed {
		u, ok := s.users.ByHandle(ctx, strings.ToLower(handle))
		if !ok || u == nil {
			continue
		}
		on.Seed = append(on.Seed, trustdown.ParseHandle(s.vouch.EntryFor(u)))
	}
	res, err := proposal.ProposeVouchOn(ctx, s.settings, rec, on, actor)
	if err != nil {
		return res, err
	}
	s.mirrorProposal(ctx, rec, res)
	s.vouchAutomerge(ctx, rec, res, true)
	return res, nil
}

// pendingVouchOn is the open vouch review that turns the gate on, "" for
// none.
func (s *Server) pendingVouchOn(ctx context.Context, rec *registry.Repo) (string, error) {
	base, err := s.git.ResolveRev(ctx, repoID(rec), "refs/heads/"+rec.BaseBranch())
	if errors.Is(err, gitserver.ErrUnknownRev) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	records, err := s.openVouchRecords(ctx, rec)
	if err != nil {
		return "", err
	}
	for _, rv := range records {
		tip := reviewTip(rv)
		if tip == "" {
			continue
		}
		c, err := proposal.DescribeVouchReview(ctx, s.settings, rec, tip, base.SHA, nil)
		if err != nil {
			return "", err
		}
		if c.TurnsOn {
			return rv.ReviewID, nil
		}
	}
	return "", nil
}

// VouchCandidate is an account turning the gate on would shut out.
type VouchCandidate struct {
	User *users.User
	// OpenStacks counts their open lane stacks.
	OpenStacks int
}

// VouchCandidates are the accounts without write on rec with an open lane
// stack or a landed lane review: who turning the gate on would shut out,
// in the order their reviews were made.
func (s *Server) VouchCandidates(ctx context.Context, rec *registry.Repo) ([]VouchCandidate, error) {
	records, err := s.reviews.ListReviews(ctx, repoID(rec), store.Filter{})
	if err != nil {
		return nil, err
	}
	index := map[string]int{}
	stacks := map[string]bool{}
	var out []VouchCandidate
	for _, r := range records {
		rv := r.Review
		if rv.Status != store.StatusOpen && rv.Status != store.StatusLanded {
			continue
		}
		st, err := refs.ParseStackKey(rv.BranchName)
		if err != nil || !st.IsLane() {
			continue
		}
		i, seen := index[st.Lane]
		if !seen {
			index[st.Lane] = -1
			u, ok := s.users.ByULID(ctx, st.Lane)
			if !ok || u == nil || authz.CanWrite(u, rec) {
				continue
			}
			i = len(out)
			index[st.Lane] = i
			out = append(out, VouchCandidate{User: u})
		}
		if i < 0 {
			continue
		}
		if rv.Status == store.StatusOpen && !stacks[rv.BranchName] {
			stacks[rv.BranchName] = true
			out[i].OpenStacks++
		}
	}
	return out, nil
}

// VouchRefusalMessage is the message of a refused VouchAct, VouchState or
// VouchStandingOf, for a page that shows it; ok is false for any other
// error.
func VouchRefusalMessage(err error) (string, bool) {
	var refusal *apiRefusal
	if errors.As(err, &refusal) {
		return refusal.msg, true
	}
	return "", false
}
