package server

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/ui/views"
)

// Scoped tokens on the web (docs/design/2026-12-24-scoped-tokens.md): the
// Tokens section of /settings, where a user makes, lists and revokes their
// own, and the Tokens section of a repo's settings, where the repo's admins
// see and revoke every token that reaches it, whoever made it. The tokens
// themselves, and every rule about who may make or revoke one, are the JSON
// API's (httpapi.Server's MintScopedToken and friends, adapted in the
// httpserver node); these pages only ask.

// ScopedTokens is what the Tokens sections need from the JSON API.
type ScopedTokens interface {
	// Mint makes a token for actor as req asks and returns its plaintext,
	// the only time it is shown, with its record. A refusal is a
	// *TokenRefusal.
	Mint(ctx context.Context, actor *users.User, req ScopedTokenRequest) (string, scopedtokens.Token, error)
	// Revoke deletes the token id for its maker, a site admin or an admin
	// of its repo. A refusal is a *TokenRefusal.
	Revoke(ctx context.Context, actor *users.User, id string) error
	// Of is the tokens userULID made, oldest first, expired ones included.
	Of(ctx context.Context, userULID string) ([]scopedtokens.Token, error)
	// OnRepo is the tokens that reach the repo with the stable id repoID,
	// whoever made them, oldest first.
	OnRepo(ctx context.Context, repoID string) ([]scopedtokens.Token, error)
}

// ScopedTokenRequest is a new token as the create form asks for it. A
// token with Branches can push them; one without can only read.
type ScopedTokenRequest struct {
	// Repo is "ns/name".
	Repo     string
	Branches []string
	Name     string
	// ExpiresIn is "<n>d".
	ExpiresIn string
}

// TokenRefusal is a Mint or Revoke the API refused; Msg says why, for the
// viewer.
type TokenRefusal struct{ Msg string }

func (e *TokenRefusal) Error() string { return e.Msg }

// tokensSection is the Tokens section's anchor, on both pages, and the
// repo page's ?section= value for its outcomes.
const tokensSection = "tokens"

// tokenExpiryChoices are the create form's lifetimes, in days. The form
// starts on scopedtokens.DefaultExpiry's, 90.
var tokenExpiryChoices = []int{30, 90, 180, 365}

// tokenSoonAfter is how close to its expiry a live token is called out.
const tokenSoonAfter = 7 * 24 * time.Hour

// tokenRow is one token as both Tokens sections list it. maker names who
// made it (the repo page's column), "" leaves it off.
func (s *Server) tokenRow(ctx context.Context, tok scopedtokens.Token, now time.Time, maker bool) views.SettingsTokenRow {
	row := views.SettingsTokenRow{
		ID:       tok.ID,
		Name:     tok.Name,
		Push:     tok.Has(scopedtokens.ScopePush),
		Branches: tok.Branches,
		IP:       tok.LastUsedIP,
		Expired:  tok.Expired(now),
	}
	if rec, ok := s.opts.Repos.ByID(ctx, tok.RepoID); ok && rec != nil {
		row.Repo = rec.QualifiedName()
		row.RepoURL = "/" + url.PathEscape(rec.Namespace) + "/" + url.PathEscape(rec.Name)
	}
	if maker {
		row.Maker = s.handleFor(ctx, tok.UserULID)
	}
	if t, ok := parseSettingsTime(tok.CreatedAt); ok {
		row.Created = settingsDate(t, now)
	}
	if t, ok := parseSettingsTime(tok.LastUsedAt); ok {
		row.Used = true
		row.LastUsed = settingsAgo(t, now)
	}
	if t := tok.Expires(); !t.IsZero() {
		if row.Expired {
			row.Expiry = views.TimeLabel{Text: "expired " + settingsDate(t, now).Text, Title: t.UTC().Format(settingsAbsFormat)}
		} else {
			row.Expiry = views.TimeLabel{Text: inviteExpiresIn(t, now), Title: t.UTC().Format(settingsAbsFormat)}
			row.ExpiresSoon = t.Sub(now) <= tokenSoonAfter
		}
	} else {
		row.Expiry = views.TimeLabel{Text: "expired"}
	}
	return row
}

// tokenRows is toks as rows, live tokens newest first, then the expired
// ones newest first.
func (s *Server) tokenRows(ctx context.Context, toks []scopedtokens.Token, now time.Time, maker bool) []views.SettingsTokenRow {
	rows := make([]views.SettingsTokenRow, 0, len(toks))
	for i := len(toks) - 1; i >= 0; i-- {
		rows = append(rows, s.tokenRow(ctx, toks[i], now, maker))
	}
	sort.SliceStable(rows, func(i, j int) bool { return !rows[i].Expired && rows[j].Expired })
	return rows
}

// tokenWritableRepos are the repos the create form offers: those user can
// write through their own grants and namespaces (a site admin's reach over
// every repo is left out, or the list would be the whole server), not
// archived, sorted by name.
func (s *Server) tokenWritableRepos(ctx context.Context, user *users.User) []string {
	own := *user
	own.IsAdmin = false
	var out []string
	for _, rec := range s.opts.Repos.List(ctx) {
		if rec.Archived() || !authz.CanWrite(&own, &rec) {
			continue
		}
		out = append(out, rec.QualifiedName())
	}
	sort.Strings(out)
	return out
}

// settingsTokensData is the /settings Tokens section for user, and false
// when the server has no scoped tokens or they cannot be read (the section
// is then left off, as other sections are).
func (s *Server) settingsTokensData(ctx context.Context, user *users.User, now time.Time) (views.SettingsTokensData, bool) {
	if s.opts.ScopedTokens == nil {
		return views.SettingsTokensData{}, false
	}
	toks, err := s.opts.ScopedTokens.Of(ctx, user.ULID)
	if err != nil {
		log.ErrorContext(ctx, "ui settings tokens", "err", err)
		return views.SettingsTokensData{}, false
	}
	d := views.SettingsTokensData{
		Rows:   s.tokenRows(ctx, toks, now, false),
		Repos:  s.tokenWritableRepos(ctx, user),
		Expiry: tokenExpiryChoices,
		Form:   views.SettingsTokenForm{ExpiresDays: int(scopedtokens.DefaultExpiry / (24 * time.Hour)), Push: true},
	}
	d.Rail = tokensRailItem(d)
	return d, true
}

// tokensRailItem is the Tokens line: how many tokens work, and how many of
// those expire within a week, which is the one thing here to act on soon.
func tokensRailItem(d views.SettingsTokensData) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: tokensSection, Label: "Tokens"}
	live, soon := 0, 0
	for _, row := range d.Rows {
		if !row.Expired {
			live++
			if row.ExpiresSoon {
				soon++
			}
		}
	}
	switch {
	case len(d.Rows) == 0:
		it.Status, it.Tone = "No tokens", views.ToneGray
	case live == 0:
		it.Status, it.Tone = strconv.Itoa(len(d.Rows))+" expired", views.ToneGray
	case soon > 0:
		it.Status, it.Tone = strconv.Itoa(live)+" active, "+strconv.Itoa(soon)+" expiring", views.ToneAmber
	default:
		it.Status, it.Tone = strconv.Itoa(live)+" active", views.ToneGreen
	}
	return it
}

// tokenBranches splits the form's branch field: patterns separated by
// spaces, commas or new lines (a pattern can hold none of them).
func tokenBranches(field string) []string {
	return strings.FieldsFunc(field, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}

// refusalSentence words an API refusal ("repo not found") as a sentence
// for the page ("Repo not found.").
func refusalSentence(msg string) string {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return "Something went wrong. Try again."
	}
	r, n := utf8.DecodeRuneInString(msg)
	msg = string(unicode.ToUpper(r)) + msg[n:]
	if !strings.HasSuffix(msg, ".") && !strings.HasSuffix(msg, "?") && !strings.HasSuffix(msg, "!") {
		msg += "."
	}
	return msg
}

// handleSettingsTokenCreate serves POST /settings/tokens, the create form.
// The answer is the section with the new token shown once, or with the
// form as sent and the API's refusal under it.
func (s *Server) handleSettingsTokenCreate(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.ScopedTokens == nil {
		http.NotFound(w, r)
		return
	}
	var form views.SettingsTokenForm
	var created *views.SettingsTokenCreated
	errMsg := ""
	if err := r.ParseForm(); err != nil {
		errMsg = "Invalid form submission."
	} else {
		form = views.SettingsTokenForm{
			Repo:     strings.TrimSpace(r.FormValue("repo")),
			Branches: strings.TrimSpace(r.FormValue("branches")),
			Name:     strings.TrimSpace(r.FormValue("name")),
			Push:     r.FormValue("access") != "read",
		}
		days, err := strconv.Atoi(r.FormValue("expires"))
		if err != nil || !slices.Contains(tokenExpiryChoices, days) {
			days = 0
		}
		form.ExpiresDays = days
		req := ScopedTokenRequest{Repo: form.Repo, Name: form.Name}
		if form.Push {
			// A read-only token sends no branches, whatever the hidden
			// field still holds.
			req.Branches = tokenBranches(form.Branches)
		}
		if days > 0 {
			req.ExpiresIn = strconv.Itoa(days) + "d"
		}
		if form.Push && len(req.Branches) == 0 {
			errMsg = "Name at least one branch it may push."
		} else {
			created, errMsg = s.mintSettingsToken(r, user, req)
		}
	}
	d, ok := s.settingsTokensData(r.Context(), user, time.Now())
	if !ok {
		s.serverError(w, r, "ui settings tokens", errors.New("tokens unavailable"))
		return
	}
	if created == nil {
		if form.ExpiresDays == 0 {
			form.ExpiresDays = d.Form.ExpiresDays
		}
		d.Form = form
	}
	d.Created, d.Error = created, errMsg
	s.renderSettingsTokens(w, r, d)
}

// mintSettingsToken makes the token req asks for and returns it to show
// once, or the sentence to show under the form when it is refused.
func (s *Server) mintSettingsToken(r *http.Request, user *users.User, req ScopedTokenRequest) (*views.SettingsTokenCreated, string) {
	plain, tok, err := s.opts.ScopedTokens.Mint(r.Context(), user, req)
	var refusal *TokenRefusal
	switch {
	case err == nil:
		created := &views.SettingsTokenCreated{ID: tok.ID, Name: tok.Name, Token: plain}
		if base, berr := s.trustedBaseURL(r); berr == nil {
			created.Server = base
		} else {
			log.WarnContext(r.Context(), "ui token server URL", "err", berr)
		}
		return created, ""
	case errors.As(err, &refusal):
		return nil, refusalSentence(refusal.Msg)
	default:
		log.ErrorContext(r.Context(), "ui settings token create", "err", err)
		return nil, "Making the token failed. Try again."
	}
}

// handleSettingsTokenRevoke serves POST /settings/tokens/{id}/revoke, the
// confirm strip's button. Only the viewer's own tokens are revoked here
// (a repo admin revokes others' from the repo's settings); any other id
// just re-renders the section.
func (s *Server) handleSettingsTokenRevoke(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		s.redirectSettingsLogin(w, r)
		return
	}
	if s.opts.ScopedTokens == nil {
		http.NotFound(w, r)
		return
	}
	id := chi.URLParam(r, "id")
	failed := ""
	if toks, err := s.opts.ScopedTokens.Of(r.Context(), user.ULID); err == nil && slices.ContainsFunc(toks, func(t scopedtokens.Token) bool { return t.ID == id }) {
		var refusal *TokenRefusal
		if err := s.opts.ScopedTokens.Revoke(r.Context(), user, id); err != nil && !errors.As(err, &refusal) {
			log.ErrorContext(r.Context(), "ui settings token revoke", "token", id, "err", err)
			failed = id
		}
	}
	d, ok := s.settingsTokensData(r.Context(), user, time.Now())
	if !ok {
		s.serverError(w, r, "ui settings tokens", errors.New("tokens unavailable"))
		return
	}
	d.RevokeFailed = failed
	s.renderSettingsTokens(w, r, d)
}

// renderSettingsTokens answers a tokens POST: the section fragment for
// htmx, a redirect back to the section otherwise.
func (s *Server) renderSettingsTokens(w http.ResponseWriter, r *http.Request, d views.SettingsTokensData) {
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#"+tokensSection, http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.SettingsTokensFragment(d).Render(r.Context(), w)
}

// fillRepoTokens adds the Tokens section to a repo's settings for a viewer
// who manages access: every token that reaches the repo, with its maker.
// Best-effort: a read failure leaves it out.
func (s *Server) fillRepoTokens(ctx context.Context, data *views.RepoSettingsData, rec *registry.Repo, q url.Values) {
	if s.opts.ScopedTokens == nil || !data.CanManageAccess {
		return
	}
	toks, err := s.opts.ScopedTokens.OnRepo(ctx, rec.ID)
	if err != nil {
		log.WarnContext(ctx, "repo settings tokens", "repo", rec.QualifiedName(), "err", err)
		return
	}
	t := &views.RepoSettingsTokens{
		Rows:    s.tokenRows(ctx, toks, time.Now(), true),
		MakeURL: "/settings?" + url.Values{"token_repo": {rec.QualifiedName()}}.Encode() + "#" + tokensSection,
	}
	if q.Get("section") == tokensSection {
		t.Revoked = q.Get("revoked")
		if q.Get("err") != "" {
			t.Error = "Couldn't revoke that token. Try again."
		}
	}
	data.Tokens = t
}

// repoTokensRailItem is the repo page's Tokens line: how many tokens reach
// the repo and still work. Nothing to act on, so the dot stays gray.
func repoTokensRailItem(t *views.RepoSettingsTokens) views.SettingsRailItem {
	it := views.SettingsRailItem{Key: tokensSection, Label: "Tokens", Tone: views.ToneGray, Status: "No tokens"}
	live := 0
	for _, row := range t.Rows {
		if !row.Expired {
			live++
		}
	}
	switch {
	case live > 0:
		it.Status = strconv.Itoa(live) + " active"
	case len(t.Rows) > 0:
		it.Status = strconv.Itoa(len(t.Rows)) + " expired"
	}
	return it
}

// handleRepoTokenRevoke serves POST /{ns}/{name}/settings/tokens/{id}/revoke
// for the repo's admins: any token that reaches the repo, whoever made it.
// An id that does not reach this repo is refused like a failure, so the
// URL never revokes a token elsewhere.
func (s *Server) handleRepoTokenRevoke(w http.ResponseWriter, r *http.Request) {
	rec, viewer, ok := s.repoAccessManager(w, r)
	if !ok {
		return
	}
	q := url.Values{"section": {tokensSection}}
	id := chi.URLParam(r, "id")
	var tok *scopedtokens.Token
	if s.opts.ScopedTokens != nil {
		if toks, err := s.opts.ScopedTokens.OnRepo(r.Context(), rec.ID); err == nil {
			for i := range toks {
				if toks[i].ID == id {
					tok = &toks[i]
				}
			}
		}
	}
	if tok == nil {
		q.Set("err", "not_found")
	} else if err := s.opts.ScopedTokens.Revoke(r.Context(), viewer, id); err != nil {
		log.WarnContext(r.Context(), "repo settings token revoke", "repo", rec.QualifiedName(), "token", id, "err", err)
		q.Set("err", "failed")
	} else {
		q.Set("revoked", tok.Name)
	}
	s.redirectRepoSettingsTarget(w, r, rec, q.Encode(), tokensSection)
}
