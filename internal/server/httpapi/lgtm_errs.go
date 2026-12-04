package httpapi

import (
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// codeForLGTMErr maps an LGTM or request_re_review validator error to its
// wire code: body_too_large is the only distinct one, anything else is
// invalid_lgtm_op.
func codeForLGTMErr(err error) string {
	if errors.Is(err, ops.ErrBodyTooLarge) {
		return ops.ErrCodeBodyTooLarge
	}
	return ops.ErrCodeInvalidLGTMOp
}
