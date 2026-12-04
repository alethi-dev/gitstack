package server

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/buildinfo"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/ui/views"
)

const maxFeedbackRequestBytes = feedback.MaxScreenshotSize + 512*1024

func (s *Server) handleFeedbackPage(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.currentUser(r)
	if !ok {
		// Submitting feedback requires a session; send anonymous visitors to
		// sign in and return here.
		http.Redirect(w, r, "/login?next="+url.QueryEscape("/_feedback"), http.StatusFound)
		return
	}
	data := feedbackPanelData(feedbackForm{}, false, "")
	data.Context = s.feedbackContext(r, user, feedbackOpenedFrom(r))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.FeedbackPage(data, csrf).Render(r.Context(), w)
}

func (s *Server) handleFeedbackPanel(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		// Feedback is hidden when signed out; this guards the route itself.
		http.Error(w, "sign in to send feedback", http.StatusUnauthorized)
		return
	}
	data := feedbackPanelData(feedbackForm{}, false, "")
	data.Context = s.feedbackContext(r, user, feedbackOpenedFrom(r))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.FeedbackModal(data).Render(r.Context(), w)
}

func (s *Server) handleFeedbackCreate(w http.ResponseWriter, r *http.Request) {
	user, csrf, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in to send feedback", http.StatusUnauthorized)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxFeedbackRequestBytes)
	if err := parseFeedbackForm(r); err != nil {
		s.renderFeedbackCreateError(w, r, user, csrf, feedbackForm{}, "The report is too large.")
		return
	}

	form := feedbackForm{
		Kind:       r.FormValue("kind"),
		Title:      r.FormValue("title"),
		Details:    r.FormValue("details"),
		Extra:      r.FormValue("details_extra"),
		Visibility: r.FormValue("visibility"),
		Page:       r.FormValue("page_url"),
	}
	screenshot, err := feedbackScreenshotFromRequest(r)
	if err != nil {
		s.renderFeedbackCreateError(w, r, user, csrf, form, feedbackErrorMessage(err))
		return
	}

	in := feedback.CreateInput{
		Kind:         feedback.Kind(form.Kind),
		Title:        form.Title,
		Details:      form.Details,
		DetailsExtra: form.Extra,
		Visibility:   form.Visibility,
		Page:         cmp.Or(form.Page, feedbackPageFromRequest(r)),
		AuthorULID:   user.ULID,
		Screenshot:   screenshot,
		// The server records the debug context itself: its own build, the
		// browser the report came from, and the gs version the user's
		// devices last reported.
		Build:     buildinfo.Version,
		UserAgent: r.UserAgent(),
		GSVersion: s.opts.Devices.LatestClientVersion(r.Context(), user.ULID),
	}
	item, err := s.opts.Feedback.Create(r.Context(), in)
	if err != nil {
		s.renderFeedbackCreateError(w, r, user, csrf, form, feedbackErrorMessage(err))
		return
	}

	data := feedbackPanelData(feedbackForm{}, true, "")
	data.SubmittedKind = string(item.Kind)
	data.SubmittedPublic = item.IsPublic()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if isHTMX(r) {
		// The settings page's Feedback section listens for this and
		// re-fetches itself, so the new item shows up without a reload.
		w.Header().Set("HX-Trigger", "gs-feedback-created")
		_ = views.FeedbackPanel(data).Render(r.Context(), w)
		return
	}
	_ = views.FeedbackPage(data, csrf).Render(r.Context(), w)
}

// handleFeedbackBoard serves GET /_feedback/board, the public feedback board.
// Anyone can read it; ?kind=feature|bug filters it and ?sort=new orders it
// newest first (the default is most votes).
func (s *Server) handleFeedbackBoard(w http.ResponseWriter, r *http.Request) {
	user, csrf, _ := s.currentUser(r)
	q := r.URL.Query()
	data := s.feedbackBoardData(r.Context(), user, q.Get("kind"), q.Get("sort"), time.Now())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.FeedbackBoardPage(data, csrf).Render(r.Context(), w)
}

// feedbackBoardRedirect sends a pre-board URL (/_feedback/features,
// /_feedback/bugs) to the board filtered to that kind.
func feedbackBoardRedirect(kind feedback.Kind) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/_feedback/board?kind="+string(kind), http.StatusMovedPermanently)
	}
}

// handleSettingsFeedback serves GET /settings/feedback, the Feedback section
// of /settings as an htmx fragment. The section asks for it after the
// feedback dialog reports a new submission (HX-Trigger gs-feedback-created,
// set by handleFeedbackCreate), so the list picks the new item up in place.
// A plain browser GET is sent to the section on the full page.
func (s *Server) handleSettingsFeedback(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok || !isHTMX(r) {
		http.Redirect(w, r, "/settings#feedback", http.StatusFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.SettingsFeedbackFragment(s.settingsFeedbackData(r.Context(), user, time.Now())).Render(r.Context(), w)
}

// settingsFeedbackData is the Feedback section: the viewer's own items,
// newest first, each with its tracker stage.
func (s *Server) settingsFeedbackData(ctx context.Context, user *users.User, now time.Time) views.SettingsFeedbackData {
	var d views.SettingsFeedbackData
	for _, item := range s.myFeedback(ctx, user) {
		row := views.SettingsFeedbackItem{
			ID:       item.ID,
			Kind:     string(item.Kind),
			Title:    item.Title,
			Public:   item.IsPublic(),
			Votes:    item.VoteCount(),
			Stage:    feedbackStage(item),
			Response: strings.TrimSpace(item.Response),
		}
		if t, ok := parseSettingsTime(item.CreatedAt); ok {
			row.Sent = settingsDate(t, now)
		}
		if t, ok := parseSettingsTime(item.RespondedAt); ok {
			row.RespondedAt = settingsDate(t, now)
		}
		d.Items = append(d.Items, row)
	}
	d.Rail = feedbackRailItem(d)
	return d
}

// feedbackStage places an item on the Sent, Answered, Resolved tracker. The
// store knows only open and resolved; "answered" is DERIVED: still open, but
// GitStack has replied. No schema carries it.
func feedbackStage(item feedback.Item) string {
	switch {
	case item.Status == feedback.StatusResolved:
		return views.FeedbackResolved
	case strings.TrimSpace(item.Response) != "":
		return views.FeedbackAnswered
	default:
		return views.FeedbackSent
	}
}

// handleFeedbackScreenshot serves a stored feedback screenshot to its author
// and to admins only. That holds on public items too: the board shows the
// words, never the image, because a screenshot can carry more of the
// reporter's screen than they meant to publish. Everyone else gets the same
// 404 as a missing item.
func (s *Server) handleFeedbackScreenshot(w http.ResponseWriter, r *http.Request) {
	// An image's bytes are not markup for htmx to swap into the page.
	if DeflectHTMX(w, r) {
		return
	}
	id := chi.URLParam(r, "id")
	item, ok := s.opts.Feedback.Get(r.Context(), id)
	if !ok {
		http.NotFound(w, r)
		return
	}
	user, _, _ := s.currentUser(r)
	if user == nil || (!user.IsAdmin && item.AuthorULID != user.ULID) {
		http.NotFound(w, r)
		return
	}
	mime, body, err := s.opts.Feedback.Screenshot(r.Context(), id)
	if errors.Is(err, feedback.ErrNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		s.serverError(w, r, "screenshot unavailable", err)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Disposition", "inline; filename="+strconv.Quote(item.Screenshot))
	_, _ = w.Write(body)
}

// handleFeedbackUpvote serves POST /_feedback/{id}/upvote and
// handleFeedbackUnvote serves POST /_feedback/{id}/unvote: the board's vote
// button casts a vote, and pressing it again takes the vote back. Two routes
// rather than one toggle so each request says what it wants, and a double
// click cannot undo itself. Both answer with the board list, re-rendered
// under the filter and sort the form carried.
func (s *Server) handleFeedbackUpvote(w http.ResponseWriter, r *http.Request) {
	s.feedbackVote(w, r, true)
}

func (s *Server) handleFeedbackUnvote(w http.ResponseWriter, r *http.Request) {
	s.feedbackVote(w, r, false)
}

func (s *Server) feedbackVote(w http.ResponseWriter, r *http.Request, on bool) {
	user, _, ok := s.currentUser(r)
	errMsg := ""
	if !ok {
		errMsg = "Sign in to upvote feedback."
	} else {
		vote := s.opts.Feedback.Upvote
		if !on {
			vote = s.opts.Feedback.Unvote
		}
		if _, err := vote(r.Context(), chi.URLParam(r, "id"), user.ULID); err != nil {
			errMsg = feedbackErrorMessage(err)
		}
	}
	data := s.feedbackBoardData(r.Context(), user, r.FormValue("kind"), r.FormValue("sort"), time.Now())
	data.Error = errMsg
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.FeedbackBoardList(data).Render(r.Context(), w)
}

// handleFeedbackDelete serves POST /_feedback/{id}/delete, the Settings
// Feedback section's confirm step. Only the item's author (or an admin) may
// delete it, and the delete is permanent: votes cascade and the stored
// screenshot goes with the row. The response is the re-rendered section with
// its rail entry out of band. An item that is already gone just re-renders
// (it disappears from the list, as it would have anyway).
func (s *Server) handleFeedbackDelete(w http.ResponseWriter, r *http.Request) {
	user, _, ok := s.currentUser(r)
	if !ok {
		http.Error(w, "sign in to delete feedback", http.StatusUnauthorized)
		return
	}
	id := chi.URLParam(r, "id")
	if item, found := s.opts.Feedback.Get(r.Context(), id); found {
		if !item.DeletableBy(user.ULID, user.IsAdmin) {
			http.Error(w, "you can only delete your own feedback", http.StatusForbidden)
			return
		}
		err := s.opts.Feedback.Delete(r.Context(), id)
		if err != nil && !errors.Is(err, feedback.ErrNotFound) {
			s.serverError(w, r, "ui feedback delete", err, "id", id)
			return
		}
		if err == nil && item.AuthorULID != user.ULID {
			s.auditFeedback(r, user, "feedback.delete", id, map[string]any{"kind": item.Kind, "title": item.Title})
		}
	}
	if !isHTMX(r) {
		http.Redirect(w, r, "/settings#feedback", http.StatusSeeOther)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = views.SettingsFeedbackFragment(s.settingsFeedbackData(r.Context(), user, time.Now())).Render(r.Context(), w)
}

func (s *Server) renderFeedbackCreateError(w http.ResponseWriter, r *http.Request, user *users.User, csrf string, form feedbackForm, msg string) {
	data := feedbackPanelData(form, false, msg)
	data.Context = s.feedbackContext(r, user, form.Page)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if isHTMX(r) {
		_ = views.FeedbackPanel(data).Render(r.Context(), w)
		return
	}
	w.WriteHeader(http.StatusBadRequest)
	_ = views.FeedbackPage(data, csrf).Render(r.Context(), w)
}

// feedbackForm is what the dialog posted, echoed back into the form when a
// submission is refused so nothing the user typed is lost.
type feedbackForm struct {
	Kind, Title, Details, Extra, Visibility string
	// Page is the page the dialog was opened from (the page_url field).
	Page string
}

func feedbackPanelData(form feedbackForm, submitted bool, errMsg string) views.FeedbackPanelData {
	if form.Kind == "" {
		form.Kind = string(feedback.KindFeature)
	}
	return views.FeedbackPanelData{
		Submitted:      submitted,
		Error:          errMsg,
		FormKind:       form.Kind,
		FormTitle:      form.Title,
		FormDetails:    form.Details,
		FormExtra:      form.Extra,
		FormVisibility: form.Visibility,
	}
}

// feedbackBoardData builds the board: public items only, counted per kind,
// filtered to kind ("feature", "bug", anything else is All), and sorted by
// sort ("new" is newest first; anything else is most votes, ties newest
// first).
func (s *Server) feedbackBoardData(ctx context.Context, user *users.User, kind, sortBy string, now time.Time) views.FeedbackBoardData {
	data := views.FeedbackBoardData{Sort: "votes", IsSignedIn: user != nil}
	if k, err := feedback.NormalizeKind(kind); err == nil {
		data.Kind = string(k)
	}
	if sortBy == "new" {
		data.Sort = "new"
	}
	items := s.opts.Feedback.List(ctx)
	sort.SliceStable(items, func(i, j int) bool {
		if data.Sort == "votes" && items[i].VoteCount() != items[j].VoteCount() {
			return items[i].VoteCount() > items[j].VoteCount()
		}
		if items[i].CreatedAt != items[j].CreatedAt {
			return items[i].CreatedAt > items[j].CreatedAt
		}
		return items[i].ID > items[j].ID
	})
	for _, item := range items {
		if !item.IsPublic() {
			continue
		}
		data.All++
		if item.Kind == feedback.KindBug {
			data.Bugs++
		} else {
			data.Features++
		}
		if data.Kind != "" && string(item.Kind) != data.Kind {
			continue
		}
		data.Items = append(data.Items, feedbackBoardItem(user, item, now))
	}
	return data
}

// myFeedback is user's own feedback items, newest first.
func (s *Server) myFeedback(ctx context.Context, user *users.User) []feedback.Item {
	if user == nil {
		return nil
	}
	items := s.opts.Feedback.List(ctx)
	sort.Slice(items, func(i, j int) bool {
		if items[i].CreatedAt == items[j].CreatedAt {
			return items[i].ID > items[j].ID
		}
		return items[i].CreatedAt > items[j].CreatedAt
	})
	out := items[:0]
	for _, item := range items {
		if item.AuthorULID == user.ULID {
			out = append(out, item)
		}
	}
	return out
}

func feedbackBoardItem(user *users.User, item feedback.Item, now time.Time) views.FeedbackItem {
	row := views.FeedbackItem{
		ID:        item.ID,
		Kind:      string(item.Kind),
		Title:     item.Title,
		Details:   item.Details,
		VoteCount: item.VoteCount(),
		Stage:     feedbackStage(item),
		Response:  strings.TrimSpace(item.Response),
	}
	if user != nil {
		row.Mine = item.AuthorULID == user.ULID
		row.UserVoted = slices.Contains(item.VoterULIDs, user.ULID)
	}
	if t, ok := parseSettingsTime(item.CreatedAt); ok {
		row.Sent = settingsDate(t, now)
	}
	if t, ok := parseSettingsTime(item.RespondedAt); ok {
		row.RespondedAt = settingsDate(t, now)
	}
	return row
}

// feedbackOpenedFrom is the in-app path the dialog is being opened from:
// htmx names the page in HX-Current-URL when it fetches the panel; a full
// page load of /_feedback falls back to its Referer.
func feedbackOpenedFrom(r *http.Request) string {
	if u, err := url.Parse(r.Header.Get("HX-Current-URL")); err == nil && u.Path != "" {
		return u.Path
	}
	return feedbackPageFromRequest(r)
}

// feedbackContext is the debug context the dialog lists under "Sent with
// your report": what the server will store when the report is submitted.
func (s *Server) feedbackContext(r *http.Request, user *users.User, page string) views.FeedbackContext {
	c := views.FeedbackContext{
		Build:   buildinfo.Version,
		Page:    page,
		Browser: browserLabel(r.UserAgent()),
	}
	if user != nil {
		c.GSVersion = s.opts.Devices.LatestClientVersion(r.Context(), user.ULID)
	}
	return c
}

// feedbackPageFromRequest derives the in-app path the report was filed
// from when the form carries none. The modal posts via htmx, so Referer
// carries the page the user was on; feedback.normalizePage drops anything
// that is not a rooted path.
func feedbackPageFromRequest(r *http.Request) string {
	ref := r.Header.Get("Referer")
	if ref == "" {
		return ""
	}
	u, err := url.Parse(ref)
	if err != nil {
		return ""
	}
	return u.Path
}

func parseFeedbackForm(r *http.Request) error {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/") {
		return r.ParseMultipartForm(feedback.MaxScreenshotSize)
	}
	return r.ParseForm()
}

func feedbackScreenshotFromRequest(r *http.Request) (*feedback.ScreenshotInput, error) {
	if data := strings.TrimSpace(r.FormValue("screenshot_data")); data != "" {
		return screenshotFromDataURL(data)
	}
	file, _, err := r.FormFile("screenshot_file")
	if err != nil {
		if errors.Is(err, http.ErrMissingFile) || errors.Is(err, http.ErrNotMultipart) {
			return nil, nil
		}
		return nil, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, feedback.MaxScreenshotSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > feedback.MaxScreenshotSize {
		return nil, feedback.ErrScreenshotTooLarge
	}
	if len(body) == 0 {
		return nil, nil
	}
	mime := detectFeedbackImageMIME(body)
	if feedback.ScreenshotExt(mime) == "" {
		return nil, feedback.ErrUnsupportedScreenshot
	}
	return &feedback.ScreenshotInput{MIME: mime, Bytes: body}, nil
}

func screenshotFromDataURL(data string) (*feedback.ScreenshotInput, error) {
	comma := strings.IndexByte(data, ',')
	if comma < 0 {
		return nil, feedback.ErrUnsupportedScreenshot
	}
	meta := strings.ToLower(data[:comma])
	if !strings.HasPrefix(meta, "data:image/") || !strings.Contains(meta, ";base64") {
		return nil, feedback.ErrUnsupportedScreenshot
	}
	mime := strings.TrimPrefix(strings.TrimSuffix(meta, ";base64"), "data:")
	if feedback.ScreenshotExt(mime) == "" {
		return nil, feedback.ErrUnsupportedScreenshot
	}
	encoded := data[comma+1:]
	if len(encoded) > ((feedback.MaxScreenshotSize+2)/3)*4+8 {
		return nil, feedback.ErrScreenshotTooLarge
	}
	body, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid screenshot data", feedback.ErrUnsupportedScreenshot)
	}
	if len(body) > feedback.MaxScreenshotSize {
		return nil, feedback.ErrScreenshotTooLarge
	}
	if detected := detectFeedbackImageMIME(body); feedback.ScreenshotExt(detected) != "" {
		mime = detected
	}
	return &feedback.ScreenshotInput{MIME: mime, Bytes: body}, nil
}

func detectFeedbackImageMIME(body []byte) string {
	if len(body) >= 12 &&
		string(body[0:4]) == "RIFF" &&
		string(body[8:12]) == "WEBP" {
		return "image/webp"
	}
	return http.DetectContentType(body)
}

func feedbackErrorMessage(err error) string {
	switch {
	case errors.Is(err, feedback.ErrInvalidKind):
		return "Choose feature or bug."
	case errors.Is(err, feedback.ErrTitleRequired):
		return "Add a short title."
	case errors.Is(err, feedback.ErrTitleTooLong):
		return "Keep the title under 140 characters."
	case errors.Is(err, feedback.ErrDetailsTooLong):
		return "Keep your answers under 4000 characters in total."
	case errors.Is(err, feedback.ErrInvalidVisibility):
		return "Choose who can see this report."
	case errors.Is(err, feedback.ErrScreenshotTooLarge):
		return "Screenshots must be 2 MB or smaller."
	case errors.Is(err, feedback.ErrUnsupportedScreenshot):
		return "Attach a PNG, JPEG, WebP, or GIF screenshot."
	case errors.Is(err, feedback.ErrPublicVotesOnly):
		return "Only public feedback can be upvoted."
	case errors.Is(err, feedback.ErrNotFound):
		return "That feedback was not found."
	case errors.Is(err, feedback.ErrVoterRequired):
		return "Sign in to upvote feedback."
	default:
		return "Feedback could not be saved."
	}
}

func isHTMX(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("HX-Request"), "true")
}
