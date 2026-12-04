package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// A git transport that failed before writing is answered with a status
// of its own: 404 for a repo gone, 503 with Retry-After for a busy repo
// or storage that did not answer. One that wrote already is left alone.
func TestWriteGitFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		wrote  bool
		status int
		body   string
	}{
		{name: "gone", err: gitserver.ErrRepoNotFound, status: http.StatusNotFound},
		{name: "busy", err: fmt.Errorf("%w: waited 30s", gitserver.ErrRepoBusy), status: http.StatusServiceUnavailable, body: "another push"},
		{name: "storage away", err: errors.New("refstore: connection refused"), status: http.StatusServiceUnavailable, body: "retry shortly"},
		{name: "after a write", err: gitserver.ErrRepoBusy, wrote: true, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			ww := &wroteWriter{ResponseWriter: rec}
			if tc.wrote {
				ww.Write([]byte("0000"))
			}
			writeGitFailure(ww, httptest.NewRequest("POST", "/x.git/git-receive-pack", nil), tc.err)
			if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.body) {
				t.Fatalf("status %d body %q; want %d with %q", rec.Code, rec.Body.String(), tc.status, tc.body)
			}
			if tc.status == http.StatusServiceUnavailable && rec.Header().Get("Retry-After") == "" {
				t.Fatal("no Retry-After on a 503")
			}
			if tc.wrote && rec.Body.String() != "0000" {
				t.Fatalf("a failure after a write added %q", rec.Body.String())
			}
		})
	}
}
