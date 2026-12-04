package httpapi

import (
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
	var raw []map[string]any
	if err := json.Unmarshal(body, &raw); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var handles []string
	for _, c := range raw {
		if len(c) != 4 || c["ulid"] == nil || c["handle"] == nil || c["name"] == nil || c["avatar_url"] == nil {
			t.Errorf("candidate = %v; want exactly ulid, handle, name, avatar_url", c)
		}
		handles = append(handles, c["handle"].(string))
	}
	if want := []string{"alice", "bob", "carol"}; !reflect.DeepEqual(handles, want) {
		t.Errorf("candidates = %v; want %v (owner, writer, owner collaborator; no reader, no disabled user)", handles, want)
	}
	if raw[2]["ulid"] != carol.ULID || raw[2]["name"] != "Carol Danvers" || raw[2]["avatar_url"] != "https://avatars.example/carol" {
		t.Errorf("carol = %v", raw[2])
	}

	for _, tc := range []struct {
		q    string
		want []string
	}{
		{"B", []string{"bob"}},
		{"Ali", []string{"alice"}},
		{"car", []string{"carol"}},
		{"carol d", []string{"carol"}}, // her display name, Carol Danvers
		{"dan", []string{}},            // dana is disabled; Carol's name starts with Carol
		{"zed", []string{}},
	} {
		_, body := get("/api/v1/repos/alice/vault/reviewer-candidates?q="+url.QueryEscape(tc.q), bobToken)
		var got []struct {
			Handle string `json:"handle"`
		}
		if err := json.Unmarshal(body, &got); err != nil || got == nil {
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
