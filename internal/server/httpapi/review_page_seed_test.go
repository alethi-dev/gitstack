package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// TestReviewPageSeedsAPIAggregate pins the review page's seeded aggregate to
// the JSON API's: the action-panel island primes the shared store with the
// page's initialAggregate + initialAggregateEtag and revalidates on the SSE
// hello, so a seeded ETag that differs from the API's turns every page load
// into a full refetch, and a matching ETag over a different body would pin
// the islands to stale capabilities.
func TestReviewPageSeedsAPIAggregate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		checks bool
	}{
		{name: "checks required", checks: true},
		{name: "no checks policy", checks: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, srv, checks, _ := newAutomergeServer(t)
			if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
				Users: srv.users, Repos: srv.repos, RepoRoot: srv.cfg.RepoRoot,
				Sessions: srv.sessions, Devices: srv.devices, Bus: events.New(),
				Feedback:        feedback.NewPostgresStore(dbtest.Open(t)),
				Issues:          checks,
				ReviewAggregate: srv.LiveReviewAggregate,
			}); err != nil {
				t.Fatal(err)
			}
			mustCreateRepo(t, srv, "tester", "demo")
			bare := registeredBare(t, srv, "tester", "demo")
			base, _, _, _ := seedTwoCommits(t, bare)
			if tc.checks {
				requireChecksForRepo(t, srv, "tester", "demo")
				base = commitChecksPolicy(t, bare, base, `["build"]`)
			}
			tip := commitFile(t, bare, base, "feature.txt", "feature\n")
			mustUpdateRef(t, bare, "refs/heads/main", base)
			mustUpdateRef(t, bare, "refs/heads/feat", tip)
			tester, _ := srv.users.ByHandle(context.Background(), "tester")
			rev := openReviewWithPatchsetTree(t, bare, "R1", "feat", 1, base, tip)
			rev.AuthorULID = tester.ULID
			if _, err := storetest.SaveReview(context.Background(), bare, rev, ""); err != nil {
				t.Fatal(err)
			}
			writeTestManifest(t, bare, "feat", tip, "R1")
			if tc.checks {
				if err := checks.UpsertCheck(context.Background(), githubinbound.Check{
					Namespace: "tester", Name: "demo", CommitSHA: tip, CheckName: "build",
					Kind: "check_run", Status: "in_progress", UpdatedAt: "2026-07-18T10:00:00Z",
				}); err != nil {
					t.Fatal(err)
				}
				requestedResult(t, srv, "tester", "demo", tip, "build", outcomeOf(""))
			}

			srv.sessions.Put(context.Background(), "sess-tester", sessions.Session{
				UserULID: tester.ULID, CSRFToken: "csrf", ExpiresAt: time.Now().Add(time.Hour),
			})
			req, _ := http.NewRequest(http.MethodGet, ts.URL+"/tester/demo/reviews/R1/1", nil)
			req.AddCookie(&http.Cookie{Name: sessions.CookieName, Value: "sess-tester"})
			page, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			html, _ := io.ReadAll(page.Body)
			page.Body.Close()
			if page.StatusCode != http.StatusOK {
				t.Fatalf("page status = %d: %s", page.StatusCode, html)
			}
			props := actionPanelProps(t, string(html))
			if props.InitialAggregateEtag == "" {
				t.Fatal("page seeded no aggregate ETag")
			}
			// All three islands build the same aggregate resource, branch
			// topic included.
			for _, id := range []string{"rs-1", "dv-1"} {
				if got := widgetBranch(t, string(html), id); got != "feat" {
					t.Fatalf("%s branch prop = %q; want feat", id, got)
				}
			}

			// The islands' own GET: same review, patchset, and viewer.
			apiURL := ts.URL + "/api/v1/repos/tester/demo/reviews/R1?view_patchset=1"
			full := authedGet(t, apiURL)
			apiBody, _ := io.ReadAll(full.Body)
			full.Body.Close()
			// Compression weakens the header (W/); the strong seed is the same
			// validator, which is what the revalidation below proves.
			if got := strings.TrimPrefix(full.Header.Get("ETag"), "W/"); got != props.InitialAggregateEtag {
				t.Fatalf("seeded ETag %s != API ETag %s", props.InitialAggregateEtag, got)
			}
			var apiAgg, seededAgg any
			if err := json.Unmarshal(apiBody, &apiAgg); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(props.InitialAggregate, &seededAgg); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(apiAgg, seededAgg) {
				t.Fatalf("seeded aggregate differs from the API body\nseeded: %s\napi:    %s", props.InitialAggregate, apiBody)
			}
			if tc.checks {
				caps := apiAgg.(map[string]any)["capabilities"].(map[string]any)
				if caps["can_land"] != false || caps["land_blocked_by"] != "checks_pending" {
					t.Fatalf("seeded capabilities lack the live checks gate: %v", caps)
				}
				// The bar counts from the aggregate's checks summary, the
				// same read that gates can_land.
				checks, _ := apiAgg.(map[string]any)["checks"].(map[string]any)
				required, _ := checks["required"].([]any)
				if checks["state"] != "pending" || len(required) != 1 || required[0].(map[string]any)["state"] != "running" {
					t.Fatalf("checks summary = %v; want one running required check", checks)
				}
			}

			revalidate := authedGetWithETag(t, apiURL, props.InitialAggregateEtag)
			revalidate.Body.Close()
			if revalidate.StatusCode != http.StatusNotModified {
				t.Fatalf("revalidation with the seeded ETag = %d; want 304", revalidate.StatusCode)
			}

			if tc.checks {
				// A live-state change must still move the ETag past the seed.
				if err := checks.UpsertCheck(context.Background(), githubinbound.Check{
					Namespace: "tester", Name: "demo", CommitSHA: tip, CheckName: "build",
					Kind: "check_run", Status: "completed", Conclusion: "success", UpdatedAt: "2026-07-18T10:01:00Z",
				}); err != nil {
					t.Fatal(err)
				}
				requestedResult(t, srv, "tester", "demo", tip, "build", outcomeOf("success"))
				changed := authedGetWithETag(t, apiURL, props.InitialAggregateEtag)
				if changed.StatusCode != http.StatusOK {
					changed.Body.Close()
					t.Fatalf("revalidation after checks passed = %d; want 200", changed.StatusCode)
				}
				assertCanLand(t, changed, true, "")
			}
		})
	}
}

type seededActionPanelProps struct {
	InitialAggregate     json.RawMessage `json:"initialAggregate"`
	InitialAggregateEtag string          `json:"initialAggregateEtag"`
}

var actionPanelPropsRE = regexp.MustCompile(`(?s)<script id="props-ap-1" type="application/json"[^>]*>(.*?)</script>`)

// widgetBranch reads the branch prop of the widget mounted as id.
func widgetBranch(t *testing.T, html, id string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)<script id="props-` + id + `" type="application/json"[^>]*>(.*?)</script>`).FindStringSubmatch(html)
	if m == nil {
		t.Fatalf("review page has no %s props", id)
	}
	var props struct {
		Branch string `json:"branch"`
	}
	if err := json.Unmarshal([]byte(m[1]), &props); err != nil {
		t.Fatalf("%s props: %v", id, err)
	}
	return props.Branch
}

func actionPanelProps(t *testing.T, html string) seededActionPanelProps {
	t.Helper()
	m := actionPanelPropsRE.FindStringSubmatch(html)
	if m == nil {
		t.Fatal("review page has no action-panel props")
	}
	var props seededActionPanelProps
	if err := json.Unmarshal([]byte(m[1]), &props); err != nil {
		t.Fatalf("action-panel props: %v", err)
	}
	return props
}
