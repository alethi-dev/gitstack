package httpapi

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/oidc/oidctest"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/repos/repo/repotest"
)

// handleContacts gives every user the contact email <handle>@mail.example.
type handleContacts struct{}

func (handleContacts) Contact(_ context.Context, u *users.User) (string, error) {
	return u.Handle + "@mail.example", nil
}

// noticeBox is a server's notices, queued in an outbox of their own.
type noticeBox struct{ db *sql.DB }

// wireNotices queues srv's notices in a fresh outbox, nothing sent.
func wireNotices(t *testing.T, srv *Server) *noticeBox {
	t.Helper()
	sqlDB := dbtest.Open(t)
	srv.WithNotices(notices.NewNotifier(notices.NewOutbox(sqlDB, nil), handleContacts{}, "https://gitstack.example"))
	return &noticeBox{db: sqlDB}
}

// queued is every queued notice as "to | subject", oldest first.
func (b *noticeBox) queued(t *testing.T) []string {
	t.Helper()
	rows, err := b.db.Query(`SELECT to_addr, subject FROM email_outbox ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var to, subject string
		if err := rows.Scan(&to, &subject); err != nil {
			t.Fatal(err)
		}
		out = append(out, to+" | "+subject)
	}
	return out
}

// text is the text part of the notice to to.
func (b *noticeBox) text(t *testing.T, to string) string {
	t.Helper()
	var body string
	if err := b.db.QueryRow(`SELECT body_text FROM email_outbox WHERE to_addr = $1 ORDER BY id DESC LIMIT 1`, to).Scan(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func wantQueued(t *testing.T, b *noticeBox, want ...string) {
	t.Helper()
	if got := b.queued(t); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("queued = %q; want %q", got, want)
	}
}

func TestNoticePasskeyAdded(t *testing.T) {
	t.Parallel()
	e := newPasskeyEnv(t, config.AuthConfig{})
	box := wireNotices(t, e.srv)
	e.addPasskey(t, newAuthenticator(), "ana-sid", "Work laptop")
	wantQueued(t, box, "ana@mail.example | A passkey was added to your GitStack account")
	if body := box.text(t, "ana@mail.example"); !strings.Contains(body, `A passkey named "Work laptop" was added to @ana`) {
		t.Errorf("text:\n%s", body)
	}
}

func TestNoticeGitHubSignInLinked(t *testing.T) {
	t.Parallel()
	e := newLinkEnv(t)
	box := wireNotices(t, e.srv.Server)
	e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo"}, e.sid)
	wantQueued(t, box, "octo@mail.example | A sign-in method was added to your GitStack account")
	if body := box.text(t, "octo@mail.example"); !strings.Contains(body, "GitHub (@Octo) can now sign in to @octo") {
		t.Errorf("text:\n%s", body)
	}
	// Linking it again changes nothing and tells no one.
	e.link(t, users.GitHubProfile{ID: 4242, Login: "Octo"}, e.sid)
	if got := box.queued(t); len(got) != 1 {
		t.Errorf("queued after a repeat link = %q", got)
	}
}

func TestNoticeOIDCSignInLinked(t *testing.T) {
	t.Parallel()
	e := newOIDCEnv(t, oidcOpts{})
	box := wireNotices(t, e.srv)
	b := e.signedIn(e.ben, time.Now())
	s, _, _ := b.session()
	b.answer(b.toProvider(b.post("/auth/oidc/link", url.Values{"csrf": {s.CSRFToken}})), &oidctest.Account{Subject: "ben-sub", PreferredUsername: "ben.b"})
	wantQueued(t, box, "ben@mail.example | A sign-in method was added to your GitStack account")
	if body := box.text(t, "ben@mail.example"); !strings.Contains(body, e.srv.OIDCLabel()+" (ben.b) can now sign in to @ben") {
		t.Errorf("text:\n%s", body)
	}
}

func TestNoticeRecoveryCodeUsed(t *testing.T) {
	t.Parallel()
	e := newCodesEnv(t)
	box := wireNotices(t, e.srv)
	codes := e.set(t, e.ana)
	if w := e.useCode(t, "", "ana", codes[0]); w.Code != http.StatusSeeOther {
		t.Fatalf("use = %d", w.Code)
	}
	wantQueued(t, box, "ana@mail.example | A recovery code was used on your GitStack account")
	if body := box.text(t, "ana@mail.example"); !strings.Contains(body, "9 codes are left.") {
		t.Errorf("text:\n%s", body)
	}
	// A wrong code tells no one.
	e.useCode(t, "", "ana", codes[0])
	if got := box.queued(t); len(got) != 1 {
		t.Errorf("queued after a refused code = %q", got)
	}
}

// The deleted account's contact email gets the notice, read before the
// delete; a refused delete sends nothing.
func TestNoticeAccountDeleted(t *testing.T) {
	t.Parallel()
	admin, bob := adminUser(), bobUser()
	srv, ts := newServerWithUsersAndRepos(t, []users.User{admin, bob}, nil)
	box := wireNotices(t, srv)
	res := doAuthReq(t, ts, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("delete = %d", res.StatusCode)
	}
	wantQueued(t, box, "bob@mail.example | Your GitStack account was deleted")
	// No settings link once the account is gone; only the server's home
	// page under the card.
	if body := box.text(t, "bob@mail.example"); strings.Contains(body, "/settings") || strings.Count(body, "https://") != 1 {
		t.Errorf("the deleted notice links somewhere:\n%s", body)
	}

	refusedSrv, refusedTS := newServerWithUsersAndRepos(t, []users.User{admin, bob},
		[]registry.Repo{{ID: repotest.ID("bob", "site"), Namespace: "bob", Name: "site", OwnerULID: bob.ULID,
			CreatedAt: "t", Visibility: registry.VisibilityPrivate}})
	refusedBox := wireNotices(t, refusedSrv)
	res = doAuthReq(t, refusedTS, http.MethodDelete, "/api/v1/admin/users/bob", "", adminToken)
	res.Body.Close()
	if res.StatusCode != http.StatusConflict {
		t.Fatalf("refused delete = %d", res.StatusCode)
	}
	wantQueued(t, refusedBox)
}

// A first Connect GitHub adds GitHub sign-in, and tells the account.
func TestNoticeGitHubConnectAddsSignIn(t *testing.T) {
	t.Parallel()
	alice := aliceUser()
	alice.GitHubLogin = ""
	srv, ts := newServerWithUsersAndRepos(t, []users.User{alice}, nil)
	box := wireNotices(t, srv)
	res := connectGitHub(t, srv, ts.URL, &redirectInstallProvider{account: githubapp.UserAccount{ID: 4100, Login: "Alice-GH"}})
	if res.StatusCode != http.StatusFound {
		t.Fatalf("callback = %d; want 302", res.StatusCode)
	}
	wantQueued(t, box, "alice@mail.example | A sign-in method was added to your GitStack account")
	if body := box.text(t, "alice@mail.example"); !strings.Contains(body, "GitHub (@Alice-GH) can now sign in to @alice") {
		t.Errorf("text:\n%s", body)
	}
}
