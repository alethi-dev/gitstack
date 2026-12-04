package settings_test

import (
	"context"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

func storedApp() map[settings.Name]string {
	return map[settings.Name]string{
		settings.GitHubAppID: "42", settings.GitHubAppSlug: "my-gitstack",
		settings.GitHubAppClientID: "Iv1.app", settings.GitHubAppClientSecret: "app-secret",
		settings.GitHubAppPrivateKey: "pem", settings.GitHubAppWebhookSecret: "hook",
	}
}

func TestGitHubLayersTheStoredApp(t *testing.T) {
	ctx := context.Background()
	st, err := settings.Open(ctx, dbtest.Open(t), "k", settings.Options{Env: noEnv})
	if err != nil {
		t.Fatal(err)
	}
	envApp := config.GitHubAppConfig{SetupURL: "https://git.example/github/install/callback"}
	envOAuth := config.GitHubOAuthConfig{CallbackURL: "https://git.example/auth/github/callback"}

	app, oauth := st.GitHub(envApp, envOAuth)
	if app.Mode != "" || oauth.ClientID != "" {
		t.Fatalf("with nothing stored: app %+v, oauth %+v; want env's", app, oauth)
	}

	if err := st.Set(ctx, storedApp(), "01ADMIN"); err != nil {
		t.Fatal(err)
	}
	app, oauth = st.GitHub(envApp, envOAuth)
	if app.Mode != "github" || app.AppID != 42 || app.Slug != "my-gitstack" || app.PrivateKey != "pem" ||
		app.WebhookSecret != "hook" || app.SetupURL != envApp.SetupURL {
		t.Errorf("stored app = %+v", app)
	}
	if oauth.ClientID != "Iv1.app" || oauth.ClientSecret != "app-secret" || oauth.CallbackURL != envOAuth.CallbackURL {
		t.Errorf("sign-in = %+v; want the App's OAuth client at env's callback", oauth)
	}

	// Env's own sign-in client stays env's.
	_, oauth = st.GitHub(envApp, config.GitHubOAuthConfig{ClientID: "Iv1.env", ClientSecret: "env-secret"})
	if oauth.ClientID != "Iv1.env" {
		t.Errorf("sign-in = %+v; want env's client", oauth)
	}
	// An App env configures wins whole.
	if app, _ := st.GitHub(config.GitHubAppConfig{Mode: "local"}, envOAuth); app.Mode != "local" || app.AppID != 0 {
		t.Errorf("env's App = %+v; want it untouched", app)
	}
}
