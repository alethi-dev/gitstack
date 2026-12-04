package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

var updateGolden = flag.Bool("update", false, "rewrite testdata golden files")

// TestCharacterizeReviewListGETs pins the read-only review list endpoints
// (filtered review lists, recent landings, the repo list's open-review
// count) over a fixture repo with reviews in every status, field for field.
// Regenerate testdata/review_lists.json with -update only for an intended
// change to the payloads.
func TestCharacterizeReviewListGETs(t *testing.T) {
	t.Parallel()
	ts, srv := newTestServer(t)
	fx := reviewfixture.Build(t, srv.cfg.RepoRoot)
	rec := fx.Rec
	tester, ok := srv.users.ByHandle(context.Background(), "tester")
	if !ok {
		t.Fatal("no tester user")
	}
	rec.OwnerULID = tester.ULID
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	get := func(path string) any {
		t.Helper()
		res := authedGet(t, ts.URL+path)
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatalf("GET %s = %d, not JSON: %s", path, res.StatusCode, body)
		}
		return map[string]any{"status": res.StatusCode, "body": v}
	}
	for _, q := range []string{"", "?status=open", "?status=landed", "?branch=stack", "?author=" + reviewfixture.Writer, "?status=abandoned"} {
		got["reviews"+q] = get("/api/v1/repos/acme/site/reviews" + q)
	}
	var repos []struct {
		QualifiedName   string `json:"qualified_name"`
		DefaultBranch   string `json:"default_branch"`
		MainSHA         string `json:"main_sha"`
		OpenReviewCount int    `json:"open_review_count"`
	}
	res := authedGet(t, ts.URL+"/api/v1/repos")
	if err := json.NewDecoder(res.Body).Decode(&repos); err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	got["repos"] = repos

	body, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	body = append(body, '\n')
	path := filepath.Join("testdata", "review_lists.json")
	if *updateGolden {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, body, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with -update to create it): %v", err)
	}
	if !bytes.Equal(body, want) {
		t.Errorf("review list payloads differ from golden; got:\n%s", body)
	}
}
