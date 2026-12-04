package server_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/methods"
	"github.com/alethi-dev/gitstack/internal/server/identity/recoverycodes"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/notices"
	"github.com/alethi-dev/gitstack/ui/server"
	"github.com/alethi-dev/gitstack/ui/server/testutil"
)

// handleContacts gives every user the contact email <handle>@mail.example.
type handleContacts struct{}

func (handleContacts) Contact(_ context.Context, u *users.User) (string, error) {
	return u.Handle + "@mail.example", nil
}

// noticesServer is codesServer with notices queued in the server's own
// outbox (never sent).
func noticesServer(t *testing.T) (*contactEnv, *recoverycodes.Store) {
	t.Helper()
	env := &contactEnv{mail: &mailbox{}, audit: &signInAudit{}}
	set := methods.NewSet(pageMethod{"github", "GitHub"}, pageMethod{"passkey", "Passkey"})
	var store *recoverycodes.Store
	_, hs, opts := testutil.NewTestServerWithDB(t, func(o *server.Options, sqlDB *sql.DB) {
		env.db = sqlDB
		store = recoverycodes.NewStore(sqlDB)
		o.SignInMethods = func() methods.Set { return set }
		o.RecoveryCodes = store
		o.Audit = env.audit.record
		o.Notices = notices.NewNotifier(notices.NewOutbox(sqlDB, env.mail), handleContacts{}, "https://gitstack.example")
	})
	env.hs, env.opts = hs, opts
	return env, store
}

// Removing a passkey tells the account, by the passkey's name.
func TestNoticeSignInRemoved(t *testing.T) {
	t.Parallel()
	env, _ := noticesServer(t)
	u, sid := signInUser(t, env.opts, "joel", 4501, time.Now())
	pk := addPasskey(t, env.opts, u, "cred-n1")
	if status, _, body := signInPost(t, env.hs, sid, removeForm(pk, false)); status != http.StatusOK {
		t.Fatalf("remove = %d %s", status, body)
	}
	if got := env.queued(t); len(got) != 1 || got[0] != "joel@mail.example | A passkey was removed from your GitStack account" {
		t.Fatalf("queued = %q", got)
	}
	var body string
	if err := env.db.QueryRow(`SELECT body_text FROM email_outbox`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, `The passkey "MacBook" was removed from @joel`) || !strings.Contains(body, "https://gitstack.example/settings#sign-in") {
		t.Errorf("text:\n%s", body)
	}
	// A refused removal (the last method) tells no one.
	signInPost(t, env.hs, sid, removeForm(users.GitHubIdentity(4501, "joel-gh"), false))
	if got := env.queued(t); len(got) != 1 {
		t.Errorf("queued after a refused removal = %q", got)
	}
}

// New codes from Settings tell the account; a signup's first set does not.
func TestNoticeRecoveryCodesMade(t *testing.T) {
	t.Parallel()
	env, store := noticesServer(t)
	_, sid := signInUser(t, env.opts, "joel", 4502, time.Now())
	if _, redirect := codesPost(t, env.hs, sid, "/settings/recovery-codes", nil); redirect != "/settings/recovery-codes" {
		t.Fatalf("generate redirect = %q", redirect)
	}
	if _, redirect := codesPost(t, env.hs, sid, "/settings/recovery-codes/done", url.Values{"saved": {"1"}}); redirect != "/settings#sign-in" {
		t.Fatalf("done redirect = %q", redirect)
	}
	if got := env.queued(t); len(got) != 1 || got[0] != "joel@mail.example | New recovery codes for your GitStack account" {
		t.Fatalf("queued = %q", got)
	}

	// A signup's set, held for its session, saved: no notice.
	_, signupSID := signInUser(t, env.opts, "pat", 4503, time.Now())
	codes, err := recoverycodes.Generate()
	if err != nil {
		t.Fatal(err)
	}
	pat, _ := env.opts.Users.ByHandle(context.Background(), "pat")
	if err := store.Hold(context.Background(), signupSID, recoverycodes.Held{UserULID: pat.ULID, Codes: codes, Signup: true}); err != nil {
		t.Fatal(err)
	}
	codesPost(t, env.hs, signupSID, "/settings/recovery-codes/done", url.Values{"saved": {"1"}})
	if ok, _ := store.Valid(context.Background(), pat.ULID, codes[0]); !ok {
		t.Fatal("the signup's set was not stored")
	}
	if got := env.queued(t); len(got) != 1 {
		t.Errorf("queued after a signup's set = %q", got)
	}
}
