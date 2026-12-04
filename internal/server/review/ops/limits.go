package ops

import "errors"

// MaxBodyBytes caps the per-comment body length. Picked at 64KB to comfortably
// cover any human-written review comment; agents emitting larger bodies should
// be attaching artifacts instead (out of scope for v1).
const MaxBodyBytes = 64 * 1024

// Typed sentinels emitted by kind validators. Handlers map them to wire codes
// via errors.Is rather than matching on error message prefixes. Adding a new
// validator means adding a new sentinel here and a new errors.Is branch in the
// handler — both are compiler-checked.
var (
	ErrBodyTooLarge     = errors.New("body too large")
	ErrInvalidCommentOp = errors.New("invalid comment op")
	ErrInvalidAnchor    = errors.New("invalid anchor")
	ErrInvalidThreadOp  = errors.New("invalid thread op")
	ErrInvalidLGTMOp    = errors.New("invalid lgtm op")
)

// Wire-format error codes shared between this package and the HTTP layer. Kept
// here so handlers don't drift from validator-emitted codes.
const (
	ErrCodeBodyTooLarge          = "body_too_large"
	ErrCodeInvalidAnchor         = "invalid_anchor"
	ErrCodeInvalidCommentOp      = "invalid_comment_op"
	ErrCodeUnknownComment        = "unknown_comment"
	ErrCodeForbidden             = "forbidden"
	ErrCodeInvalidThreadOp       = "invalid_thread_op"
	ErrCodeUnknownThread         = "unknown_thread"
	ErrCodeReplyToReply          = "reply_to_reply"
	ErrCodeInvalidLGTMOp         = "invalid_lgtm_op"
	ErrCodeNoLGTMToWithdraw      = "no_lgtm_to_withdraw"
	ErrCodeNotReviewAuthor       = "not_review_author"
	ErrCodeAddresseeNoActiveLGTM = "addressee_no_active_lgtm"
)
