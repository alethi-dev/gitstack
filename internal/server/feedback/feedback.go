// Package feedback owns site-level bug reports and feature requests.
package feedback

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
)

const (
	MaxTitleLen       = 140
	MaxDetailsLen     = 4000
	MaxResponseLen    = 4000
	MaxPageLen        = 300
	MaxScreenshotSize = 2 * 1024 * 1024
)

// Caps on the debug context stored with a report. Real User-Agents run 100
// to 200 characters; build IDs and gs versions are far shorter.
const (
	MaxUserAgentLen = 512
	maxVersionLen   = 64
)

type Kind string

const (
	KindFeature Kind = "feature"
	KindBug     Kind = "bug"
)

// Feedback status is orthogonal to the archive (soft-delete) state: an item
// can be open or resolved independently of whether it has been archived.
const (
	StatusOpen     = "open"
	StatusResolved = "resolved"
)

// Visibility decides who can see an item. A public item is listed on the
// feedback board, where other signed-in users can upvote it; a private item
// is visible only to its author and the GitStack team. Feature requests are
// always public; a bug report is either, as its author chooses.
const (
	VisibilityPublic  = "public"
	VisibilityPrivate = "private"
)

var (
	ErrInvalidKind           = errors.New("invalid feedback kind")
	ErrInvalidStatus         = errors.New("invalid feedback status")
	ErrInvalidVisibility     = errors.New("invalid feedback visibility")
	ErrTitleRequired         = errors.New("feedback title required")
	ErrTitleTooLong          = errors.New("feedback title too long")
	ErrDetailsTooLong        = errors.New("feedback details too long")
	ErrNotFound              = errors.New("feedback item not found")
	ErrVoterRequired         = errors.New("feedback voter required")
	ErrPublicVotesOnly       = errors.New("only public feedback can be upvoted")
	ErrScreenshotTooLarge    = errors.New("feedback screenshot too large")
	ErrUnsupportedScreenshot = errors.New("unsupported feedback screenshot type")
	ErrResponseRequired      = errors.New("feedback response required")
	ErrResponseTooLong       = errors.New("feedback response too long")
	ErrResponderRequired     = errors.New("feedback responder required")
)

// Item is the canonical stored record. AuthorULID and VoterULIDs are never
// rendered on the public board; they exist to make submissions auditable and
// votes idempotent.
type Item struct {
	ID         string
	Kind       Kind
	Title      string
	Details    string
	CreatedAt  string
	AuthorULID string
	Screenshot string
	// Page is the in-app path the report was filed from ("" when unknown).
	Page string
	// Build is the server build the report was filed against
	// (buildinfo.Version), UserAgent the reporter's browser, and GSVersion
	// the gs version their devices last reported. Each is "" when unknown
	// (and on reports filed before they were recorded).
	Build         string
	UserAgent     string
	GSVersion     string
	Response      string
	RespondedAt   string
	ResponderULID string
	// Status is the open/resolved lifecycle state ("open" or "resolved").
	Status string
	// Visibility is VisibilityPublic or VisibilityPrivate.
	Visibility string
	// ArchivedAt is the RFC3339 archive timestamp, or "" when the item is
	// active (not archived). Archive is a recoverable soft-delete.
	ArchivedAt string
	VoterULIDs []string
}

func (i Item) VoteCount() int {
	return len(i.VoterULIDs)
}

// IsPublic reports whether the item is listed on the public feedback board.
func (i Item) IsPublic() bool {
	return i.Visibility == VisibilityPublic
}

// DeletableBy reports whether userULID may delete the item: its author can
// take back what they sent, and admins can remove anything. Deleting is
// permanent (Store.Delete), unlike the admin-only Archive.
func (i Item) DeletableBy(userULID string, admin bool) bool {
	if admin {
		return true
	}
	return userULID != "" && i.AuthorULID == userULID
}

type ScreenshotInput struct {
	MIME  string
	Bytes []byte
}

type CreateInput struct {
	Kind       Kind
	Title      string
	Details    string
	AuthorULID string
	Page       string
	// Build, UserAgent and GSVersion are the debug context stored with the
	// report (see Item); the server fills them, never the form.
	Build     string
	UserAgent string
	GSVersion string
	// DetailsExtra is the dialog's optional second answer ("What did you
	// expect?" for a bug, "What would make it easier?" for a feature). It
	// has no column of its own: ComposeDetails appends it to Details as a
	// labeled trailing paragraph, and the MaxDetailsLen limit applies to
	// the composed text.
	DetailsExtra string
	// Visibility is the author's choice for a bug report ("" means
	// private). Feature requests are always stored public, whatever this
	// says.
	Visibility string
	Screenshot *ScreenshotInput
}

type RespondInput struct {
	Response      string
	ResponderULID string
}

type Store interface {
	List(ctx context.Context) []Item
	ListArchived(ctx context.Context) []Item
	Get(ctx context.Context, id string) (Item, bool)
	Create(ctx context.Context, in CreateInput) (Item, error)
	Upvote(ctx context.Context, id, userULID string) (Item, error)
	// Unvote takes userULID's vote back. Idempotent: removing a vote that
	// was never cast succeeds. Private items refuse it like Upvote does.
	Unvote(ctx context.Context, id, userULID string) (Item, error)
	Respond(ctx context.Context, id string, in RespondInput) (Item, error)
	SetStatus(ctx context.Context, id, status string) error
	Archive(ctx context.Context, id string) error
	Restore(ctx context.Context, id string) error
	Delete(ctx context.Context, id string) error
	// Screenshot returns the stored screenshot bytes and MIME type for an
	// item. Returns ErrNotFound when the item does not exist or has no
	// screenshot.
	Screenshot(ctx context.Context, id string) (mime string, body []byte, err error)
}

// ScreenshotMIME maps a stored screenshot filename back to its MIME type
// (the inverse of ScreenshotExt). Returns "" for unknown extensions.
func ScreenshotMIME(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return "image/png"
	case ".jpg":
		return "image/jpeg"
	case ".webp":
		return "image/webp"
	case ".gif":
		return "image/gif"
	default:
		return ""
	}
}

func NormalizeKind(raw string) (Kind, error) {
	switch Kind(strings.ToLower(strings.TrimSpace(raw))) {
	case KindFeature:
		return KindFeature, nil
	case KindBug:
		return KindBug, nil
	default:
		return "", ErrInvalidKind
	}
}

func NormalizeStatus(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case StatusOpen:
		return StatusOpen, nil
	case StatusResolved:
		return StatusResolved, nil
	default:
		return "", ErrInvalidStatus
	}
}

// ComposeDetails folds the optional second answer into the details text as
// a trailing paragraph labeled with the question it answers, so the stored
// details read on their own in the board, settings, and admin views:
//
//	CI went green but Land is still greyed out.
//
//	Expected: Land becomes available as soon as checks pass.
//
// Either part may be empty; both are trimmed.
func ComposeDetails(kind Kind, details, extra string) string {
	details = strings.TrimSpace(details)
	extra = strings.TrimSpace(extra)
	if extra == "" {
		return details
	}
	label := "Would make it easier: "
	if kind == KindBug {
		label = "Expected: "
	}
	if details == "" {
		return label + extra
	}
	return details + "\n\n" + label + extra
}

// NormalizeVisibility resolves the stored visibility for an item of kind.
// Features are always public. A bug is public or private as asked, and
// private when nothing was asked, the same as every bug filed before
// visibility was a choice.
func NormalizeVisibility(kind Kind, raw string) (string, error) {
	if kind == KindFeature {
		return VisibilityPublic, nil
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case VisibilityPublic:
		return VisibilityPublic, nil
	case VisibilityPrivate, "":
		return VisibilityPrivate, nil
	default:
		return "", ErrInvalidVisibility
	}
}

func ValidateScreenshot(s ScreenshotInput) error {
	if len(s.Bytes) == 0 {
		return nil
	}
	if len(s.Bytes) > MaxScreenshotSize {
		return ErrScreenshotTooLarge
	}
	if ScreenshotExt(s.MIME) == "" {
		return ErrUnsupportedScreenshot
	}
	return nil
}

func ScreenshotExt(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/webp":
		return ".webp"
	case "image/gif":
		return ".gif"
	default:
		return ""
	}
}

func normalizeRespondInput(in RespondInput) (RespondInput, error) {
	response := strings.TrimSpace(in.Response)
	if response == "" {
		return RespondInput{}, ErrResponseRequired
	}
	if len(response) > MaxResponseLen {
		return RespondInput{}, ErrResponseTooLong
	}
	responder := strings.TrimSpace(in.ResponderULID)
	if responder == "" {
		return RespondInput{}, ErrResponderRequired
	}
	in.Response = response
	in.ResponderULID = responder
	return in, nil
}

func normalizeCreateInput(in CreateInput) (CreateInput, error) {
	kind, err := NormalizeKind(string(in.Kind))
	if err != nil {
		return CreateInput{}, err
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return CreateInput{}, ErrTitleRequired
	}
	if len(title) > MaxTitleLen {
		return CreateInput{}, ErrTitleTooLong
	}
	details := ComposeDetails(kind, in.Details, in.DetailsExtra)
	if len(details) > MaxDetailsLen {
		return CreateInput{}, ErrDetailsTooLong
	}
	visibility, err := NormalizeVisibility(kind, in.Visibility)
	if err != nil {
		return CreateInput{}, err
	}
	if in.Screenshot != nil {
		if err := ValidateScreenshot(*in.Screenshot); err != nil {
			return CreateInput{}, err
		}
	}
	in.Kind = kind
	in.Title = title
	in.Details = details
	in.DetailsExtra = ""
	in.Visibility = visibility
	in.AuthorULID = strings.TrimSpace(in.AuthorULID)
	in.Page = normalizePage(in.Page)
	in.Build = normalizeLine(in.Build, maxVersionLen)
	in.UserAgent = normalizeLine(in.UserAgent, MaxUserAgentLen)
	in.GSVersion = normalizeLine(in.GSVersion, maxVersionLen)
	return in, nil
}

// normalizeLine trims a free-form context value to one capped line; a value
// spanning lines is dropped rather than guessed at.
func normalizeLine(raw string, limit int) string {
	v := strings.TrimSpace(raw)
	if strings.ContainsAny(v, "\r\n") {
		return ""
	}
	if len(v) > limit {
		v = v[:limit]
	}
	return v
}

// normalizePage keeps only plausible in-app paths: rooted, single-line,
// length-capped. Anything else (cross-site referers, junk) becomes "".
func normalizePage(raw string) string {
	page := strings.TrimSpace(raw)
	if page == "" || !strings.HasPrefix(page, "/") || strings.HasPrefix(page, "//") {
		return ""
	}
	if strings.ContainsAny(page, "\r\n") {
		return ""
	}
	if len(page) > MaxPageLen {
		page = page[:MaxPageLen]
	}
	return page
}
