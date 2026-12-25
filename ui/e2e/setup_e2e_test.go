//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/clientip"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/events"
	"github.com/alethi-dev/gitstack/internal/server/feedback"
	httpserver "github.com/alethi-dev/gitstack/internal/server/httpapi"
	"github.com/alethi-dev/gitstack/internal/server/identity/devices"
	"github.com/alethi-dev/gitstack/internal/server/identity/githuboauth"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/server/setup"
	"github.com/alethi-dev/gitstack/internal/storage/repocache/repocachetest"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// setupE2EToken is the setup token the harness's server is claimed with,
// as GITSTACK_SETUP_TOKEN would set it.
const setupE2EToken = "e2e-setup-token-e2e-setup-token-e2e"

// TestSetupE2E drives the setup wizard (setup.spec.ts) on a fresh
// self-host: no users, no GitHub, passkeys at http://localhost:<port>.
func TestSetupE2E(t *testing.T) {
	if _, err := exec.LookPath("bunx"); err != nil {
		t.Skip("bunx not found; skipping browser e2e")
	}
	specs := e2eSpecs(t, []string{"setup.spec.ts"})
	useReviewData(t)
	proxies, err := clientip.ParseProxies([]string{"127.0.0.1"})
	if err != nil {
		t.Fatalf("proxies: %v", err)
	}
	defer clientip.Use(proxies)()

	sqlDB := dbtest.Open(t)
	usrs := users.NewPostgresStore(sqlDB)
	rps := registry.NewPostgresStore(sqlDB)
	sess := sessions.NewStore(sqlDB)
	devs := devices.NewPostgresStore(sqlDB)
	bus := events.New()
	root := repocachetest.Root(t)
	srv, err := httpserver.New(&config.Config{RepoRoot: root}, "srv-token", usrs, rps, sess, devs, bus)
	if err != nil {
		t.Fatalf("httpserver.New: %v", err)
	}
	srv.WithAdminDB(sqlDB)
	srv.WithRecoveryCodes(recoverycodes.NewStore(sqlDB))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	base := fmt.Sprintf("http://localhost:%d", ln.Addr().(*net.TCPAddr).Port)
	rp, err := passkeys.New(base, "GitStack", nil)
	if err != nil {
		t.Fatalf("passkeys: %v", err)
	}
	srv.WithPasskeys(rp, true)
	tok, err := setup.NewToken(setupE2EToken)
	if err != nil {
		t.Fatal(err)
	}
	srv.WithSetup(setup.New(tok, db.New(sqlDB).CountUsers))
	// The rest of setup, on /admin/server: stored settings, and Connect
	// GitHub on the stand-in for GitHub, served by the server.
	st, err := settings.Open(t.Context(), sqlDB, "srv-token", settings.Options{Env: func(string) (string, bool) { return "", false }})
	if err != nil {
		t.Fatal(err)
	}
	srv.WithServerSettings(st)
	gh, err := srv.UseLocalGitHubOAuth(githuboauth.Config{CallbackURL: base + "/auth/github/callback"}, nil, githuboauth.NewPendingStore(time.Now))
	if err != nil {
		t.Fatalf("github stand-in: %v", err)
	}
	if err := uiserver.RegisterRoutes(srv.Router(), uiserver.Options{
		Users: usrs, Repos: rps, RepoRoot: root, Sessions: sess, Devices: devs, Bus: bus,
		Feedback:       feedback.NewPostgresStore(sqlDB),
		SignInMethods:  srv.SignInMethods,
		RecoveryCodes:  srv.RecoveryCodes(),
		SetupOpen:      srv.SetupOpen,
		ServerSettings: st,
		PublicURL:      base,
		GitHubManifest: uiserver.GitHubManifestFlow{
			WebBase: gh.ManifestWebBase(), APIBase: gh.ManifestAPIBase(),
			Client: &http.Client{Transport: gh.Transport()},
		},
		UsagePayload: func(context.Context) (string, error) { return `{"instance_id": "e2e"}`, nil },
	}); err != nil {
		t.Fatalf("ui RegisterRoutes: %v", err)
	}
	ts := httptest.NewUnstartedServer(srv.Handler())
	_ = ts.Listener.Close()
	ts.Listener = ln
	ts.Start()
	t.Cleanup(ts.Close)

	runPlaywright(t, specs, "SETUP_BASE_URL="+base, "SETUP_TOKEN="+setupE2EToken)
	u, ok := usrs.ByHandle(t.Context(), "root")
	if !ok || !u.IsAdmin {
		t.Errorf("after the wizard, root = %+v, %v; want an admin", u, ok)
	}
	if st.Value(settings.SignupMode) != "open" || st.Value(settings.GitHubAppOwner) != "octo-dev" {
		t.Errorf("after the wizard: signup mode %q, App owner %q; want open and octo-dev",
			st.Value(settings.SignupMode), st.Value(settings.GitHubAppOwner))
	}
}
