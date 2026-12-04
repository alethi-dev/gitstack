package httpapi

import (
	"context"
	"errors"
	"net/http"
)

const statusClientClosedRequest = 499

func isRequestCanceled(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func writeClientClosed(w http.ResponseWriter) {
	writeErr(w, statusClientClosedRequest, "client_closed", "request canceled")
}
