package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/loginlinks"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// loginLinkConfig is a server over the app database at url, with GitHub
// sign-in and an https domain (production's shape).
func loginLinkConfig(url string) *config.Config {
	return &config.Config{
		AppDB:              config.AppDBConfig{DatabaseURL: url},
		CanonicalPublicURL: "https://git.example.com",
		GitHubOAuth:        config.GitHubOAuthConfig{ClientID: "Iv1.test"},
	}
}

// runLoginLink runs the command and returns its link line and its notes.
func runLoginLink(t *testing.T, cfg *config.Config, handle string, admin bool) (string, string, error) {
	t.Helper()
	return runLoginLinkWith(t, cfg, "login-link-test-key", handle, admin)
}

// runLoginLinkWith is runLoginLink with the server's GITSTACK_SECRET_KEY.
func runLoginLinkWith(t *testing.T, cfg *config.Config, secretKey, handle string, admin bool) (string, string, error) {
	t.Helper()
	var out, notes bytes.Buffer
	err := loginLinkAction(context.Background(), cfg, secretKey, handle, admin, &out, &notes)
	return strings.TrimSpace(out.String()), notes.String(), err
}

// tokenOf is the link's token: its fragment.
func tokenOf(t *testing.T, link, prefix string) string {
	t.Helper()
	tok, ok := strings.CutPrefix(link, prefix+"#")
	if !ok || tok == "" {
		t.Fatalf("link = %q, want %s#<token>", link, prefix)
	}
	return tok
}

// auditRows is the auth.login_link rows' targets and args.
func auditRows(t *testing.T, sqlDB *sql.DB) []map[string]any {
	t.Helper()
	rows, err := sqlDB.Query(`SELECT target_id, args FROM admin_audit WHERE action = 'auth.login_link' ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var target, args string
		if err := rows.Scan(&target, &args); err != nil {
			t.Fatal(err)
		}
		m := map[string]any{}
		if err := json.Unmarshal([]byte(args), &m); err != nil {
			t.Fatal(err)
		}
		m["target"] = target
		out = append(out, m)
	}
	return out
}

func TestLoginLinkForAnAccount(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	us := users.NewPostgresStore(sqlDB)
	const alice = "01HZAAAAAAAAAAAAAAAAAAAAAA"
	if err := us.Add(t.Context(), users.User{ULID: alice, Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	link, notes, err := runLoginLink(t, loginLinkConfig(url), "Alice", true)
	if err != nil {
		t.Fatalf("login-link: %v", err)
	}
	tok := tokenOf(t, link, "https://git.example.com/login/link")
	if strings.Contains(notes, tok) {
		t.Fatalf("notes carry the token: %q", notes)
	}
	if strings.Contains(notes, "warning") {
		t.Fatalf("notes warn on a server with GitHub: %q", notes)
	}
	// --admin is the link's, not the account's, until the recovery
	// completes.
	if u, _ := us.ByHandle(t.Context(), "alice"); u.IsAdmin {
		t.Fatal("--admin made the account an admin at mint")
	}
	got, err := loginlinks.NewStore(sqlDB).Use(t.Context(), tok)
	if err != nil || got.UserULID != alice || !got.Admin {
		t.Fatalf("use = %+v, %v; want alice's link with admin", got, err)
	}
	rows := auditRows(t, sqlDB)
	if len(rows) != 1 || rows[0]["target"] != alice || rows[0]["admin"] != true || rows[0]["created"] != false {
		t.Fatalf("audit = %v, want one auth.login_link for alice, admin, not created", rows)
	}
}

func TestLoginLinkRefuses(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(t.Context(), users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := us.Add(t.Context(), users.User{ULID: "01HZBBBBBBBBBBBBBBBBBBBBBB", Handle: "bob", Disabled: true}); err != nil {
		t.Fatal(err)
	}
	cfg := loginLinkConfig(url)
	for handle, want := range map[string]string{
		// A server with accounts creates none.
		"carol": "no account @carol",
		"bob":   "@bob is disabled",
	} {
		link, _, err := runLoginLink(t, cfg, handle, false)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("login-link %s: err = %v, want %q", handle, err, want)
		}
		if link != "" {
			t.Errorf("login-link %s printed %q", handle, link)
		}
	}
	if rows := auditRows(t, sqlDB); len(rows) != 0 {
		t.Fatalf("refusals audited: %v", rows)
	}
}

// On a server with no accounts the command creates the first, after the
// handle checks signup makes.
func TestLoginLinkCreatesTheFirstAccount(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	cfg := loginLinkConfig(url)
	for handle, want := range map[string]string{
		"admin":     "reserved",
		"settings":  "reserved",
		"-bad-":     "not a valid handle",
		"has space": "not a valid handle",
	} {
		if _, _, err := runLoginLink(t, cfg, handle, true); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("login-link %q: err = %v, want %q", handle, err, want)
		}
	}
	link, notes, err := runLoginLink(t, cfg, "root", true)
	if err != nil {
		t.Fatalf("login-link: %v", err)
	}
	if !strings.Contains(notes, "created @root") {
		t.Fatalf("notes = %q, want the account named as created", notes)
	}
	u, ok := users.NewPostgresStore(sqlDB).ByHandle(t.Context(), "root")
	if !ok || u.IsAdmin {
		t.Fatalf("root = %+v, %v; want a new account, not an admin yet", u, ok)
	}
	ids, err := users.NewPostgresStore(sqlDB).Identities(t.Context(), u.ULID)
	if err != nil || len(ids) != 0 {
		t.Fatalf("identities = %v, %v; want none until the recovery adds one", ids, err)
	}
	if _, err := loginlinks.NewStore(sqlDB).Use(t.Context(), tokenOf(t, link, "https://git.example.com/login/link")); err != nil {
		t.Fatalf("use: %v", err)
	}
	if rows := auditRows(t, sqlDB); len(rows) != 1 || rows[0]["created"] != true {
		t.Fatalf("audit = %v, want one row marked created", rows)
	}
	// Now the server has an account, so another handle is refused.
	if _, _, err := runLoginLink(t, cfg, "second", false); err == nil || !strings.Contains(err.Error(), "no account @second") {
		t.Fatalf("second account: err = %v, want refusal", err)
	}
}

// Without GITSTACK_PUBLIC_URL the command prints the path and says where
// to open it.
func TestLoginLinkWithoutAPublicURL(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	if err := users.NewPostgresStore(sqlDB).Add(t.Context(), users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	cfg := loginLinkConfig(url)
	cfg.CanonicalPublicURL = ""
	link, notes, err := runLoginLink(t, cfg, "alice", false)
	if err != nil {
		t.Fatalf("login-link: %v", err)
	}
	tokenOf(t, link, "/login/link")
	if !strings.Contains(notes, "GITSTACK_PUBLIC_URL is not set: open this path on the server's own address.") {
		t.Fatalf("notes = %q, want the unset public URL named", notes)
	}
}

// A server with no method an account can add (an IP public URL, so no
// passkeys; no GitHub or OIDC; dev login does not count) is warned about
// before the link prints.
func TestLoginLinkWarnsWithNoMethodToAdd(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	if err := users.NewPostgresStore(sqlDB).Add(t.Context(), users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice"}); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		AppDB:              config.AppDBConfig{DatabaseURL: url},
		CanonicalPublicURL: "http://10.0.0.5:8080",
		Auth:               config.AuthConfig{DevAuth: true},
	}
	link, notes, err := runLoginLink(t, cfg, "alice", false)
	if err != nil {
		t.Fatalf("login-link: %v", err)
	}
	tokenOf(t, link, "http://10.0.0.5:8080/login/link")
	if !strings.Contains(notes, "warning: this server has no sign-in method the account can add") ||
		!strings.Contains(notes, "for an admin (or a link minted with --admin) lists the settings") {
		t.Fatalf("notes = %q, want the no-method warning", notes)
	}
	if loginLinkWarning(signInMethodsFor(loginLinkConfig(url), false)) != "" {
		t.Fatal("warned on a server with GitHub")
	}
	passkeyOnly := &config.Config{CanonicalPublicURL: "https://git.example.com"}
	if loginLinkWarning(signInMethodsFor(passkeyOnly, false)) != "" {
		t.Fatal("warned on a server with passkeys")
	}
}

// An account that already signs in with every method the server offers
// that it could link (GitHub here), on a server with no passkeys, has
// nothing to add: the command warns, and still prints the link.
func TestLoginLinkWarnsWithNothingLeftToAdd(t *testing.T) {
	sqlDB, url := dbtest.OpenURL(t)
	us := users.NewPostgresStore(sqlDB)
	if err := us.Add(t.Context(), users.User{ULID: "01HZAAAAAAAAAAAAAAAAAAAAAA", Handle: "alice", GitHubID: 4242, GitHubLogin: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := us.Add(t.Context(), users.User{ULID: "01HZBBBBBBBBBBBBBBBBBBBBBB", Handle: "bob"}); err != nil {
		t.Fatal(err)
	}
	cfg := loginLinkConfig(url)
	cfg.CanonicalPublicURL = "http://10.0.0.5:8080" // no passkeys
	const want = "warning: @alice already signs in with every method this server offers that an account can link"
	link, notes, err := runLoginLink(t, cfg, "alice", false)
	if err != nil {
		t.Fatalf("login-link: %v", err)
	}
	tokenOf(t, link, "http://10.0.0.5:8080/login/link")
	if !strings.Contains(notes, want) {
		t.Fatalf("notes = %q, want the nothing-left warning", notes)
	}
	// bob has no GitHub sign-in, so he can add it.
	if _, notes, err := runLoginLink(t, cfg, "bob", false); err != nil || strings.Contains(notes, "warning") {
		t.Fatalf("bob: notes = %q, err = %v; want no warning", notes, err)
	}
	// With passkeys alice can always add one.
	cfg.CanonicalPublicURL = "https://git.example.com"
	if _, notes, err := runLoginLink(t, cfg, "alice", false); err != nil || strings.Contains(notes, "warning") {
		t.Fatalf("alice with passkeys: notes = %q, err = %v; want no warning", notes, err)
	}
}
