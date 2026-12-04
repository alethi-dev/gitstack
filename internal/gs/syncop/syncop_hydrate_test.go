package syncop

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// TestEnsureHydratedSaysWhenReviewStorageIsDown pins what a fresh checkout
// does while the server's review storage is down: the branch may have a
// stack the server cannot show, so hydration returns the error, worded for
// a person, instead of letting the command carry on as if there were no
// stack. Any other failure still soft-fails.
func TestEnsureHydratedSaysWhenReviewStorageIsDown(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr bool
	}{
		{"review storage unavailable", http.StatusServiceUnavailable,
			`{"error":{"code":"review_storage_unavailable","message":"review storage is unavailable, try again","request_id":"x"}}`, true},
		{"another server error", http.StatusInternalServerError,
			`{"error":{"code":"internal","message":"boom"}}`, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.status)
				_, _ = io.WriteString(w, c.body)
			}))
			defer ts.Close()
			wd, _ := initRealRepo(t, "add-auth")

			err := EnsureHydrated(context.Background(), &config.Config{Server: ts.URL}, "ns/repo", wd, io.Discard)
			if !c.wantErr {
				if err != nil {
					t.Fatalf("EnsureHydrated = %v, want nil (soft-fail)", err)
				}
				return
			}
			if !reviewclient.IsErrorCode(err, reviewclient.CodeReviewStorageUnavailable) {
				t.Fatalf("EnsureHydrated = %v, want the review storage error", err)
			}
			if got := err.Error(); got != reviewclient.ReviewStorageUnavailableMsg {
				t.Errorf("message = %q, want %q", got, reviewclient.ReviewStorageUnavailableMsg)
			}
			if _, lerr := manifest.Load(wd); !errors.Is(lerr, manifest.ErrNotFound) {
				t.Errorf("manifest after a failed hydration: %v, want none", lerr)
			}
		})
	}
}
