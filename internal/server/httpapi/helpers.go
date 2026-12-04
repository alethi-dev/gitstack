package httpapi

import (
	"errors"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

// codeForCommentErr maps a kind-validator error to its wire code via
// errors.Is on the typed sentinels in ops.
func codeForCommentErr(err error) string {
	switch {
	case errors.Is(err, ops.ErrBodyTooLarge):
		return ops.ErrCodeBodyTooLarge
	case errors.Is(err, ops.ErrInvalidAnchor):
		return ops.ErrCodeInvalidAnchor
	}
	return ops.ErrCodeInvalidCommentOp
}
