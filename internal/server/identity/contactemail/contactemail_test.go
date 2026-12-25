package contactemail_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db/dbtest"
	"github.com/alethi-dev/gitstack/internal/server/identity/contactemail"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

func TestMain(m *testing.M) { dbtest.Main(m) }

type fixture struct {
	store *contactemail.Store
	users *users.PostgresStore
	now   time.Time
	mu    sync.Mutex
}

func (f *fixture) clock() time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.now
}

func (f *fixture) add(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

// newFixture has joel (GitHub, with an account email and two verified
// addresses, one a noreply) and pat (a passkey user with no email).
func newFixture(t *testing.T) (*fixture, *users.User, *users.User) {
	t.Helper()
	sqlDB := dbtest.Open(t)
	us := users.NewPostgresStore(sqlDB)
	ctx := context.Background()
	joel, err := us.Create(ctx, users.NewGitHubUser(users.GitHubProfile{
		ID: 4102, Login: "joel-gh", Email: "joel@work.example",
		VerifiedEmails: []string{"joel@work.example", "a-joel@home.example", "4102+joel-gh@users.noreply.github.com"},
	}, "joel", ""))
	if err != nil {
		t.Fatal(err)
	}
	if err := us.Add(ctx, users.User{ULID: "01HZPATPATPATPATPATPATPATP", Handle: "pat"}); err != nil {
		t.Fatal(err)
	}
	pat, _ := us.ByHandle(ctx, "pat")
	f := &fixture{users: us, now: time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)}
	f.store = contactemail.New(sqlDB, us)
	f.store.SetClock(f.clock)
	return f, joel, pat
}

func contact(t *testing.T, f *fixture, u *users.User) string {
	t.Helper()
	got, err := f.store.Contact(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// The default is the account email; a choice wins while it is verified;
// noreply addresses are never offered; a user with no email has none.
func TestContactDefaultAndChoice(t *testing.T) {
	ctx := context.Background()
	f, joel, pat := newFixture(t)
	if got := contact(t, f, joel); got != "joel@work.example" {
		t.Errorf("default = %q; want the account email", got)
	}
	if got := contact(t, f, pat); got != "" {
		t.Errorf("passkey user's contact = %q; want none", got)
	}
	choices, err := f.store.Choices(ctx, joel.ULID)
	if err != nil {
		t.Fatal(err)
	}
	if len(choices) != 2 || choices[0].Address != "a-joel@home.example" || choices[1].Address != "joel@work.example" {
		t.Errorf("choices = %+v; want the two that receive mail", choices)
	}
	if err := f.store.Choose(ctx, joel.ULID, "4102+joel-gh@users.noreply.github.com"); !errors.Is(err, contactemail.ErrNotChoice) {
		t.Errorf("choose noreply = %v; want ErrNotChoice", err)
	}
	if err := f.store.Choose(ctx, joel.ULID, "stranger@example.com"); !errors.Is(err, contactemail.ErrNotChoice) {
		t.Errorf("choose an unverified address = %v; want ErrNotChoice", err)
	}
	if err := f.store.Choose(ctx, joel.ULID, "A-Joel@Home.example"); err != nil {
		t.Fatal(err)
	}
	if got := contact(t, f, joel); got != "a-joel@home.example" {
		t.Errorf("after choosing = %q", got)
	}
	// GitHub stops listing the chosen address: back to the default.
	if err := f.users.SetGitHubEmails(ctx, joel.ULID, 4102, "", []string{"joel@work.example"}); err != nil {
		t.Fatal(err)
	}
	if got := contact(t, f, joel); got != "joel@work.example" {
		t.Errorf("after the choice went away = %q; want the default", got)
	}
}

func TestPickFallsBackToFirst(t *testing.T) {
	choices := []users.Email{{Address: "b@example.com"}, {Address: "c@example.com"}}
	if got := contactemail.Pick(&users.User{Email: "gone@example.com"}, choices, ""); got != "b@example.com" {
		t.Errorf("Pick = %q; want the first", got)
	}
	if got := contactemail.Pick(&users.User{}, nil, "b@example.com"); got != "" {
		t.Errorf("Pick with no choices = %q", got)
	}
}

func TestCleanAddress(t *testing.T) {
	for in, ok := range map[string]bool{
		" Pat@Example.com ":             true,
		"pat@example":                   false,
		"Pat <pat@example.com>":         false,
		"pat@users.noreply.github.com":  false,
		"pat@users.noreply.gitstack.sh": false,
		"":                              false,
		"pat@exa mple.com":              false,
	} {
		got, err := contactemail.CleanAddress(in)
		if (err == nil) != ok {
			t.Errorf("CleanAddress(%q) = %q, %v; want ok %v", in, got, err, ok)
		}
	}
	if got, _ := contactemail.CleanAddress(" Pat@Example.com "); got != "pat@example.com" {
		t.Errorf("cleaned = %q", got)
	}
}

// A passkey user adds an address: the link confirms once, for them only,
// and the address becomes a verified email and their contact email.
func TestConfirmFlow(t *testing.T) {
	ctx := context.Background()
	f, joel, pat := newFixture(t)
	addr, token, err := f.store.Start(ctx, pat.ULID, " Pat@Example.com ")
	if err != nil {
		t.Fatal(err)
	}
	if addr != "pat@example.com" || len(token) < 40 {
		t.Fatalf("start = %q, token of %d chars", addr, len(token))
	}
	if got, err := f.store.Pending(ctx, pat.ULID, token); err != nil || got != "pat@example.com" {
		t.Fatalf("pending = %q, %v", got, err)
	}
	// Another signed-in account cannot use the link.
	if _, err := f.store.Confirm(ctx, joel.ULID, token); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Fatalf("confirm as joel = %v; want ErrLinkInvalid", err)
	}
	if _, err := f.store.Pending(ctx, joel.ULID, token); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Fatalf("pending as joel = %v", err)
	}
	got, err := f.store.Confirm(ctx, pat.ULID, token)
	if err != nil || got != "pat@example.com" {
		t.Fatalf("confirm = %q, %v", got, err)
	}
	if _, err := f.store.Confirm(ctx, pat.ULID, token); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Fatalf("second confirm = %v; want ErrLinkInvalid", err)
	}
	emails, _ := f.users.Emails(ctx, pat.ULID)
	if len(emails) != 1 || emails[0].Address != "pat@example.com" || emails[0].Source != users.EmailSourceConfirmed {
		t.Fatalf("emails = %+v", emails)
	}
	if c := contact(t, f, pat); c != "pat@example.com" {
		t.Errorf("contact = %q", c)
	}
}

// GitHub listing a confirmed address and later dropping it leaves it
// confirmed.
func TestConfirmedSurvivesGitHub(t *testing.T) {
	ctx := context.Background()
	f, joel, _ := newFixture(t)
	_, token, err := f.store.Start(ctx, joel.ULID, "joel@extra.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Confirm(ctx, joel.ULID, token); err != nil {
		t.Fatal(err)
	}
	for _, list := range [][]string{{"joel@work.example", "joel@extra.example"}, {"joel@work.example"}} {
		if err := f.users.SetGitHubEmails(ctx, joel.ULID, 4102, "", list); err != nil {
			t.Fatal(err)
		}
	}
	emails, _ := f.users.Emails(ctx, joel.ULID)
	found := false
	for _, e := range emails {
		if e.Address == "joel@extra.example" {
			found = e.Source == users.EmailSourceConfirmed
		}
	}
	if !found {
		t.Errorf("emails = %+v; want joel@extra.example still confirmed", emails)
	}
	if c := contact(t, f, joel); c != "joel@extra.example" {
		t.Errorf("contact = %q", c)
	}
}

// Expired links confirm nothing; a newer link for the address spends the
// older one.
func TestConfirmExpiryAndSupersede(t *testing.T) {
	ctx := context.Background()
	f, _, pat := newFixture(t)
	_, old, err := f.store.Start(ctx, pat.ULID, "pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	_, fresh, err := f.store.Start(ctx, pat.ULID, "pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Confirm(ctx, pat.ULID, old); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Errorf("superseded link = %v; want ErrLinkInvalid", err)
	}
	f.add(contactemail.LinkTTL + time.Second)
	if _, err := f.store.Confirm(ctx, pat.ULID, fresh); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Errorf("expired link = %v; want ErrLinkInvalid", err)
	}
	if _, err := f.store.Confirm(ctx, pat.ULID, ""); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Errorf("empty token = %v", err)
	}
}

// Two confirms of one link at once: exactly one wins.
func TestConfirmRace(t *testing.T) {
	ctx := context.Background()
	f, _, pat := newFixture(t)
	_, token, err := f.store.Start(ctx, pat.ULID, "pat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	wins := 0
	confirm := func() {
		if _, err := f.store.Confirm(ctx, pat.ULID, token); err == nil {
			mu.Lock()
			wins++
			mu.Unlock()
		}
	}
	dbtest.Together(confirm, confirm, confirm)
	if wins != 1 {
		t.Errorf("%d confirms won; want 1", wins)
	}
}

// An address another user holds is refused at the confirm, and the link
// is spent.
func TestConfirmAddressTaken(t *testing.T) {
	ctx := context.Background()
	f, _, pat := newFixture(t)
	_, token, err := f.store.Start(ctx, pat.ULID, "joel@work.example")
	if err != nil {
		t.Fatalf("start for an address someone holds = %v; the form must not tell", err)
	}
	if _, err := f.store.Confirm(ctx, pat.ULID, token); !errors.Is(err, contactemail.ErrAddressTaken) {
		t.Fatalf("confirm = %v; want ErrAddressTaken", err)
	}
	if _, err := f.store.Pending(ctx, pat.ULID, token); !errors.Is(err, contactemail.ErrLinkInvalid) {
		t.Errorf("link still live after the refusal: %v", err)
	}
	if emails, _ := f.users.Emails(ctx, pat.ULID); len(emails) != 0 {
		t.Errorf("emails = %+v; want none", emails)
	}
}

// PerUser links an hour per user, PerAddress a day per address.
func TestStartRateLimits(t *testing.T) {
	ctx := context.Background()
	f, joel, pat := newFixture(t)
	for i := range contactemail.PerUser {
		if _, _, err := f.store.Start(ctx, pat.ULID, "pat@example.com"); err != nil {
			t.Fatalf("link %d: %v", i+1, err)
		}
	}
	if _, _, err := f.store.Start(ctx, pat.ULID, "other@example.com"); !errors.Is(err, contactemail.ErrRateLimited) {
		t.Fatalf("link over the per-user limit = %v", err)
	}
	f.add(61 * time.Minute)
	// Pat's hour is over, but pat@example.com had its five today.
	if _, _, err := f.store.Start(ctx, joel.ULID, "pat@example.com"); !errors.Is(err, contactemail.ErrRateLimited) {
		t.Fatalf("link over the per-address limit = %v", err)
	}
	if _, _, err := f.store.Start(ctx, pat.ULID, "other@example.com"); err != nil {
		t.Fatalf("a new hour for pat: %v", err)
	}
	f.add(24 * time.Hour)
	if _, _, err := f.store.Start(ctx, joel.ULID, "pat@example.com"); err != nil {
		t.Fatalf("a new day for the address: %v", err)
	}
}
