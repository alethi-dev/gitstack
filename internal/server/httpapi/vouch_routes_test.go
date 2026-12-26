package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/scopedtokens"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/proposal"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

func (d laneDiscussion) vouchPost(t *testing.T, body, tok string) (int, map[string]any) {
	t.Helper()
	res := doAuthPOST(t, d.ts, "/api/v1/repos/acme/site/vouch", body, tok)
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	out := map[string]any{}
	_ = json.Unmarshal(raw, &out)
	return res.StatusCode, out
}

func (d laneDiscussion) vouchGet(t *testing.T, query, tok string) VouchState {
	t.Helper()
	res := doAuthGET(t, d.ts, "/api/v1/repos/acme/site/vouch"+query, tok)
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(res.Body)
		t.Fatalf("GET vouch%s = %d %s", query, res.StatusCode, raw)
	}
	var st VouchState
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// A writer's vouch opens a review authored by them that edits the trust
// list; their next edit adds to it; a no-op answers why and opens nothing;
// only a writer may.
func TestVouchAPI(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	st := d.vouchGet(t, "?user=eve", eveToken)
	if st.Enabled || st.File != ".github/VOUCHED.td" || st.Exists || st.User == nil || st.User.Status != "unknown" || st.User.Entry != "localhost:eve" {
		t.Fatalf("state before = %+v (user %+v)", st, st.User)
	}

	status, body := d.vouchPost(t, `{"user":"@eve","action":"vouch","reason":"fixed the docs"}`, aliceToken)
	if status != http.StatusCreated || body["entry"] != "localhost:eve" {
		t.Fatalf("vouch = %d %v", status, body)
	}
	reviewID, _ := body["review"].(string)
	if !strings.HasSuffix(body["url"].(string), "/acme/site/reviews/"+reviewID) {
		t.Errorf("url = %v", body["url"])
	}
	rec, err := d.srv.reviews.Review(t.Context(), repoID(&d.fx.Rec), reviewID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Review.AuthorULID != d.alice.ULID || rec.Review.BranchName != proposal.VouchBranch("alice") || rec.Review.Title != "Vouch for @eve" {
		t.Fatalf("review = author %s branch %s title %q", rec.Review.AuthorULID, rec.Review.BranchName, rec.Review.Title)
	}

	status, body = d.vouchPost(t, `{"user":"github:spammer","action":"denounce","reason":"spam"}`, aliceToken)
	if status != http.StatusOK || body["review"] != reviewID || body["created"] != false {
		t.Fatalf("second edit = %d %v; want it added to %s", status, body, reviewID)
	}
	if status, body = d.vouchPost(t, `{"user":"github:spammer","action":"denounce"}`, aliceToken); status != http.StatusConflict || vouchErrCode(body) != "already_denounced" {
		t.Errorf("denounce again = %d %v", status, body)
	}
	if st := d.vouchGet(t, "", eveToken); len(st.Reviews) != 1 || st.Reviews[0].ReviewID != reviewID || st.Reviews[0].Author != "alice" {
		t.Errorf("open vouch reviews = %+v", st.Reviews)
	}

	for _, tc := range []struct {
		name, body, tok string
		status          int
		code            string
	}{
		{"not a writer", `{"user":"eve","action":"vouch"}`, eveToken, http.StatusForbidden, ""},
		{"unknown handle", `{"user":"nobody","action":"vouch"}`, aliceToken, http.StatusNotFound, "user_not_found"},
		{"bad action", `{"user":"eve","action":"bless"}`, aliceToken, http.StatusBadRequest, "bad_request"},
		{"two-line reason", `{"user":"eve","action":"denounce","reason":"a\n-github:victim"}`, aliceToken, http.StatusBadRequest, "bad_request"},
		{"bad entry", `{"user":"github:-x","action":"vouch"}`, aliceToken, http.StatusBadRequest, "bad_request"},
	} {
		status, body := d.vouchPost(t, tc.body, tc.tok)
		if status != tc.status || (tc.code != "" && vouchErrCode(body) != tc.code) {
			t.Errorf("%s = %d %v; want %d %s", tc.name, status, body, tc.status, tc.code)
		}
	}
}

// Who has write is the collaborator list's to tell, which only a repo
// admin reads: GET .../vouch answers the writer bit to an admin, or to
// someone asking about themself, and leaves it out for anyone else.
func TestVouchWriterBitOnlyForAdminsAndSelf(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	if err := d.srv.repos.SetGrant(t.Context(), "acme", "site", d.eve.ULID, registry.RoleWrite, d.alice.ULID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, query, tok string
		writer           bool
	}{
		{"the admin about a writer", "?user=eve", aliceToken, true},
		{"the admin about themself", "?user=alice", aliceToken, true},
		{"a writer about themself", "?user=eve", eveToken, true},
		{"a writer about the owner", "?user=alice", eveToken, false},
	} {
		if st := d.vouchGet(t, tc.query, tc.tok); st.User == nil || st.User.Writer != tc.writer {
			t.Errorf("%s: user = %+v; want writer %v", tc.name, st.User, tc.writer)
		}
	}
	// The admin's read-only scoped token learns no more than a reader.
	tokens := scopedtokens.NewStore(d.srv.sqlDB, d.srv.sqlDB)
	d.srv.WithScopedTokens(tokens)
	scoped, _, err := tokens.Create(t.Context(), d.alice.ULID, repotest.ID("acme", "site"), "test", scopedtokens.Spec{}, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if st := d.vouchGet(t, "?user=eve", scoped); st.User == nil || st.User.Writer {
		t.Errorf("the admin's scoped token about a writer: user = %+v; want writer false", st.User)
	}
	res, err := http.Get(d.ts.URL + "/api/v1/repos/acme/site/vouch?user=alice")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusOK || strings.Contains(string(raw), `"writer"`) {
		t.Errorf("signed-out GET vouch?user=alice = %d %s; want no writer bit", res.StatusCode, raw)
	}
}

func vouchErrCode(body map[string]any) string {
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

// vouchRepoFiles is vouchTestFiles per repo, for a gate that reads
// another repo's list (denounce_from).
type vouchRepoFiles map[gitserver.RepoID]vouchTestFiles

func (f vouchRepoFiles) ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error) {
	return f[repo].ReadConfig(ctx, repo, rev, paths)
}

func (f vouchRepoFiles) ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error) {
	return f[repo].ResolveRev(ctx, repo, rev)
}

func (f vouchRepoFiles) StatBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	return f[req.Repo].StatBlob(ctx, req)
}

func (f vouchRepoFiles) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	return f[req.Repo].OpenBlob(ctx, req)
}

// A denounce imported from another repo's list shows with its source,
// and a vouch here, which could not lift it, is refused rather than
// opened.
func TestVouchImportedDenounce(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	shared := registry.Repo{ID: repotest.ID("acme", "shared"), Namespace: "acme", Name: "shared", OwnerULID: d.alice.ULID,
		Visibility: registry.VisibilityPublic, DefaultBranch: "main"}
	if err := d.srv.repos.Create(t.Context(), shared); err != nil {
		t.Fatal(err)
	}
	files := vouchRepoFiles{
		d.fx.Rec.RepoID(): {reviewpolicy.PolicyPath: "[vouch]\ndenounce_from = [\"acme/shared\"]\n", ".github/VOUCHED.td": "github:octo\n"},
		shared.RepoID():   {".github/VOUCHED.td": "-gitstack:eve spam on three repos\n"},
	}
	d.srv.vouch = vouch.New(vouch.Config{Settings: files, Reads: files, Repos: d.srv.repos, PublicURL: "https://gitstack.sh"})

	st := d.vouchGet(t, "?user=eve", aliceToken)
	if st.User == nil || st.User.Status != "denounced" || st.User.Source != "acme/shared" {
		t.Fatalf("eve = %+v; want denounced in acme/shared", st.User)
	}
	var imported *VouchEntry
	for i, e := range st.Entries {
		if e.Entry == "gitstack:eve" {
			imported = &st.Entries[i]
		}
	}
	if len(st.Entries) != 2 || imported == nil || imported.Source != "acme/shared" || imported.Status != "denounced" || imported.Details != "spam on three repos" {
		t.Fatalf("entries = %+v; want the imported denounce listed with its source", st.Entries)
	}
	if status, body := d.vouchPost(t, `{"user":"@eve","action":"vouch"}`, aliceToken); status != http.StatusConflict || vouchErrCode(body) != "denounced_elsewhere" {
		t.Errorf("vouch for eve = %d %v; want 409 denounced_elsewhere", status, body)
	}
	if st := d.vouchGet(t, "", aliceToken); len(st.Reviews) != 0 {
		t.Errorf("a refused vouch opened %+v", st.Reviews)
	}
}

// Turning the gate on is the writer's own vouch review with automerge,
// which the settings page shows as pending; a second switch-on is refused
// while it is open. A vouch waiting in a review is the person's pending
// vouch.
func TestVouchOnAndPending(t *testing.T) {
	t.Parallel()
	d := newLaneDiscussion(t)
	ctx := t.Context()
	rec := d.fx.Rec
	res, err := d.srv.VouchOn(ctx, &rec, &d.alice, []string{reviewpolicy.VouchLanes}, "#1", []string{"eve"})
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.srv.reviews.Review(ctx, repoID(&rec), res.ReviewID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Review.AuthorULID != d.alice.ULID || got.Review.BranchName != proposal.VouchBranch("alice") || got.Review.Title != "Require a vouch for lane stacks, vouch for @eve" {
		t.Fatalf("switch-on review = author %s branch %s title %q", got.Review.AuthorULID, got.Review.BranchName, got.Review.Title)
	}
	st := d.vouchGet(t, "", aliceToken)
	if len(st.Reviews) != 1 || !st.Reviews[0].TurnsOn || len(st.Reviews[0].Require) != 1 || len(st.Reviews[0].Vouches) != 1 || st.Reviews[0].Vouches[0] != "@eve" {
		t.Fatalf("open vouch reviews = %+v; want the switch-on, vouching @eve", st.Reviews)
	}
	if _, err := d.srv.VouchOn(ctx, &rec, &d.alice, nil, "", nil); !errors.Is(err, proposal.ErrVouchOn) {
		t.Errorf("second switch-on = %v; want ErrVouchOn", err)
	}
	if pending, err := d.srv.pendingVouch(ctx, &rec, &d.eve); err != nil || pending != res.ReviewID {
		t.Errorf("eve's pending vouch = %q, %v; want %s", pending, err, res.ReviewID)
	}
}
