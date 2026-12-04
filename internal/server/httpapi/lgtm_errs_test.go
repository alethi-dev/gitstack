package httpapi

import (
	"errors"
	"fmt"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/ops"
)

func TestCodeForLGTMErrMapsInvalidLGTMOp(t *testing.T) {
	t.Parallel()
	wrapped := fmt.Errorf("%w: foo", ops.ErrInvalidLGTMOp)
	if got := codeForLGTMErr(wrapped); got != ops.ErrCodeInvalidLGTMOp {
		t.Errorf("got %q; want %q", got, ops.ErrCodeInvalidLGTMOp)
	}
}

func TestCodeForLGTMErrMapsBodyTooLarge(t *testing.T) {
	t.Parallel()
	wrapped := fmt.Errorf("%w: too big", ops.ErrBodyTooLarge)
	if got := codeForLGTMErr(wrapped); got != ops.ErrCodeBodyTooLarge {
		t.Errorf("got %q; want %q", got, ops.ErrCodeBodyTooLarge)
	}
}

func TestCodeForLGTMErrFallback(t *testing.T) {
	t.Parallel()
	got := codeForLGTMErr(errors.New("random"))
	if got != ops.ErrCodeInvalidLGTMOp {
		t.Errorf("got %q; want fallback %q", got, ops.ErrCodeInvalidLGTMOp)
	}
}
