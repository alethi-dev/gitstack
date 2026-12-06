package integrations_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

func seedRepo(t *testing.T, q *db.Queries) string {
	t.Helper()
	id := repotest.ID("acme", "site")
	if err := q.InsertRepo(context.Background(), db.InsertRepoParams{
		ID: id, Namespace: "acme", Name: "site", OwnerULID: "01OWNER",
		CreatedAt: "2026-11-22T00:00:00Z", Visibility: "private", DefaultBranch: "main",
	}); err != nil {
		t.Fatalf("seed repo: %v", err)
	}
	return id
}

func repoCIIntegrations(t *testing.T, q *db.Queries) int64 {
	t.Helper()
	r, err := q.GetRepo(context.Background(), db.GetRepoParams{Namespace: "acme", Name: "site"})
	if err != nil {
		t.Fatal(err)
	}
	return r.CIIntegrations
}

func newBuildkite(repoID string) integrations.Integration {
	return integrations.Integration{
		RepoID: repoID, Kind: "buildkite", Job: integrations.JobCI, RemoteID: "acme/site",
		Settings:  map[string]string{"organization": "acme", "pipeline": "site"},
		Secrets:   map[string]string{"api_token": "bkua_secret", "webhook_secret": "whsec"},
		CreatedBy: "01OWNER",
	}
}

func TestCreateSealsSecretsAndCounts(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := seedRepo(t, q)
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")

	in, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	if in.ID == "" || in.Status != integrations.StatusActive || in.Secrets["api_token"] != "bkua_secret" || in.Settings["pipeline"] != "site" {
		t.Fatalf("created = %+v", in)
	}
	if n := repoCIIntegrations(t, q); n != 1 {
		t.Fatalf("repos.ci_integrations = %d, want 1", n)
	}
	raw, err := q.GetIntegration(ctx, in.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw.SecretsSealed, []byte("bkua_secret")) {
		t.Fatal("the API token is stored in the clear")
	}
	// Another server key cannot open them.
	if _, _, err := integrations.NewStore(sqlDB, sqlDB, "other-secret").Get(ctx, in.ID); err == nil {
		t.Fatal("secrets opened under another key")
	}
	if _, err := s.Create(ctx, newBuildkite(repoID)); !errors.Is(err, integrations.ErrDuplicate) {
		t.Fatalf("second create of the same pipeline = %v, want ErrDuplicate", err)
	}
	all, err := s.ForRepo(ctx, repoID)
	if err != nil || len(all) != 1 {
		t.Fatalf("ForRepo = %v, %v", all, err)
	}
	if err := s.SetSecrets(ctx, in.ID, map[string]string{"api_token": "new", "webhook_secret": "whsec2"}, "01OWNER"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus(ctx, in.ID, integrations.StatusBroken, "token revoked"); err != nil {
		t.Fatal(err)
	}
	if err := s.NoteEvent(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	got, _, _ := s.Get(ctx, in.ID)
	if got.Secrets["api_token"] != "new" || got.Status != integrations.StatusBroken || got.StatusDetail != "token revoked" || got.LastEventAt == "" {
		t.Fatalf("after updates = %+v", got)
	}
}

// SecretBy is who made the integration's current secrets: its creator,
// until someone replaces them.
func TestSecretByFollowsWhoMadeTheSecrets(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB))
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	in, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	if in.SecretBy != "01OWNER" {
		t.Fatalf("SecretBy after create = %q, want its creator", in.SecretBy)
	}
	if err := s.SetSecrets(ctx, in.ID, map[string]string{"webhook_secret": "whsec2"}, "01ADMIN"); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Get(ctx, in.ID)
	if err != nil || got.SecretBy != "01ADMIN" || got.CreatedBy != "01OWNER" {
		t.Fatalf("after a new secret = %+v, %v; want SecretBy 01ADMIN, CreatedBy 01OWNER", got, err)
	}
}

func TestDeleteDropsTokensChecksAndCount(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := seedRepo(t, q)
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	cs := checks.NewStore(sqlDB)
	in, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	plain, _, err := s.NewToken(ctx, in.ID, integrations.TokenFetch, "01OWNER", integrations.TokenSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.Upsert(ctx, checks.Check{RepoID: repoID, CommitSHA: "abc", Integration: in.ID, Kind: "buildkite", CheckName: "site", Outcome: checks.OutcomePass}); err != nil {
		t.Fatal(err)
	}
	if got, _ := cs.ChecksForCommits(ctx, "acme", "site", []string{"abc"}); len(got["abc"]) != 1 {
		t.Fatalf("active integration's check = %+v, want it read", got)
	}
	if err := s.Delete(ctx, in.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Get(ctx, in.ID); ok {
		t.Fatal("integration still there")
	}
	if _, _, ok, _ := s.Resolve(ctx, plain); ok {
		t.Fatal("token of a removed integration still resolves")
	}
	if got, _ := cs.ChecksForCommits(ctx, "acme", "site", []string{"abc"}); len(got["abc"]) != 0 {
		t.Fatalf("checks after delete = %+v", got)
	}
	if n := repoCIIntegrations(t, q); n != 0 {
		t.Fatalf("repos.ci_integrations = %d, want 0", n)
	}
	if err := s.Delete(ctx, in.ID); !errors.Is(err, integrations.ErrNotFound) {
		t.Fatalf("second delete = %v", err)
	}
}

func TestBrokenIntegrationChecksReadAsMissing(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB))
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	cs := checks.NewStore(sqlDB)
	in, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []checks.Check{
		{RepoID: repoID, CommitSHA: "abc", Integration: in.ID, Kind: "buildkite", CheckName: "site", Outcome: checks.OutcomePass},
		{RepoID: repoID, CommitSHA: "abc", Integration: checks.GitHubIntegration, Kind: "github", CheckName: "lint", Outcome: checks.OutcomePass},
		{RepoID: repoID, CommitSHA: "abc", Integration: "01GONE", Kind: "buildkite", CheckName: "site", Outcome: checks.OutcomePass},
	} {
		if err := cs.Upsert(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetStatus(ctx, in.ID, integrations.StatusBroken, "401"); err != nil {
		t.Fatal(err)
	}
	got, _ := cs.ChecksForCommits(ctx, "acme", "site", []string{"abc"})
	if len(got["abc"]) != 1 || got["abc"][0].Integration != checks.GitHubIntegration {
		t.Fatalf("checks = %+v, want only the GitHub mirror's", got["abc"])
	}
	many, _ := cs.ChecksForRepoCommits(ctx, []checks.RepoCommits{{Namespace: "acme", Name: "site", SHAs: []string{"abc"}}})
	if len(many[0]["abc"]) != 1 {
		t.Fatalf("batched checks = %+v", many)
	}
}

func TestTokensReplaceResolveTouch(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB))
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	in, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	first, _, err := s.NewToken(ctx, in.ID, integrations.TokenFetch, "01OWNER", integrations.TokenSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if !integrations.IsToken(first) {
		t.Fatalf("token %q lacks the prefix", first[:4])
	}
	second, tok, err := s.NewToken(ctx, in.ID, integrations.TokenFetch, "01OWNER", integrations.TokenSpec{})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, _ := s.Resolve(ctx, first); ok {
		t.Fatal("replaced token still resolves")
	}
	got, gotIn, ok, err := s.Resolve(ctx, second)
	if err != nil || !ok || got.ID != tok.ID || gotIn.ID != in.ID || gotIn.RepoID != repoID {
		t.Fatalf("Resolve = %+v %+v %v %v", got, gotIn, ok, err)
	}
	if _, _, ok, _ := s.Resolve(ctx, "not-a-token"); ok {
		t.Fatal("a device-shaped token resolved")
	}
	if err := s.TouchToken(ctx, tok.ID); err != nil {
		t.Fatal(err)
	}
	list, _ := s.Tokens(ctx, in.ID)
	if len(list) != 1 || list[0].LastUsedAt == "" {
		t.Fatalf("tokens = %+v, want one, used", list)
	}
}

func TestTokenSpecNormalize(t *testing.T) {
	got, err := integrations.TokenSpec{Scopes: []string{"comment", "tags", " branches "}, Branches: []string{" release/* ", ""}}.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got.Scopes, ",") != "fetch,tags,branches,comment" || strings.Join(got.Branches, ",") != "release/*" {
		t.Fatalf("normalized = %+v", got)
	}
	for _, bad := range []integrations.TokenSpec{
		{Scopes: []string{"admin"}},
		{Scopes: []string{"branches"}},
		{Branches: []string{"release/*"}},
		{Scopes: []string{"branches"}, Branches: []string{"["}},
	} {
		if _, err := bad.Normalize(); err == nil {
			t.Errorf("Normalize(%+v) accepted", bad)
		}
	}
	tok := integrations.Token{Scopes: got.Scopes, Branches: got.Branches}
	if !tok.MayPushBranch("release/1") || tok.MayPushBranch("main") || !tok.Has("tags") || tok.Has("checks") {
		t.Fatalf("token rights = %+v", tok)
	}
}

func TestNewTokenKeepsItsScopes(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB))
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	in, _ := s.Create(ctx, newBuildkite(repoID))
	plain, _, err := s.NewToken(ctx, in.ID, integrations.TokenFetch, "01OWNER", integrations.TokenSpec{Scopes: []string{"tags"}})
	if err != nil {
		t.Fatal(err)
	}
	tok, _, ok, _ := s.Resolve(ctx, plain)
	if !ok || strings.Join(tok.Scopes, ",") != "fetch,tags" {
		t.Fatalf("resolved = %+v", tok)
	}
	if got, ok, _ := s.TokenOf(ctx, in.ID, integrations.TokenFetch); !ok || got.ID != tok.ID {
		t.Fatalf("TokenOf = %+v %v", got, ok)
	}
	if _, _, err := s.NewToken(ctx, in.ID, integrations.TokenFetch, "01OWNER", integrations.TokenSpec{Scopes: []string{"nope"}}); err == nil {
		t.Fatal("an unknown scope made a token")
	}
}

// A row SQL wrote with no sealed box (a GitHub issue tracker, which holds
// no secrets) reads as one with none.
func TestEmptySecretsReadAsNone(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	repoID := seedRepo(t, db.New(sqlDB))
	if _, err := sqlDB.Exec(`INSERT INTO integrations (id, repo_id, kind, job, settings_json, secrets_sealed, created_at, updated_at)
		VALUES ('01TRACKER', $1, 'github', 'issues', '{"prefixes":"#"}', ''::bytea, 't', 't')`, repoID); err != nil {
		t.Fatal(err)
	}
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")
	all, err := s.ForRepo(ctx, repoID)
	if err != nil || len(all) != 1 {
		t.Fatalf("ForRepo = %v, %v", all, err)
	}
	if in := all[0]; in.Job != integrations.JobIssues || len(in.Secrets) != 0 || in.Settings["prefixes"] != "#" {
		t.Fatalf("tracker = %+v", in)
	}
	if n := repoCIIntegrations(t, db.New(sqlDB)); n != 0 {
		t.Fatalf("a tracker counted as a CI integration: %d", n)
	}
}

func TestBuilderNamesAndTimeouts(t *testing.T) {
	ctx := context.Background()
	sqlDB := dbtest.Open(t)
	q := db.New(sqlDB)
	repoID := seedRepo(t, q)
	s := integrations.NewStore(sqlDB, sqlDB, "server-secret")

	// A CI integration with no name is named after its kind, the first
	// free one; its timeout is the default.
	first, err := s.Create(ctx, newBuildkite(repoID))
	if err != nil {
		t.Fatal(err)
	}
	second := newBuildkite(repoID)
	second.RemoteID = "acme/other"
	got, err := s.Create(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if first.Name != "buildkite" || got.Name != "buildkite-2" || first.Timeout != integrations.DefaultTimeout {
		t.Fatalf("names %q %q, timeout %v", first.Name, got.Name, first.Timeout)
	}
	// A name another builder has is refused, on create and on rename.
	third := newBuildkite(repoID)
	third.RemoteID, third.Name = "acme/third", "buildkite"
	if _, err := s.Create(ctx, third); !errors.Is(err, integrations.ErrNameTaken) {
		t.Fatalf("duplicate name: err = %v", err)
	}
	if err := s.SetBuilder(ctx, got.ID, "buildkite", time.Hour); !errors.Is(err, integrations.ErrNameTaken) {
		t.Fatalf("rename onto a taken name: err = %v", err)
	}
	if err := s.SetBuilder(ctx, got.ID, "triage-bot", 2*time.Hour); err != nil {
		t.Fatal(err)
	}
	b, ok, err := s.Builder(ctx, repoID, "triage-bot")
	if err != nil || !ok || b.ID != got.ID || b.Timeout != 2*time.Hour {
		t.Fatalf("builder = %+v %v %v", b, ok, err)
	}
	if err := s.SetBuilder(ctx, "01NONE", "x", 0); !errors.Is(err, integrations.ErrNotFound) {
		t.Fatalf("missing builder: err = %v", err)
	}
	// Config moves settings and the remote id together.
	if err := s.SetConfig(ctx, got.ID, map[string]string{"organization": "acme", "pipeline": "new"}, "acme/new"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetConfig(ctx, got.ID, map[string]string{}, "acme/site"); !errors.Is(err, integrations.ErrDuplicate) {
		t.Fatalf("config onto another integration's remote: err = %v", err)
	}
	b, _, _ = s.Get(ctx, got.ID)
	if b.RemoteID != "acme/new" || b.Settings["pipeline"] != "new" {
		t.Fatalf("after SetConfig: %+v", b)
	}
	list, err := s.Builders(ctx, repoID)
	if err != nil || len(list) != 2 {
		t.Fatalf("builders = %+v %v", list, err)
	}
}

func TestValidBuilderName(t *testing.T) {
	for name, want := range map[string]bool{
		"gha": true, "triage-bot": true, "bk_2": true, "a": true,
		"": false, "-x": false, "Gha": false, "a b": false, "a.b": false, strings.Repeat("a", 33): false,
	} {
		if got := integrations.ValidName(name); got != want {
			t.Errorf("ValidName(%q) = %v, want %v", name, got, want)
		}
	}
	if integrations.ValidTimeout(30*time.Second) || integrations.ValidTimeout(25*time.Hour) || !integrations.ValidTimeout(time.Hour) {
		t.Error("ValidTimeout bounds")
	}
}
