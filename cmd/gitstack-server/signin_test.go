package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/settings"
	"github.com/alethi-dev/gitstack/internal/storage/pgtest"
)

// storeGitHubApp stores a GitHub App in the server settings sealed under
// key, as Admin > Server's Connect GitHub does.
func storeGitHubApp(t *testing.T, sqlDB *sql.DB, key string) {
	t.Helper()
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	storeGitHubAppKey(t, sqlDB, key, string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})))
}

// storeGitHubAppKey is storeGitHubApp with the App's private key.
func storeGitHubAppKey(t *testing.T, sqlDB *sql.DB, key, privateKey string) {
	t.Helper()
	st, err := settings.Open(t.Context(), sqlDB, key, settings.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(t.Context(), map[settings.Name]string{
		settings.GitHubAppID: "42", settings.GitHubAppSlug: "my-gitstack",
		settings.GitHubAppClientID: "Iv1.app", settings.GitHubAppClientSecret: "app-secret",
		settings.GitHubAppPrivateKey: privateKey, settings.GitHubAppWebhookSecret: "hook",
	}, "01HZAAAAAAAAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
}

// signInKey is the sign-in tests' GITSTACK_SECRET_KEY.
const signInKey = "signin-test-key"

// httpDomain is a server on a domain over plain http: no passkeys, and env
// names no GitHub client.
func httpDomain(url string) *config.Config {
	return &config.Config{
		CanonicalPublicURL: "http://git.example.com",
		AppDB:              config.AppDBConfig{DatabaseURL: url},
	}
}

// A GitHub App connected in Admin > Server signs people in with GitHub
// when env names no sign-in client, so it is a sign-in method: a server
// whose only method it is starts.
func TestSignInCountsTheStoredGitHubApp(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	cfg := httpDomain(url)
	if err := requireAuthConfigured(cfg, serverSignInMethods(t.Context(), cfg, signInKey)); err == nil ||
		!strings.Contains(err.Error(), "no_sign_in_method") || strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("nothing stored: %v; want the plain refusal", err)
	}
	storeGitHubApp(t, sqlDB, signInKey)
	m := serverSignInMethods(t.Context(), cfg, signInKey)
	if got := strings.Join(m.Names, ","); got != "github" {
		t.Fatalf("methods = %q; want github", got)
	}
	if err := requireAuthConfigured(cfg, m); err != nil {
		t.Fatalf("requireAuthConfigured: %v; want nil", err)
	}
}

// When env gives no method and the stored settings cannot be read, or
// hold an App the server cannot install, the server refuses, saying why
// the stored App could not count. A database never migrated has stored
// nothing, which is no error.
func TestSignInRefusalWhenTheStoreCannotBeRead(t *testing.T) {
	cfg := httpDomain("")
	cfg.AppDB.ConfigError = "GITSTACK_DATABASE_URL is not set"
	err := requireAuthConfigured(cfg, serverSignInMethods(t.Context(), cfg, signInKey))
	if err == nil || !strings.Contains(err.Error(), "no_sign_in_method") ||
		!strings.Contains(err.Error(), "Admin > Server could not be read: GITSTACK_DATABASE_URL is not set") {
		t.Fatalf("requireAuthConfigured = %v; want the refusal naming the unread store", err)
	}
	// A stored App the server cannot install signs no one in.
	sqlDB, url := dbtest.OpenURL(t)
	broken := httpDomain(url)
	storeGitHubAppKey(t, sqlDB, signInKey, "not a key")
	err = requireAuthConfigured(broken, serverSignInMethods(t.Context(), broken, signInKey))
	if err == nil || !strings.Contains(err.Error(), "the stored GitHub App is not usable: github app private key: missing PEM block") {
		t.Fatalf("a broken stored App: %v; want the refusal naming it", err)
	}
	fresh := httpDomain(pgtest.Fresh(t))
	err = requireAuthConfigured(fresh, serverSignInMethods(t.Context(), fresh, signInKey))
	if err == nil || !strings.Contains(err.Error(), "no_sign_in_method") || strings.Contains(err.Error(), "could not be read") {
		t.Fatalf("a fresh database: %v; want the plain refusal", err)
	}
}

// serve starts on a domain over http whose only sign-in method is a
// GitHub App connected in Admin > Server.
func TestServeStartsWithOnlyAStoredGitHubApp(t *testing.T) {
	url := pgtest.Fresh(t)
	sqlDB, err := db.Open(t.Context(), url, db.Options{MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	storeGitHubApp(t, sqlDB, bootSecretKey)
	sqlDB.Close()
	b := bootServerOn(t, url, "GITSTACK_PUBLIC_URL=http://git.example.com")
	b.waitReady(t)
	if !strings.Contains(b.out.String(), `"msg":"sign-in methods","methods":"github"`) ||
		strings.Contains(b.out.String(), "stored GitHub App not installed") {
		t.Fatalf("no GitHub sign-in logged:\n%s", b.out)
	}
}

// check-config passes the same server, listing GitHub.
func TestCheckConfigCountsTheStoredGitHubApp(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	env := prodLike(t)
	delete(env, "GITSTACK_GH_CLIENT_ID")
	delete(env, "GITSTACK_GH_CLIENT_SECRET")
	env["GITSTACK_PUBLIC_URL"] = "http://git.example.com"
	env["GITSTACK_DATABASE_URL"] = url
	storeGitHubApp(t, sqlDB, env["GITSTACK_SECRET_KEY"])
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || !res.OK || res.SignIn == nil || strings.Join(res.SignIn.Methods, ", ") != "github" ||
		!strings.Contains(text, "sign-in: github\n") {
		t.Fatalf("exit %d, %+v\n%s", code, res, text)
	}
}

// A deploy check of a server whose GITSTACK_SECRET_KEY Railway seals has
// only a placeholder key, which cannot open the stored App: with the key
// named in GITSTACK_CHECK_SEALED the check passes, assuming the App, and
// says it did not check it. A set key that is wrong still fails, as
// serve would refuse to start.
func TestCheckConfigWithASealedSecretKey(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	env := prodLike(t)
	delete(env, "GITSTACK_GH_CLIENT_ID")
	delete(env, "GITSTACK_GH_CLIENT_SECRET")
	env["GITSTACK_PUBLIC_URL"] = "http://git.example.com"
	env["GITSTACK_DATABASE_URL"] = url
	storeGitHubApp(t, sqlDB, env["GITSTACK_SECRET_KEY"])
	env["GITSTACK_SECRET_KEY"] = "a-placeholder-for-the-sealed-key"

	checkEnv(t, env)
	if code, res, _ := runCheck(t, true); code != 1 || !strings.Contains(res.Error, "do not open with this GITSTACK_SECRET_KEY") {
		t.Fatalf("a wrong key: exit %d, %+v", code, res)
	}
	env[checkSealedVar] = "GITSTACK_STRIPE_SECRET_KEY,GITSTACK_SECRET_KEY"
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || !res.OK || strings.Join(res.SignIn.Methods, ", ") != "github" ||
		!strings.Contains(text, "not checked: the GitHub App connected in Admin > Server ("+sealedKeyNote+")") {
		t.Fatalf("a sealed key: exit %d, %+v\n%s", code, res, text)
	}
	// The stored sign-up mode, read for open passkey signup on a
	// self-host, is not checked either.
	env["GITSTACK_PUBLIC_URL"] = "https://git.example.com"
	env["GITSTACK_PASSKEY_SIGNUP"] = "true"
	checkEnv(t, env)
	code, res, text = runCheck(t, true)
	if code != 0 || !res.OK || !strings.Contains(text, "not checked: the sign-up mode set in Admin > Server ("+sealedKeyNote+")") {
		t.Fatalf("a sealed key, passkey signup: exit %d, %+v\n%s", code, res, text)
	}
}

// login-link counts the stored App too: a recovery on that server can
// add GitHub, so it does not warn.
func TestLoginLinkCountsTheStoredGitHubApp(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	if err := users.NewPostgresStore(sqlDB).Add(t.Context(), users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	cfg := httpDomain(url)
	storeGitHubApp(t, sqlDB, signInKey)
	_, notes, err := runLoginLinkWith(t, cfg, signInKey, "alice", false)
	if err != nil || strings.Contains(notes, "warning") {
		t.Fatalf("notes = %q, err = %v; want no warning", notes, err)
	}
}

// storeSignupMode sets who can sign up, as Admin > Server's Sign-up
// section does.
func storeSignupMode(t *testing.T, sqlDB *sql.DB, key, mode string) {
	t.Helper()
	st, err := settings.Open(t.Context(), sqlDB, key, settings.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Set(t.Context(), map[settings.Name]string{settings.SignupMode: mode}, "01HZAAAAAAAAAAAAAAAAAAAAAA"); err != nil {
		t.Fatal(err)
	}
}

// Signup set to Anyone in Admin > Server, with passkey signup on and no
// hosted rule, warns at boot as GITSTACK_SIGNUP_MODE=open does, naming the
// admin page.
func TestServeWarnsOfOpenPasskeySignupSetInAdmin(t *testing.T) {
	url := pgtest.Fresh(t)
	sqlDB, err := db.Open(t.Context(), url, db.Options{MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	storeSignupMode(t, sqlDB, bootSecretKey, "open")
	sqlDB.Close()
	b := bootServerOn(t, url, "GITSTACK_PUBLIC_URL=http://localhost:8080")
	b.waitReady(t)
	if out := b.out.String(); !strings.Contains(out, "anyone can create an account with a passkey") || !strings.Contains(out, "Admin > Server") {
		t.Fatalf("no open passkey signup warning naming Admin > Server:\n%s", out)
	}
}

// check-config reads the same stored mode when env does not set it.
func TestCheckConfigWarnsOfOpenPasskeySignupSetInAdmin(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	env := prodLike(t)
	env["GITSTACK_DATABASE_URL"] = url
	storeSignupMode(t, sqlDB, env["GITSTACK_SECRET_KEY"], "open")
	checkEnv(t, env)
	code, res, text := runCheck(t, true)
	if code != 0 || res.Signup == nil || res.Signup.Mode != "open" || !strings.Contains(res.Signup.Warning, "Admin > Server") ||
		!strings.Contains(text, "warning: "+res.Signup.Warning) {
		t.Fatalf("exit %d, %+v\n%s", code, res.Signup, text)
	}
	// GITSTACK_SIGNUP_MODE decides over the stored mode.
	env["GITSTACK_SIGNUP_MODE"] = "closed"
	checkEnv(t, env)
	if code, res, text := runCheck(t, true); code != 0 || res.Signup.Mode != "closed" || res.Signup.Warning != "" {
		t.Fatalf("env closed: exit %d, %+v\n%s", code, res.Signup, text)
	}
}
