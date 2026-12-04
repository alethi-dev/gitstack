package main

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/settings"
)

// dbWithStoredGitHubApp stores a GitHub App as the setup wizard does, sealed under
// key, beside a plain setting, and returns the database.
func dbWithStoredGitHubApp(t *testing.T, key string) (*sql.DB, string) {
	t.Helper()
	sqlDB, url := dbtest.OpenURL(t)
	none := func(string) (string, bool) { return "", false }
	st, err := settings.Open(t.Context(), sqlDB, key, settings.Options{Env: none})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(t.Context(), map[settings.Name]string{
		settings.GitHubAppID: "123", settings.GitHubAppSlug: "acme-gitstack",
		settings.GitHubAppClientID: "Iv1.abc", settings.GitHubAppClientSecret: "client-secret",
		settings.GitHubAppPrivateKey: "-----BEGIN RSA PRIVATE KEY-----", settings.GitHubAppWebhookSecret: "hook-secret",
		settings.GitHubAppName: "Acme GitStack", settings.GitHubAppURL: "https://github.com/apps/acme-gitstack",
		settings.GitHubAppOwner: "acme", settings.GitHubAppOwnerURL: "https://github.com/acme",
		settings.SignupMode: "open",
	}, ""); err != nil {
		t.Fatal(err)
	}
	return sqlDB, url
}

// openWith loads the stored settings under key, as the server's gate does.
func openWith(t *testing.T, sqlDB *sql.DB, key string) (*settings.Store, error) {
	t.Helper()
	return settings.Open(t.Context(), sqlDB, key, settings.Options{Env: func(string) (string, bool) { return "", false }})
}

func runForget(t *testing.T, url string, yes bool, answer string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := forgetGitHubAction(context.Background(), url, yes, strings.NewReader(answer), &out)
	return out.String(), err
}

// A server whose secret key is lost waits on the sealed App settings; the
// command removes the stored App, with no key, once confirmed, and the
// settings then load under the new key with the plain ones kept.
func TestForgetGitHubAfterALostKey(t *testing.T) {
	sqlDB, url := dbWithStoredGitHubApp(t, "the-lost-key")
	var oe *settings.OpenError
	if _, err := openWith(t, sqlDB, "a-new-key"); !errors.As(err, &oe) {
		t.Fatalf("Load under another key = %v; want an OpenError", err)
	}

	out, err := runForget(t, url, false, "y\n")
	if err != nil {
		t.Fatalf("forget-github: %v\n%s", err, out)
	}
	for _, want := range []string{
		`"Acme GitStack" (https://github.com/apps/acme-gitstack)`,
		"gh_app_private_key (sealed)",
		"Remove them? [y/N]",
		"Removed 10 settings: gh_app_client_id, gh_app_client_secret,",
		"within a few seconds",
		"until it restarts",
		"https://github.com/apps/acme-gitstack",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not say %q:\n%s", want, out)
		}
	}
	st, err := openWith(t, sqlDB, "a-new-key")
	if err != nil {
		t.Fatalf("Load under the new key after forget-github: %v", err)
	}
	if st.HasStoredGitHubApp() {
		t.Error("the App is still stored")
	}
	if v := st.Value(settings.SignupMode); v != "open" {
		t.Errorf("signup_mode = %q; want it kept", v)
	}
	var audited int
	if err := sqlDB.QueryRow(`SELECT count(*) FROM admin_audit WHERE action = 'settings.forget_github'`).Scan(&audited); err != nil || audited != 1 {
		t.Errorf("audit rows = %d, %v; want 1", audited, err)
	}
}

// Without a yes the command removes nothing and says so.
func TestForgetGitHubNeedsConfirmation(t *testing.T) {
	for _, answer := range []string{"n\n", "", "nope\n"} {
		sqlDB, url := dbWithStoredGitHubApp(t, "key")
		out, err := runForget(t, url, false, answer)
		if err == nil || !strings.Contains(err.Error(), "nothing removed") {
			t.Errorf("answer %q: err = %v; want a refusal saying nothing was removed\n%s", answer, err, out)
		}
		if st, err := openWith(t, sqlDB, "key"); err != nil || !st.HasStoredGitHubApp() {
			t.Errorf("answer %q: the App is gone (%v)", answer, err)
		}
	}
}

// --yes removes without asking.
func TestForgetGitHubYes(t *testing.T) {
	sqlDB, url := dbWithStoredGitHubApp(t, "key")
	out, err := runForget(t, url, true, "")
	if err != nil {
		t.Fatalf("forget-github --yes: %v\n%s", err, out)
	}
	if strings.Contains(out, "[y/N]") {
		t.Errorf("--yes asked anyway:\n%s", out)
	}
	if st, err := openWith(t, sqlDB, "other"); err != nil || st.HasStoredGitHubApp() {
		t.Errorf("after --yes: %v, stored = %v", err, err == nil && st.HasStoredGitHubApp())
	}
}

// With no App stored there is nothing to do, and the command says so.
func TestForgetGitHubNothingStored(t *testing.T) {
	_, url := dbtest.OpenURL(t)
	out, err := runForget(t, url, false, "")
	if err != nil {
		t.Fatalf("forget-github with nothing stored: %v", err)
	}
	if !strings.Contains(out, "No GitHub App is stored") {
		t.Errorf("output:\n%s", out)
	}
}

// Every sealed setting the server knows is one of the stored App's: the
// command's way back covers every row a lost key leaves unopenable. A new
// sealed setting fails here until the command handles it.
func TestEverySealedSettingIsTheGitHubApps(t *testing.T) {
	for _, n := range settings.Names() {
		if d, _ := settings.Lookup(n); d.Secret && !slices.Contains(settings.GitHubAppSettings, n) {
			t.Errorf("%s is sealed but forget-github leaves it", n)
		}
	}
}
