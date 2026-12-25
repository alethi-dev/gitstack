// Package testutil provides constructors used by ui/server tests AND
// by downstream plans' tests. NewTestServer boots a fully-wired
// chi.Router with ui.RegisterRoutes mounted on it, plus fresh stores
// backed by the test's own Postgres database (dbtest), a sessions.Store,
// an events.Bus, and a bare-repo root on a storage core of the test's own
// (repocachetest.Root; the test binary's TestMain calls
// repocachetest.Route).
//
// Tests mutate the stores on the returned Options before issuing
// requests. MustRegisterRepo creates a bare repo on disk and
// registers it in opts.Repos so the next request from the test sees
// it.
package testutil

import (
	"context"
	"database/sql"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/changelog"
	"github.com/alethi-dev/gitstack/internal/gittest"
	"github.com/alethi-dev/gitstack/internal/server/account/plans"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/invites"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/pins"
	"github.com/alethi-dev/gitstack/internal/server/queuemutes"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	"github.com/alethi-dev/gitstack/ui/server"
)

// NewTestServer constructs an Options with fresh stores (all sharing the
// test's own Postgres database from dbtest.Open), mounts
// ui.RegisterRoutes on a chi router, wraps in httptest, and registers
// cleanup on t. Returns (router, httptest server, options) so tests
// can:
//   - mutate opts BEFORE issuing requests; stores are interfaces
//     backed by pointers, so mutations show through.
//   - read hs.URL for the test base URL.
//   - use the chi router directly for ServeHTTP-style tests when an
//     httptest server is overkill.
func NewTestServer(t *testing.T) (chi.Router, *httptest.Server, server.Options) {
	return NewTestServerWithOptions(t, nil)
}

func NewTestServerWithOptions(t *testing.T, configure func(*server.Options)) (chi.Router, *httptest.Server, server.Options) {
	t.Helper()
	return NewTestServerWithDB(t, func(opts *server.Options, _ *sql.DB) {
		if configure != nil {
			configure(opts)
		}
	})
}

// NewTestServerWithDB is NewTestServerWithOptions that also hands configure
// the database the stores share, for options built over it.
func NewTestServerWithDB(t *testing.T, configure func(*server.Options, *sql.DB)) (chi.Router, *httptest.Server, server.Options) {
	t.Helper()

	// The repos live on a storage core of the test's own, as the server's
	// live on the core; fixtures keep writing the repos' folders under the
	// root, which the core copies in (repocachetest.Root).
	bareRoot := repocachetest.Root(t)

	sqlDB := dbtest.Open(t)
	usr := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	devs := devices.NewPostgresStore(sqlDB)
	fb := feedback.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(sqlDB)
	bus := events.New()

	opts := server.Options{
		// Hosted, as production is: the public site is served.
		Hosted:        true,
		Users:         usr,
		Repos:         rps,
		RepoRoot:      bareRoot,
		Sessions:      sess,
		Bus:           bus,
		Devices:       devs,
		Feedback:      fb,
		OrgNamespaces: registry.NewOrgNamespacePostgresStore(sqlDB),
		OrgMembers:    registry.NewOrgMemberPostgresStore(sqlDB),
		Plans:         plans.New(sqlDB),
		Invites:       invites.NewService(sqlDB),
		Pins:          pins.NewStore(sqlDB),
		QueueMutes:    queuemutes.NewStore(sqlDB),
		// No changelog entries: pages render no unread dot or launch card,
		// so their snapshots do not move each time an entry ships. Tests
		// of the changelog pass their own.
		Changelog: []changelog.Entry{},
	}
	if configure != nil {
		configure(&opts, sqlDB)
	}
	if opts.GitHubAppProvider != nil && (opts.ImportGitHubRepo == nil || opts.CreateGitHubRepo == nil) {
		api := githubRepoServer(t, opts)
		if opts.ImportGitHubRepo == nil {
			opts.ImportGitHubRepo = api.ImportGitHubRepo
		}
		if opts.CreateGitHubRepo == nil {
			opts.CreateGitHubRepo = api.CreateGitHubRepo
		}
	}

	r := chi.NewRouter()
	if err := server.RegisterRoutes(r, opts); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	hs := httptest.NewServer(r)
	t.Cleanup(hs.Close)
	return r, hs, opts
}

// githubRepoServer is the JSON API server production wires behind the
// GitHub import and create forms, over the same stores, repo root and
// provider as opts. Its plan gates are off, the shipping default; tests of
// the quota and storage guards drive the forms from the httpapi package,
// where they can switch them on.
func githubRepoServer(t *testing.T, opts server.Options) *httpapi.Server {
	t.Helper()
	// The import asks GitHub with the caller's own token. A test's provider
	// is the local stand-in or a fake of it, which takes local mode's shared
	// token, so a test that names no mode gets local mode here.
	mode := opts.GitHubAppMode
	if mode == "" {
		mode = "local"
	}
	cfg := &config.Config{RepoRoot: opts.RepoRoot, GitHubApp: config.GitHubAppConfig{Mode: mode}}
	srv, err := httpapi.New(cfg, opts.GitHubSecretKey, opts.Users, opts.Repos, opts.Sessions, opts.Devices, opts.Bus)
	if err != nil {
		t.Fatalf("httpapi.New: %v", err)
	}
	srv.WithGitHubApp(opts.GitHubAppProvider, githubapp.NewPendingStore(time.Now), nil)
	srv.WithOrgNamespaces(opts.OrgNamespaces)
	srv.WithOrgMembers(opts.OrgMembers)
	return srv
}

// emptyBareRepo is what git init --bare makes, built once so each
// MustRegisterRepo is a directory copy instead of a git process. Test
// binaries that register repos call gittest.Run from TestMain.
var emptyBareRepo = gittest.NewTemplate(func(t *testing.T, dir string) struct{} {
	if out, err := exec.Command("git", "init", "--bare", dir).CombinedOutput(); err != nil {
		t.Fatalf("git init --bare: %v\n%s", err, out)
	}
	return struct{}{}
})

// MustRegisterRepo creates a bare repo at its test id's folder under
// RepoRoot (repotest; a copy of an empty `git init --bare`), registers it
// in opts.Repos under that id with the given owner ULID, and returns the
// absolute bare-repo path.
//
// The owner ULID must already exist in opts.Users (so authz.CanRead
// resolves correctly). Pass "" to leave the repo owner unset (which
// will fail CanRead for non-admin users).
func MustRegisterRepo(t *testing.T, opts server.Options, ns, name, ownerULID string) string {
	t.Helper()
	bare := repotest.Path(opts.RepoRoot, ns, name)
	if err := os.MkdirAll(filepath.Dir(bare), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	emptyBareRepo.CopyTo(t, bare)
	if err := opts.Repos.Create(context.Background(), registry.Repo{
		ID:         repotest.ID(ns, name),
		Namespace:  ns,
		Name:       name,
		OwnerULID:  ownerULID,
		CreatedAt:  time.Now().UTC().Format(time.RFC3339),
		Visibility: registry.VisibilityPrivate,
	}); err != nil {
		t.Fatalf("opts.Repos.Create: %v", err)
	}
	return bare
}

// RepoPath is where the repo registered as ns/name lives under
// opts.RepoRoot: its registered id's folder. A name with no row yet reads
// as its test id's folder (repotest), where MustRegisterRepo puts it.
func RepoPath(t *testing.T, opts server.Options, ns, name string) string {
	t.Helper()
	if rec, ok := opts.Repos.Get(context.Background(), ns, name); ok {
		return repotest.Dir(opts.RepoRoot, rec.ID)
	}
	return repotest.Path(opts.RepoRoot, ns, name)
}
