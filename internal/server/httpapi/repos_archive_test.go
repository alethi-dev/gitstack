package httpapi

import (
	"context"
	"io"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Every write route under /api/v1/repos/{ns}/{name} is refused on an
// archived repo with repo_archived, except the repo's own settings
// (archivedAllowed). A new write route is refused until it is listed
// there, so this walks every registered route rather than a list.
func TestArchivedRepoRefusesEveryWriteRoute(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{adminUser(), alice}, nil)
	res := doAuthPOST(t, ts, "/api/v1/repos", `{"namespace":"alice","name":"site","seed":true}`, aliceToken)
	res.Body.Close()
	res = doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"archived":true}`, aliceToken)
	if res.StatusCode != 200 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("archive = %d %s", res.StatusCode, body)
	}
	if got := readJSON(t, res); got["archived"] != true {
		t.Fatalf("envelope archived = %v", got["archived"])
	}
	if audits := auditArgsFor(t, srv, "repo.archive"); len(audits) != 1 {
		t.Fatalf("archive audit rows = %v", audits)
	}

	param := regexp.MustCompile(`\{[^}]+\}`)
	var refused, allowed int
	err := chi.Walk(srv.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		rest, ok := strings.CutPrefix(route, "/api/v1/repos/{ns}/{name}")
		if !ok || method == http.MethodGet || method == http.MethodHead {
			return nil
		}
		rest = strings.TrimSuffix(strings.ReplaceAll(rest, "/*", "/x"), "/")
		path := "/api/v1/repos/alice/site" + param.ReplaceAllStringFunc(rest, func(p string) string {
			if p == "{review_id}" {
				return "R1"
			}
			return "x"
		})
		req, _ := http.NewRequest(method, path, nil)
		if !archivedRefuses(req, "alice", "site") {
			allowed++
			return nil
		}
		refused++
		res := doAuthReq(t, ts, method, path, `{}`, aliceToken)
		defer res.Body.Close()
		if res.StatusCode != http.StatusConflict || errCode(t, res) != "repo_archived" {
			t.Errorf("%s %s on an archived repo = %d; want 409 repo_archived", method, route, res.StatusCode)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if allowed != len(archivedAllowed) || refused < 40 {
		t.Fatalf("walked %d refused and %d allowed write routes; the allowlist has %d", refused, allowed, len(archivedAllowed))
	}

	// Reads, clone advertising and the repo's settings still work; a push
	// is refused at the advertise.
	if res := doAuthGET(t, ts, "/api/v1/repos/alice/site/reviews", aliceToken); res.StatusCode != 200 {
		t.Fatalf("reviews list on an archived repo = %d", res.StatusCode)
	}
	if res := doAuthGET(t, ts, "/alice/site.git/info/refs?service=git-upload-pack", aliceToken); res.StatusCode != 200 {
		t.Fatalf("upload-pack advertise = %d", res.StatusCode)
	}
	push := doAuthGET(t, ts, "/alice/site.git/info/refs?service=git-receive-pack", aliceToken)
	body, _ := io.ReadAll(push.Body)
	if push.StatusCode != http.StatusForbidden || !strings.HasPrefix(string(body), "gs-repo-archived: alice/site is archived") {
		t.Fatalf("receive-pack advertise = %d %q", push.StatusCode, body)
	}
	if res := doAuthPATCH(t, ts, "/api/v1/repos/alice/site", `{"archived":false}`, aliceToken); res.StatusCode != 200 {
		t.Fatalf("unarchive = %d", res.StatusCode)
	}
	if rec, _ := srv.repos.Get(context.Background(), "alice", "site"); rec.Archived() {
		t.Fatal("still archived after unarchive")
	}
}
