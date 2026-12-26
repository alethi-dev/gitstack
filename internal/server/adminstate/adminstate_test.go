package adminstate

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	gsrepo "github.com/alethi-dev/gitstack/internal/server/repos/repo"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/repos/diskusage"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/internal/server/review/store/storetest"
)

const (
	ulidAlice = "01J000000000000000000000A0"
	ulidBob   = "01J000000000000000000000B0"
)

// seed builds a small fixture: admin alice owns alice/site, bob is a write
// collaborator, alice has one device and one session. Returns the queries and
// the repo root holding a bare alice/site.git.
func seed(t *testing.T) (*db.Queries, string) {
	t.Helper()
	ctx := context.Background()
	q := db.New(dbtest.Open(t))

	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidAlice, Handle: "alice", Email: "alice@x.io", CreatedAt: "2026-06-01T00:00:00Z", IsAdmin: true})
	mustInsertUser(t, q, db.InsertUserParams{ULID: ulidBob, Handle: "bob", Email: "bob@x.io", CreatedAt: "2026-06-02T00:00:00Z"})

	if err := q.InsertRepo(ctx, db.InsertRepoParams{
		ID:        repotest.ID("alice", "site"),
		Namespace: "alice", Name: "site", OwnerULID: ulidAlice,
		CreatedAt: "2026-06-03T00:00:00Z", Visibility: "private", DefaultBranch: "main",
		GHMirrorEnabled: true, GHOwner: "alice", GHRepo: "site",
	}); err != nil {
		t.Fatalf("InsertRepo: %v", err)
	}
	// main was found already in sync with GitHub: a per-branch row, while
	// the repo-level slot (written only by a GitStack push) stays empty.
	if err := q.UpsertRepoMirrorRefStatus(ctx, db.UpsertRepoMirrorRefStatusParams{
		Namespace: "alice", Name: "site", Ref: "refs/heads/main", SHA: "abc123", At: "2026-06-03T00:00:00Z",
	}); err != nil {
		t.Fatalf("UpsertRepoMirrorRefStatus: %v", err)
	}
	if err := q.InsertDevice(ctx, db.InsertDeviceParams{ULID: "01J0000000000000000000DEV0", UserULID: ulidAlice, Name: "laptop", TokenHash: "h", CreatedAt: "2026-06-04T00:00:00Z", LastSeenAt: "2026-06-05T00:00:00Z", LastSeenIP: "1.2.3.4"}); err != nil {
		t.Fatalf("InsertDevice: %v", err)
	}
	if err := q.UpsertSession(ctx, db.UpsertSessionParams{ID: "sess1", UserULID: ulidAlice, CSRFToken: "csrf", ExpiresAt: 9999999999}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}

	root := t.TempDir()
	bare := repotest.Path(root, "alice", "site")
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if out, err := exec.Command("git", "init", "--bare", bare).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	seedMain(t, bare)
	if err := q.UpsertRepoGrant(ctx, db.UpsertRepoGrantParams{Namespace: "alice", Name: "site", UserULID: ulidBob, Role: "write"}); err != nil {
		t.Fatalf("UpsertRepoGrant: %v", err)
	}
	return q, root
}

// seedMain pushes an initial main commit into the empty bare repo.
func seedMain(t *testing.T, bare string) {
	t.Helper()
	work := filepath.Join(t.TempDir(), "work")
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.MkdirAll(work, 0o755); err != nil {
		t.Fatal(err)
	}
	run("init", "--initial-branch=main")
	run("config", "user.name", "Test")
	run("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(work, "README.md"), []byte("site\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run("add", "README.md")
	run("commit", "-m", "seed")
	run("push", bare, "HEAD:refs/heads/main")
	if out, err := exec.Command("git", "--git-dir", bare, "symbolic-ref", "HEAD", "refs/heads/main").CombinedOutput(); err != nil {
		t.Fatalf("symbolic-ref: %v\n%s", err, out)
	}
}

func mustInsertUser(t *testing.T, q *db.Queries, p db.InsertUserParams) {
	t.Helper()
	if err := q.InsertUser(context.Background(), p); err != nil {
		t.Fatalf("InsertUser %s: %v", p.Handle, err)
	}
}

func TestListRepos(t *testing.T) {
	q, _ := seed(t)
	repos, err := ListRepos(context.Background(), q)
	if err != nil {
		t.Fatalf("ListRepos: %v", err)
	}
	if len(repos) != 1 {
		t.Fatalf("got %d repos; want 1", len(repos))
	}
	r := repos[0]
	if r.Owner != "alice" {
		t.Errorf("owner = %q; want alice", r.Owner)
	}
	if r.Collaborators != 1 {
		t.Errorf("collaborators = %d; want 1", r.Collaborators)
	}
	if r.GHMirror != "ok" {
		t.Errorf("gh_mirror = %q; want ok", r.GHMirror)
	}
}

func TestMirrorStatus(t *testing.T) {
	on := db.Repo{GHMirrorEnabled: true, DefaultBranch: "main"}
	ok := db.RepoMirrorRef{Ref: "refs/heads/main", SHA: "a1", At: "2026-06-03T00:00:00Z"}
	failing := db.RepoMirrorRef{Ref: "refs/heads/feat", At: "2026-06-02T00:00:00Z", Error: "push rejected"}
	for _, tc := range []struct {
		name string
		repo db.Repo
		refs []db.RepoMirrorRef
		want string
	}{
		{"mirroring off", db.Repo{}, []db.RepoMirrorRef{failing}, "off"},
		{"nothing confirmed yet", on, nil, "pending"},
		{"in sync", on, []db.RepoMirrorRef{ok}, "ok"},
		{"one branch failing", on, []db.RepoMirrorRef{failing, ok}, "error"},
		{"archived, failure left from before", db.Repo{GHMirrorEnabled: true, DefaultBranch: "main", ArchivedAt: "2026-06-04T00:00:00Z"}, []db.RepoMirrorRef{failing, ok}, "paused"},
	} {
		if got := mirrorStatus(tc.repo, summarizeMirror(tc.refs, "main")); got != tc.want {
			t.Errorf("%s: mirrorStatus = %q; want %q", tc.name, got, tc.want)
		}
	}
}

func TestSummarizeMirror(t *testing.T) {
	h := summarizeMirror([]db.RepoMirrorRef{
		{Ref: "refs/heads/a", At: "2026-06-01T00:00:00Z", Error: "a failed"},
		{Ref: "refs/heads/main", At: "2026-06-02T00:00:00Z", Error: "push to https://x-access-token:ghs_secret@github.com/a/b failed"},
		{Ref: "refs/heads/z", SHA: "z1", At: "2026-06-03T00:00:00Z"},
	}, "main")
	if h.Refs != 3 || h.At != "2026-06-03T00:00:00Z" {
		t.Errorf("refs %d at %q; want 3 refs, newest time", h.Refs, h.At)
	}
	if strings.Contains(h.Err, "ghs_secret") || !strings.Contains(h.Err, "github.com/a/b failed") {
		t.Errorf("err = %q; want the default branch's error, credentials redacted", h.Err)
	}
}

func TestListUsers(t *testing.T) {
	q, _ := seed(t)
	users, err := ListUsers(context.Background(), q)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	if len(users) != 2 {
		t.Fatalf("got %d users; want 2", len(users))
	}
	byHandle := map[string]UserSummary{}
	for _, u := range users {
		byHandle[u.Handle] = u
	}
	if !byHandle["alice"].IsAdmin {
		t.Error("alice should be admin")
	}
	if byHandle["alice"].Devices != 1 {
		t.Errorf("alice devices = %d; want 1", byHandle["alice"].Devices)
	}
	if byHandle["alice"].Sessions != 1 {
		t.Errorf("alice sessions = %d; want 1", byHandle["alice"].Sessions)
	}
	if byHandle["alice"].LastSeenAt != "2026-06-05T00:00:00Z" {
		t.Errorf("alice last seen = %q; want device last_seen_at", byHandle["alice"].LastSeenAt)
	}
	if byHandle["bob"].IsAdmin {
		t.Error("bob should not be admin")
	}
	// bob has no devices: zero count and an empty last-seen, not an error.
	if byHandle["bob"].Devices != 0 || byHandle["bob"].LastSeenAt != "" {
		t.Errorf("bob device stats = %d/%q; want 0 devices, empty last seen", byHandle["bob"].Devices, byHandle["bob"].LastSeenAt)
	}
}

// TestListUsersLastSeenIsMaxAcrossDevices pins that the listing reports the
// NEWEST device sighting when a user has several devices.
func TestListUsersLastSeenIsMaxAcrossDevices(t *testing.T) {
	ctx := context.Background()
	q, _ := seed(t)
	if err := q.InsertDevice(ctx, db.InsertDeviceParams{
		ULID: "01J0000000000000000000DEV1", UserULID: ulidAlice, Name: "desktop",
		TokenHash: "h2", CreatedAt: "2026-06-06T00:00:00Z",
		LastSeenAt: "2026-06-09T00:00:00Z", LastSeenIP: "5.6.7.8",
	}); err != nil {
		t.Fatalf("InsertDevice: %v", err)
	}
	// Only the older device reported a gs version: the newest sighting
	// without one does not blank it.
	if _, err := q.SetDeviceClientVersion(ctx, db.SetDeviceClientVersionParams{
		ULID: "01J0000000000000000000DEV0", LastClientVersion: "0.7.1",
	}); err != nil {
		t.Fatalf("SetDeviceClientVersion: %v", err)
	}
	users, err := ListUsers(ctx, q)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	for _, u := range users {
		if u.Handle == "alice" {
			if u.GSVersion != "0.7.1" {
				t.Errorf("alice gs version = %q; want 0.7.1", u.GSVersion)
			}
			if u.Devices != 2 {
				t.Errorf("alice devices = %d; want 2", u.Devices)
			}
			if u.LastSeenAt != "2026-06-09T00:00:00Z" {
				t.Errorf("alice last seen = %q; want the newer device's", u.LastSeenAt)
			}
		}
	}
}

// TestListUsersSignIn pins the sign-in facts of the users table: each
// user's methods, the disabled flag, and the latest sign-in across their
// identities and sessions.
func TestListUsersSignIn(t *testing.T) {
	ctx := context.Background()
	q, _ := seed(t)
	for _, id := range []db.InsertIdentityParams{
		{UserULID: ulidAlice, Method: "passkey", Provider: "gitstack.example", Subject: "k1", CreatedAt: "2026-06-01T00:00:00Z", LastUsedAt: "2026-06-07T00:00:00Z"},
		{UserULID: ulidAlice, Method: "passkey", Provider: "gitstack.example", Subject: "k2", CreatedAt: "2026-06-01T00:00:00Z"},
		{UserULID: ulidAlice, Method: "github", Subject: "42", CreatedAt: "2026-06-01T00:00:00Z", LastUsedAt: "2026-06-03T00:00:00Z"},
	} {
		if err := q.InsertIdentity(ctx, id); err != nil {
			t.Fatalf("InsertIdentity: %v", err)
		}
	}
	// bob signed in by dev login (no identity) on 2026-06-08, and is
	// disabled.
	if err := q.UpsertSession(ctx, db.UpsertSessionParams{ID: "sess-bob", UserULID: ulidBob, ExpiresAt: 9999999999,
		AuthedAt: time.Date(2026, 6, 8, 0, 0, 0, 0, time.UTC).Unix()}); err != nil {
		t.Fatalf("UpsertSession: %v", err)
	}
	if _, err := q.SetUserAccess(ctx, db.SetUserAccessParams{ULID: ulidBob, Disabled: true}); err != nil {
		t.Fatalf("SetUserAccess: %v", err)
	}
	list, err := ListUsers(ctx, q)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	got := map[string]UserSummary{}
	for _, u := range list {
		got[u.Handle] = u
	}
	alice, bob := got["alice"], got["bob"]
	if !slices.Equal(alice.Methods, []string{"github", "passkey"}) || alice.LastSignInAt != "2026-06-07T00:00:00Z" || alice.Disabled {
		t.Errorf("alice = %+v; want github and passkey, last 2026-06-07, enabled", alice)
	}
	if len(bob.Methods) != 0 || bob.LastSignInAt != "2026-06-08T00:00:00Z" || !bob.Disabled {
		t.Errorf("bob = %+v; want no methods, last 2026-06-08, disabled", bob)
	}
	rep, err := UserDetail(ctx, q, "bob")
	if err != nil {
		t.Fatalf("UserDetail: %v", err)
	}
	if !rep.Disabled || rep.LastSignInAt != bob.LastSignInAt {
		t.Errorf("bob's report = %+v; want the listing's sign-in facts", rep.UserSummary)
	}
}

func TestUserDetail(t *testing.T) {
	ctx := context.Background()
	q, _ := seed(t)
	rep, err := UserDetail(ctx, q, "alice")
	if err != nil {
		t.Fatalf("UserDetail: %v", err)
	}
	if len(rep.DeviceList) != 1 || rep.DeviceList[0].Name != "laptop" {
		t.Fatalf("device list = %+v; want one laptop", rep.DeviceList)
	}
	if rep.LastSeenAt != "2026-06-05T00:00:00Z" {
		t.Errorf("last seen = %q; want the device's last_seen_at", rep.LastSeenAt)
	}
	// No plan row → free by default.
	if rep.Tier != "free" {
		t.Errorf("tier = %q; want free", rep.Tier)
	}
	// A plan row on the user's handle surfaces in the report.
	if err := q.UpsertAccountPlan(ctx, db.UpsertAccountPlanParams{Namespace: "alice", Tier: "pro", UpdatedAt: "t"}); err != nil {
		t.Fatalf("UpsertAccountPlan: %v", err)
	}
	rep, err = UserDetail(ctx, q, "alice")
	if err != nil {
		t.Fatalf("UserDetail: %v", err)
	}
	if rep.Tier != "pro" {
		t.Errorf("tier = %q; want pro", rep.Tier)
	}
	if _, err := UserDetail(ctx, q, "nobody"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("UserDetail(nobody) err = %v; want ErrUserNotFound", err)
	}
}

func TestServerStatus(t *testing.T) {
	q, _ := seed(t)
	st, err := ServerStatus(context.Background(), q, "/nonexistent/gitstack.db")
	if err != nil {
		t.Fatalf("ServerStatus: %v", err)
	}
	if st.Repos != 1 || st.Users != 2 || st.Admins != 1 || st.Sessions != 1 {
		t.Errorf("status counts = %+v; want repos1 users2 admins1 sessions1", st)
	}
}

func TestRepoDetail(t *testing.T) {
	q, root := seed(t)
	rep, err := RepoDetail(context.Background(), q, diskRepos(root), "alice", "site")
	if err != nil {
		t.Fatalf("RepoDetail: %v", err)
	}
	if rep.Owner != "alice" {
		t.Errorf("owner = %q; want alice", rep.Owner)
	}
	if len(rep.CollaboratorList) != 1 || rep.CollaboratorList[0].Handle != "bob" {
		t.Errorf("collaborators = %+v; want bob", rep.CollaboratorList)
	}
	if rep.GitHub.Slug != "alice/site" || !rep.GitHub.MirrorEnabled {
		t.Errorf("github = %+v; want slug alice/site, mirror enabled", rep.GitHub)
	}
	if rep.Reviews.Open != 0 {
		t.Errorf("open reviews = %d; want 0 on fresh repo", rep.Reviews.Open)
	}
	if _, err := RepoDetail(context.Background(), q, diskRepos(root), "alice", "missing"); !errors.Is(err, ErrRepoNotFound) {
		t.Fatalf("RepoDetail(missing) err = %v; want ErrRepoNotFound", err)
	}
}

// diskRepos reads the bare repos under a root directly through the review
// store, as the server's Repos does.
type diskRepos string

func (r diskRepos) ListReviews(ctx context.Context, repo gitserver.RepoID, f store.Filter) ([]*store.Review, error) {
	bare, _ := gsrepo.Dir(string(r), repo.ID)
	return storetest.ListReviews(ctx, bare, f)
}

func (r diskRepos) DiskBytes(_ context.Context, repo gitserver.RepoID) int64 {
	bare, _ := gsrepo.Dir(string(r), repo.ID)
	return diskusage.DirBytes(bare)
}

func (r diskRepos) audit(ctx context.Context, repo gitserver.RepoID) (*store.AuditReport, error) {
	bare, _ := gsrepo.Dir(string(r), repo.ID)
	if _, err := os.Stat(bare); err != nil {
		return nil, ErrRepoDirMissing
	}
	h, err := storetest.Open(ctx, bare)
	if err != nil {
		return nil, err
	}
	defer h.Close()
	return store.AuditReviews(ctx, h, bare)
}
