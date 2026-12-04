package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/reviewfixture"
)

// TestCharacterizeAdminRepoReads pins the operator's repo reads (the repo
// list, a repo's detail, the console's repo listings and the review
// audit) over the review fixture, a grant, a leftover owners file that
// grants nothing, and a registered repo the storage never held. Sizes
// differ by git version, so each is checked against its own measurement
// and pinned as a marker. Regenerate testdata/admin_repos.json with
// -update only for an intended change.
func TestCharacterizeAdminRepoReads(t *testing.T) {
	t.Parallel()
	checkGolden(t, "admin_repos.json", adminRepoReads(t), func(want, gotBody []byte) bool { return string(want) == string(gotBody) })
}

// adminRepoReads makes the reads TestCharacterizeAdminRepoReads pins and
// returns them by name.
func adminRepoReads(t *testing.T) map[string]any {
	srv, root := newAdminStateSrv(t)
	fx := reviewfixture.Build(t, root)
	gittest.WriteCommits(t, fx.Bare, gittest.Commit{Ref: "refs/heads/main", Parent: fx.Commits["main"],
		When: time.Date(2026, 5, 20, 12, 0, 0, 0, time.UTC), Message: "owners",
		Files: map[string]string{".gitstack/owners.toml": "owners = [\"bob\"]\nwriters = [\"" + reviewfixture.Writer + "\"]\nreaders = [\"ghost\"]\n"}})
	rec := fx.Rec
	if err := srv.repos.Create(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
	// The owners file above grants nothing; this row is the repo's access.
	if err := srv.users.Add(context.Background(), users.User{ULID: reviewfixture.Writer, Handle: "wren", CreatedAt: "2026-06-01T00:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.SetGrant(context.Background(), rec.Namespace, rec.Name, reviewfixture.Writer, registry.RoleWrite, ""); err != nil {
		t.Fatal(err)
	}
	if err := srv.repos.Create(context.Background(), registry.Repo{ID: repotest.ID("acme", "gone"), Namespace: "acme", Name: "gone", OwnerULID: reviewfixture.Owner,
		CreatedAt: "2026-06-10T00:00:00Z", Visibility: registry.VisibilityPrivate}); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)

	got := map[string]any{}
	for _, p := range []string{
		"/api/v1/admin/repos",
		"/api/v1/admin/repos/acme/site",
		"/api/v1/admin/review-audit",
		"/api/v1/admin/repos/acme/site/review-audit",
	} {
		res := doAuthGET(t, ts, p, adminToken)
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		var v any
		if err := json.Unmarshal(body, &v); err != nil {
			t.Fatalf("GET %s = %d, not JSON: %s", p, res.StatusCode, body)
		}
		got[p] = map[string]any{"status": res.StatusCode, "body": v}
	}
	detail := got["/api/v1/admin/repos/acme/site"].(map[string]any)["body"].(map[string]any)
	if n := int64(detail["disk_bytes"].(float64)); n == 0 {
		t.Errorf("detail disk_bytes = %d; want the storage's measurement", n)
	}
	detail["disk_bytes"] = "<measured>"

	listings, err := srv.AdminRepoListings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := range listings {
		if listings[i].Name == "site" {
			if want := srv.storageCounter().RepoBytesAt(context.Background(), "acme", "site"); listings[i].DiskBytes != want || want == 0 {
				t.Errorf("listing disk bytes = %d; want the storage measurement %d", listings[i].DiskBytes, want)
			}
		}
		listings[i].DiskBytes = -1
		// A registered repo the storage never held: its reviews read as
		// unknown.
		if listings[i].Name == "gone" && listings[i].ReviewsKnown {
			t.Error("listing of the repo the storage never held: its reviews are known")
		}
	}
	got["listings"] = listings
	return got
}
