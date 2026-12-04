// Package contactemail picks the address a user's account emails go to,
// and confirms an address a user adds in Settings
// (docs/design/2026-11-21-transactional-email.md, "Where a user's mail
// goes").
//
// The contact email is one of the user's verified addresses (user_emails)
// that can receive mail: the one they chose, else their GitHub account
// email, else their first. A user with none gets no mail.
//
// Adding an address sends a link to it. Only the token's hash is stored;
// the link expires after LinkTTL, works once, and only for the account
// that asked, signed in. Confirming adds the address as a verified email
// (users.EmailSourceConfirmed) and makes it the contact email, in one
// transaction.
package contactemail

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

const (
	// LinkTTL is how long a confirm link works.
	LinkTTL = 30 * time.Minute
	// PerUser is how many links a user may ask for in an hour.
	PerUser = 5
	// PerAddress is how many links an address may get in a day, from
	// every user together, so no one can flood an inbox through GitStack.
	PerAddress = 5
	// maxAddress is the longest address taken (RFC 5321's path limit).
	maxAddress = 254
)

var (
	// ErrInvalidAddress is a typed address that is not one: malformed,
	// too long, or a noreply address that receives no mail.
	ErrInvalidAddress = errors.New("contactemail: not an address that receives mail")
	// ErrRateLimited is a link refused because too many were sent lately.
	ErrRateLimited = errors.New("contactemail: too many links sent")
	// ErrLinkInvalid is a token that confirms nothing for the user:
	// wrong, expired, spent, or another user's. The four are one answer.
	ErrLinkInvalid = errors.New("contactemail: link invalid or expired")
	// ErrAddressTaken is an address another user holds; it is never said
	// before the link is used, so the form tells no one whose it is.
	ErrAddressTaken = errors.New("contactemail: address belongs to another account")
	// ErrNotChoice is a chosen address that is not one of the user's
	// Choices.
	ErrNotChoice = errors.New("contactemail: not one of the user's addresses")
)

// Emails reads a user's verified emails. users.Store is one.
type Emails interface {
	Emails(ctx context.Context, ulid string) ([]users.Email, error)
}

// Store keeps contact emails and confirm links in the app database.
type Store struct {
	sqlDB  *sql.DB
	emails Emails
	now    func() time.Time
}

// New is a store over the app database sqlDB, reading verified emails
// from emails.
func New(sqlDB *sql.DB, emails Emails) *Store {
	return &Store{sqlDB: sqlDB, emails: emails, now: time.Now}
}

// SetClock replaces the store's clock, for tests that move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }

// Receives reports whether addr can be a contact email: not a noreply
// address, GitHub's or GitStack's, which receive no mail.
func Receives(addr string) bool { return addr != "" && !users.IsNoreply(addr) }

// Choices is the user's verified addresses that can receive mail, sorted.
func (s *Store) Choices(ctx context.Context, ulid string) ([]users.Email, error) {
	all, err := s.emails.Emails(ctx, ulid)
	if err != nil {
		return nil, fmt.Errorf("contactemail: read emails: %w", err)
	}
	out := make([]users.Email, 0, len(all))
	for _, e := range all {
		if Receives(e.Address) {
			out = append(out, e)
		}
	}
	return out, nil
}

// Chosen is the address the user chose, "" for none.
func (s *Store) Chosen(ctx context.Context, ulid string) (string, error) {
	addr, err := db.New(s.sqlDB).GetContactEmail(ctx, ulid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("contactemail: read choice: %w", err)
	}
	return addr, nil
}

// Pick is the contact email among choices: chosen while it is one of
// them, else the account email (GitHub's primary) when it is one, else the
// first. "" when there are none.
func Pick(u *users.User, choices []users.Email, chosen string) string {
	has := func(addr string) bool {
		return addr != "" && slices.ContainsFunc(choices, func(e users.Email) bool { return e.Address == addr })
	}
	switch {
	case has(chosen):
		return chosen
	case u != nil && has(users.NormalizeEmail(u.Email)):
		return users.NormalizeEmail(u.Email)
	case len(choices) > 0:
		return choices[0].Address
	}
	return ""
}

// Contact is u's contact email, "" when they have none.
func (s *Store) Contact(ctx context.Context, u *users.User) (string, error) {
	choices, err := s.Choices(ctx, u.ULID)
	if err != nil {
		return "", err
	}
	chosen, err := s.Chosen(ctx, u.ULID)
	if err != nil {
		return "", err
	}
	return Pick(u, choices, chosen), nil
}

// Choose makes addr, one of the user's Choices, their contact email
// (ErrNotChoice otherwise).
func (s *Store) Choose(ctx context.Context, ulid, addr string) error {
	addr = users.NormalizeEmail(addr)
	choices, err := s.Choices(ctx, ulid)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(choices, func(e users.Email) bool { return e.Address == addr }) {
		return ErrNotChoice
	}
	if err := db.New(s.sqlDB).SetContactEmail(ctx, db.SetContactEmailParams{
		UserULID: ulid, Email: addr, Now: s.now().UTC(),
	}); err != nil {
		return fmt.Errorf("contactemail: choose: %w", err)
	}
	return nil
}

// CleanAddress is a typed address, lowercased, or ErrInvalidAddress.
func CleanAddress(input string) (string, error) {
	addr := users.NormalizeEmail(input)
	if addr == "" || len(addr) > maxAddress {
		return "", ErrInvalidAddress
	}
	parsed, err := mail.ParseAddress(addr)
	if err != nil || parsed.Name != "" || parsed.Address != addr {
		return "", ErrInvalidAddress
	}
	_, domain, _ := strings.Cut(addr, "@")
	if !strings.Contains(domain, ".") || !Receives(addr) {
		return "", ErrInvalidAddress
	}
	return addr, nil
}

// Start makes a confirm link for the user to add addr (cleaned by
// CleanAddress) and returns the address and the token for the link. Earlier
// unused links of the user's for the address stop working. ErrRateLimited
// when the user asked for PerUser links in the last hour or the address got
// PerAddress in the last day. The caller sends the link.
func (s *Store) Start(ctx context.Context, ulid, input string) (addr, token string, err error) {
	addr, err = CleanAddress(input)
	if err != nil {
		return "", "", err
	}
	token, err = auth.NewToken()
	if err != nil {
		return "", "", fmt.Errorf("contactemail: token: %w", err)
	}
	now := s.now().UTC()
	err = db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		byUser, err := q.CountEmailConfirmationsByUser(ctx, db.CountEmailConfirmationsByUserParams{
			UserULID: ulid, Since: now.Add(-time.Hour),
		})
		if err != nil {
			return err
		}
		byAddr, err := q.CountEmailConfirmationsByEmail(ctx, db.CountEmailConfirmationsByEmailParams{
			Email: addr, Since: now.Add(-24 * time.Hour),
		})
		if err != nil {
			return err
		}
		if byUser >= PerUser || byAddr >= PerAddress {
			return ErrRateLimited
		}
		if err := q.SpendEmailConfirmations(ctx, db.SpendEmailConfirmationsParams{
			Now: now, UserULID: ulid, Email: addr,
		}); err != nil {
			return err
		}
		return q.InsertEmailConfirmation(ctx, db.InsertEmailConfirmationParams{
			TokenHash: auth.HashToken(token), UserULID: ulid, Email: addr,
			Now: now, ExpiresAt: now.Add(LinkTTL),
		})
	})
	if errors.Is(err, ErrRateLimited) {
		return "", "", err
	}
	if err != nil {
		return "", "", fmt.Errorf("contactemail: start: %w", err)
	}
	return addr, token, nil
}

// Pending is the address token would confirm for the user, spending
// nothing; ErrLinkInvalid when it confirms nothing.
func (s *Store) Pending(ctx context.Context, ulid, token string) (string, error) {
	if token == "" {
		return "", ErrLinkInvalid
	}
	addr, err := db.New(s.sqlDB).PeekEmailConfirmation(ctx, db.PeekEmailConfirmationParams{
		TokenHash: auth.HashToken(token), UserULID: ulid, Now: s.now().UTC(),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrLinkInvalid
	}
	if err != nil {
		return "", fmt.Errorf("contactemail: read link: %w", err)
	}
	return addr, nil
}

// Confirm spends token for the user: the address becomes one of their
// verified emails and their contact email, in one transaction. It returns
// the address. ErrLinkInvalid when the token confirms nothing for the
// user; ErrAddressTaken, and the token spent, when another user holds the
// address by then.
func (s *Store) Confirm(ctx context.Context, ulid, token string) (string, error) {
	if token == "" {
		return "", ErrLinkInvalid
	}
	now := s.now().UTC()
	var addr string
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		var err error
		addr, err = q.UseEmailConfirmation(ctx, db.UseEmailConfirmationParams{
			Now: now, TokenHash: auth.HashToken(token), UserULID: ulid,
		})
		if errors.Is(err, sql.ErrNoRows) {
			return ErrLinkInvalid
		}
		if err != nil {
			return err
		}
		taken, err := q.EmailHeldByOthers(ctx, db.EmailHeldByOthersParams{Email: addr, UserULID: ulid})
		if err != nil {
			return err
		}
		if taken {
			return ErrAddressTaken
		}
		if err := q.UpsertUserEmail(ctx, db.UpsertUserEmailParams{
			UserULID: ulid, Email: addr, Source: users.EmailSourceConfirmed,
			VerifiedAt: now.Format(time.RFC3339),
		}); err != nil {
			return err
		}
		return q.SetContactEmail(ctx, db.SetContactEmailParams{UserULID: ulid, Email: addr, Now: now})
	})
	switch {
	case errors.Is(err, ErrLinkInvalid):
		return "", err
	case errors.Is(err, ErrAddressTaken):
		// Spend the token anyway: the link has done what it can.
		if _, serr := db.New(s.sqlDB).UseEmailConfirmation(ctx, db.UseEmailConfirmationParams{
			Now: now, TokenHash: auth.HashToken(token), UserULID: ulid,
		}); serr != nil && !errors.Is(serr, sql.ErrNoRows) {
			return "", fmt.Errorf("contactemail: spend link: %w", serr)
		}
		return "", err
	case err != nil:
		return "", fmt.Errorf("contactemail: confirm: %w", err)
	}
	return addr, nil
}
