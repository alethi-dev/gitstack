package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// An internal error that is review data the server cannot reach answers
// 503 review_storage_unavailable with the retry message; any other stays
// the generic 500.
func TestWriteInternalErrReviewStorageUnavailable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err        error
		wantStatus int
		wantCode   string
		wantMsg    string
	}{
		{fmt.Errorf("load R1: %w", store.ErrUnavailable), http.StatusServiceUnavailable, "review_storage_unavailable", "review storage is unavailable, try again"},
		{errors.New("git exploded"), http.StatusInternalServerError, "review_load", "internal error"},
	} {
		rec := httptest.NewRecorder()
		writeInternalErr(t.Context(), rec, "review_load", tc.err)
		var body struct {
			Error struct{ Code, Message string }
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if rec.Code != tc.wantStatus || body.Error.Code != tc.wantCode || body.Error.Message != tc.wantMsg {
			t.Errorf("writeInternalErr(%v) = %d %+v, want %d %s %q", tc.err, rec.Code, body.Error, tc.wantStatus, tc.wantCode, tc.wantMsg)
		}
	}
}

// A stack operation refused for review storage (the git side's
// CodeReviewStorageUnavailable, or a landing refusal whose message carries
// the outage) answers the same 503; it is store.ErrUnavailable across the
// boundary.
func TestWriteLandErrReviewStorageUnavailable(t *testing.T) {
	t.Parallel()
	se := &gitserver.StackError{Status: 503, Code: gitserver.CodeReviewStorageUnavailable, Message: "load R1: " + store.ErrUnavailable.Error()}
	if !errors.Is(se, store.ErrUnavailable) {
		t.Error("a review_storage_unavailable StackError is not store.ErrUnavailable")
	}
	if errors.Is(&gitserver.StackError{Status: 500, Code: "review_store"}, store.ErrUnavailable) {
		t.Error("any StackError is store.ErrUnavailable")
	}
	for _, err := range []error{se, &gitserver.StackError{Status: 500, Code: "land_apply", Message: "apply: " + store.ErrUnavailable.Error()}} {
		rec := httptest.NewRecorder()
		writeStackErr(t.Context(), rec, "land", err)
		var body struct {
			Error struct{ Code string }
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if rec.Code != http.StatusServiceUnavailable || body.Error.Code != "review_storage_unavailable" {
			t.Errorf("writeStackErr(%v) = %d %s, want 503 review_storage_unavailable", err, rec.Code, body.Error.Code)
		}
	}
}

// An API commit whose push pre-receive refuses for review storage answers
// the 503 the error codes doc promises, with Retry-After, not a 409.
func TestRepoCommitReviewStorageUnavailable(t *testing.T) {
	f := newCommitsFixture(t)
	status, out := f.post(t, aliceToken, map[string]any{
		"branch": "fix", "base": f.main, "message": "fix: a", "new_review": true, "title": "fix a",
		"files": []map[string]any{textFile("src/a.go", "package a\n\nfunc A() {}\n")},
	})
	if status != 200 {
		t.Fatalf("first commit: %d %v", status, out)
	}
	tip, _ := out["commit"].(string)
	release := store.UseChooser(func(context.Context, store.Repo) (store.Backend, error) { return nil, store.ErrUnavailable })
	defer release()
	raw, _ := json.Marshal(map[string]any{
		"branch": "fix", "base": tip, "message": "fix: b",
		"files": []map[string]any{textFile("src/a.go", "package a\n\nfunc B() {}\n")},
	})
	res := doAuthPOST(t, f.ts, "/api/v1/repos/alice/site/commits", string(raw), aliceToken)
	defer res.Body.Close()
	var body struct {
		Error struct{ Code string }
	}
	_ = json.NewDecoder(res.Body).Decode(&body)
	if res.StatusCode != http.StatusServiceUnavailable || body.Error.Code != "review_storage_unavailable" || res.Header.Get("Retry-After") == "" {
		t.Fatalf("commit with review storage down = %d %s (Retry-After %q), want 503 review_storage_unavailable", res.StatusCode, body.Error.Code, res.Header.Get("Retry-After"))
	}
}
