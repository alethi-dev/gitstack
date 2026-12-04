package ops

import "testing"

// TestErrCodeWireValues pins the error codes the API sends. They are wire
// format: clients match on them and docs/api/error-codes.md lists them, and
// no other test spells them out literally, so a rename must fail here.
func TestErrCodeWireValues(t *testing.T) {
	cases := map[string]string{
		"body_too_large":           ErrCodeBodyTooLarge,
		"invalid_anchor":           ErrCodeInvalidAnchor,
		"invalid_comment_op":       ErrCodeInvalidCommentOp,
		"unknown_comment":          ErrCodeUnknownComment,
		"forbidden":                ErrCodeForbidden,
		"invalid_thread_op":        ErrCodeInvalidThreadOp,
		"unknown_thread":           ErrCodeUnknownThread,
		"reply_to_reply":           ErrCodeReplyToReply,
		"invalid_lgtm_op":          ErrCodeInvalidLGTMOp,
		"no_lgtm_to_withdraw":      ErrCodeNoLGTMToWithdraw,
		"not_review_author":        ErrCodeNotReviewAuthor,
		"addressee_no_active_lgtm": ErrCodeAddresseeNoActiveLGTM,
		"invalid_text":             ErrCodeInvalidText,
	}
	for want, got := range cases {
		if got != want {
			t.Errorf("got %q; want %q", got, want)
		}
	}
}
