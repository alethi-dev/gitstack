package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"reflect"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

func extraUser(handle, name string, disabled bool) users.User {
	uid, _ := ulid.New()
	return users.User{ULID: uid, Handle: handle, DisplayName: name, Disabled: disabled,
		GitHubAvatarURL: "https://avatars.example/" + handle,
		CreatedAt:       time.Now().UTC().Format(time.RFC3339)}
}

// TestReviewerCandidates: the list is who the approval policy counts an
// LGTM from (owner, owner collaborators, writers), minus disabled
// accounts, with four identity fields each; readers are not candidates.
// Anyone who may request a reviewer (write) can read it.
func TestReviewerCandidates(t *testing.T) {
	t.Parallel()
	alice := aliceUser() // owner
	bob := bobUser()     // writer
	eve := eveUser()     // reader
	admin := adminUser() // site admin, no grant
	carol := extraUser("carol", "Carol Danvers", false)
	dana := extraUser("dana", "Dana", true) // disabled writer
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice, bob, eve, admin, carol, dana}, []registry.Repo{
		{ID: repotest.ID("alice", "site"), Namespace: "alice", Name: "site", OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPublic},
		{ID: repotest.ID("alice", "vault"), Namespace: "alice", Name: "vault", OwnerULID: alice.ULID, CreatedAt: "t", Visibility: registry.VisibilityPrivate},
	})
	for _, repo := range []string{"site", "vault"} {
		mustSeedGrants(t, srv, "alice", repo,
			`owners = ["`+carol.ULID+`"]`+"\n"+
				`writers = ["`+bob.ULID+`", "`+dana.ULID+`"]`+"\n"+
				`readers = ["`+eve.ULID+`"]`+"\n")
	}

	get := func(path, token string) (int, []byte) {
		t.Helper()
		var res *http.Response
		if token == "" {
			var err error
			if res, err = http.Get(ts.URL + path); err != nil {
				t.Fatal(err)
			}
		} else {
			res = doAuthGET(t, ts, path, token)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, b
	}

	for _, tc := range []struct {
		name, repo, token string
		want              int
	}{
		{"anonymous on public", "site", "", http.StatusUnauthorized},
		{"reader on public", "site", eveToken, http.StatusForbidden},
		// A reader lacks write, so 403; a non-reader of a private repo gets
		// the missing-repo answer, which repo_existence_oracle_test.go
		// probes byte for byte.
		{"reader on private", "vault", eveToken, http.StatusForbidden},
		{"writer on private", "vault", bobToken, http.StatusOK},
		{"owner on private", "vault", aliceToken, http.StatusOK},
		{"site admin on private", "vault", adminToken, http.StatusOK},
		{"anonymous on private", "vault", "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, body := get("/api/v1/repos/alice/"+tc.repo+"/reviewer-candidates", tc.token); status != tc.want {
				t.Errorf("status = %d; want %d (body %s)", status, tc.want, body)
			}
		})
	}

	status, body := get("/api/v1/repos/alice/vault/reviewer-candidates", bobToken)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	var page struct {
		Total  int              `json:"total"`
		Groups []map[string]any `json:"groups"`
		People []map[string]any `json:"people"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	raw := page.People
	var handles []string
	for _, c := range raw {
		if len(c) != 5 || c["ulid"] == nil || c["handle"] == nil || c["name"] == nil || c["avatar_url"] == nil || c["role"] == nil {
			t.Errorf("candidate = %v; want ulid, handle, name, avatar_url, role and no reason without a review", c)
		}
		handles = append(handles, c["handle"].(string))
	}
	if want := []string{"alice", "bob", "carol"}; !reflect.DeepEqual(handles, want) || page.Total != 3 {
		t.Errorf("candidates = %v (total %d); want %v (owner, writer, owner collaborator; no reader, no disabled user)", handles, page.Total, want)
	}
	if raw[2]["ulid"] != carol.ULID || raw[2]["name"] != "Carol Danvers" || raw[2]["avatar_url"] != "https://avatars.example/carol" || raw[2]["role"] != "owner" {
		t.Errorf("carol = %v", raw[2])
	}
	if len(page.Groups) != 1 || page.Groups[0]["key"] != "owners" || page.Groups[0]["size"] != float64(2) {
		t.Errorf("groups = %v; want owners, of 2", page.Groups)
	}
	// limit and offset page the people; total counts them all.
	_, body = get("/api/v1/repos/alice/vault/reviewer-candidates?limit=1&offset=1", bobToken)
	if err := json.Unmarshal(body, &page); err != nil || page.Total != 3 || len(page.People) != 1 || page.People[0]["handle"] != "bob" {
		t.Errorf("limit=1&offset=1 = %s", body)
	}
	// group lists one group's members.
	_, body = get("/api/v1/repos/alice/vault/reviewer-candidates?group=owners", bobToken)
	page.People = nil
	if err := json.Unmarshal(body, &page); err != nil || page.Total != 2 || len(page.Groups) != 0 {
		t.Errorf("group=owners = %s", body)
	}

	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"B", []string{"bob"}},
		{"Ali", []string{"alice"}},
		{"car", []string{"carol"}},
		{"carol d", []string{"carol"}}, // her display name, Carol Danvers
		{"dan", []string{"carol"}},     // Carol Danvers; dana is disabled
		{"arol", []string{"carol"}},    // anywhere in the handle
		{"zed", []string{}},
	} {
		_, body := get("/api/v1/repos/alice/vault/reviewer-candidates?q="+url.QueryEscape(tc.q), bobToken)
		var page struct {
			People []struct {
				Handle string `json:"handle"`
			} `json:"people"`
		}
		err := json.Unmarshal(body, &page)
		got := page.People
		if err != nil || got == nil {
			t.Fatalf("q=%q: decode %s: %v (an empty list must be [])", tc.q, body, err)
		}
		hs := []string{}
		for _, c := range got {
			hs = append(hs, c.Handle)
		}
		if !reflect.DeepEqual(hs, tc.want) {
			t.Errorf("q=%q: candidates = %v; want %v", tc.q, hs, tc.want)
		}
	}
}

// TestReviewerCandidatesReasonGroup: a person in several policy groups
// gets the reason naming the group the review needs: one whose LGTM
// requirement is unmet, then one the review requests, then the first by
// name. That group's members rank first.
func TestReviewerCandidatesReasonGroup(t *testing.T) {
	t.Parallel()
	f := newApprovalFixture(t, `SECURITY = group("eve", name = "security")
PLATFORM = group("bob", "eve", name = "platform")

def review(r):
    return [lgtms(1, by = SECURITY)]
`)
	id := f.review(t, f.alice)
	var order []string
	reasons := func() map[string]string {
		t.Helper()
		var out reviewerCandidates
		f.getJSON(t, "/api/v1/repos/alice/demo/reviewer-candidates?review="+id, bobToken, &out)
		got := map[string]string{}
		order = order[:0]
		for _, c := range out.People {
			order = append(order, c.Handle)
			if c.Reason != nil {
				got[c.Handle] = c.Reason.Text
			}
		}
		return got
	}
	if got := reasons(); got["eve"] != "in security" || got["bob"] != "in platform" {
		t.Fatalf("reasons = %v; want eve in security (unmet), bob in platform", got)
	}
	// The unmet group's members rank first.
	if len(order) < 2 || order[0] != "eve" {
		t.Fatalf("order = %v; want eve first", order)
	}

	// Once eve's LGTM meets security, the platform group the review
	// requests names her reason.
	if code, out := f.lgtmAs(t, id, eveToken); code != http.StatusOK {
		t.Fatalf("eve's LGTM = %d %+v", code, out)
	}
	if err := store.Mutate(context.Background(), storetest.MustOpen(t, f.bare), id, func(rec *store.Review) error {
		rec.ReviewerGroups = []string{store.PolicyGroupKey("platform")}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := reasons(); got["eve"] != "in platform" {
		t.Fatalf("reasons = %v; want eve in platform (requested) once security is met", got)
	}
}
