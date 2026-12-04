// Package recoverycodes holds account recovery codes
// (docs/design/2026-11-01-sign-in.md, "Stack 17 as built"): a set of ten
// one-time codes a person saves for the day they lose every sign-in
// method. A code opens the same restricted recovery session a recovery
// link does, so the person can add a new method. A code is not a sign-in
// method: it is never an identity, and the last-method guard does not
// count it.
//
// The store keeps only each code's hash. A new set is generated and held in
// memory (Hold) until the person confirms they saved it; only then does
// Replace store it, deleting the old set in the same transaction, so a set
// nobody saw never counts. A code is spent at most once, by the statement
// that checks it, so two uses at once cannot both win.
//
// Held sets live in a ttlstore: in this process's memory (NewStore), or
// shared by every server (NewSharedStore), so the confirm can reach
// another server than the page that showed the set.
package recoverycodes

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/ttlstore"
)

// SetSize is how many codes a set holds.
const SetSize = 10

// codeBytes is each code's randomness: 80 bits from crypto/rand, which
// base32 writes as 16 characters, shown as four groups of four.
const codeBytes = 10

// codeLen is a code's length in its canonical form, without dashes.
const codeLen = codeBytes * 8 / 5

// maxInputLen bounds what Normalize reads: a code with spaces or dashes
// between every character is still under it.
const maxInputLen = 64

// alphabet is Crockford's base32: digits and capitals without I, L, O and
// U, so no two characters look alike. Normalize reads I and L as 1 and O
// as 0, as Crockford's decoding does.
const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

var encoding = base32.NewEncoding(alphabet).WithPadding(base32.NoPadding)

// HoldTTL is how long Hold keeps a new set for the page that shows it,
// waiting for the person to confirm they saved it.
const HoldTTL = 30 * time.Minute

// maxHeld bounds the sets held at once. At the cap the oldest is dropped:
// its page then offers a new set from Settings.
const maxHeld = 10000

// ErrInvalid is a code that matches no unused code of the user's: wrong,
// malformed or spent. The three are one answer.
var ErrInvalid = errors.New("recoverycodes: code invalid")

// Status is a user's set.
type Status struct {
	// Total is how many codes the set has, 0 for no set; Left how many
	// are unused.
	Total int
	Left  int
	// CreatedAt is when the set was made, zero for no set.
	CreatedAt time.Time
}

// HasSet reports whether the user has made a set.
func (s Status) HasSet() bool { return s.Total > 0 }

// Held is a new set waiting for its owner to confirm they saved it.
type Held struct {
	// UserULID is whose set it is; Codes are the codes, formatted.
	UserULID string
	Codes    []string
	// Signup is a passkey signup's first set, as opposed to one made from
	// Settings.
	Signup bool
}

// Store makes, spends and counts codes in the app database, and holds a
// new set's codes in memory for the page that shows them.
type Store struct {
	sqlDB *sql.DB
	now   func() time.Time
	held  ttlstore.Store[Held]
}

// NewStore is a store over the app database sqlDB, holding new sets in
// memory.
func NewStore(sqlDB *sql.DB) *Store {
	s := &Store{sqlDB: sqlDB, now: time.Now}
	// The held sets read the store's clock, so SetClock moves both.
	s.held = ttlstore.NewMemory(s.clock, heldOptions)
	return s
}

// SharedStoreName names the shared store of held sets.
const SharedStoreName = "recovery_codes_held"

// NewSharedStore is NewStore with the held sets shared by every server on
// pg. A held set is its codes in plain text for up to HoldTTL, in the
// database as it was in memory; only Replace's hashes outlive it.
func NewSharedStore(sqlDB *sql.DB, pg *ttlstore.Postgres) *Store {
	s := &Store{sqlDB: sqlDB, now: time.Now}
	s.held = ttlstore.NewShared(pg, SharedStoreName, s.clock, heldOptions)
	return s
}

// heldOptions cap the held sets: at maxHeld the oldest is dropped.
var heldOptions = ttlstore.Options[Held]{MaxKeys: maxHeld, EvictOldest: true}

// clock is the store's clock, read through s.now so SetClock moves it.
func (s *Store) clock() time.Time { return s.now() }

// Generate returns SetSize new codes, formatted for display.
func Generate() ([]string, error) {
	codes := make([]string, 0, SetSize)
	for range SetSize {
		var b [codeBytes]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, fmt.Errorf("recoverycodes: random: %w", err)
		}
		codes = append(codes, Format(encoding.EncodeToString(b[:])))
	}
	return codes, nil
}

// Format writes a canonical code as four groups of four, joined by dashes.
func Format(code string) string {
	var b strings.Builder
	for i, r := range code {
		if i > 0 && i%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Normalize reads a code as a person types it: any case, with spaces and
// dashes anywhere, and I, L or O for the 1 and 0 they look like. It
// returns the canonical form, or ok false when the input cannot be a code.
func Normalize(input string) (string, bool) {
	if len(input) > maxInputLen {
		return "", false
	}
	var b strings.Builder
	for _, r := range strings.ToUpper(input) {
		switch r {
		case ' ', '-', '\t':
			continue
		case 'I', 'L':
			r = '1'
		case 'O':
			r = '0'
		}
		if !strings.ContainsRune(alphabet, r) {
			return "", false
		}
		b.WriteRune(r)
	}
	if b.Len() != codeLen {
		return "", false
	}
	return b.String(), true
}

// hash is the stored form of a canonical code. The codes are 80 random
// bits from crypto/rand, so a plain SHA-256 is enough: a slow, salted hash
// guards secrets people choose, which a guesser can enumerate, and there
// is nothing to enumerate in 2^80 random codes.
func hash(code string) string { return auth.HashToken(code) }

// Replace stores codes (a set from Generate) as userULID's set. The old
// set, used codes included, is deleted in the same transaction, so its
// codes stop working the moment the new ones exist.
func (s *Store) Replace(ctx context.Context, userULID string, codes []string) error {
	hashes := make([]string, 0, len(codes))
	for _, c := range codes {
		canon, ok := Normalize(c)
		if !ok {
			return fmt.Errorf("recoverycodes: store: %q is not a code", c)
		}
		hashes = append(hashes, hash(canon))
	}
	created := s.now().UTC().Format(time.RFC3339)
	err := db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		if _, err := q.DeleteRecoveryCodesByUser(ctx, userULID); err != nil {
			return err
		}
		for _, h := range hashes {
			if err := q.InsertRecoveryCode(ctx, db.InsertRecoveryCodeParams{
				UserULID: userULID, CodeHash: h, CreatedAt: created,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("recoverycodes: store: %w", err)
	}
	return nil
}

// Use spends the code input names, if it is an unused code of userULID's,
// and returns how many unused codes are left, -1 when the count could not
// be read after the spend. ErrInvalid otherwise.
func (s *Store) Use(ctx context.Context, userULID, input string) (int, error) {
	code, ok := Normalize(input)
	if !ok {
		return 0, ErrInvalid
	}
	n, err := db.New(s.sqlDB).ConsumeRecoveryCode(ctx, db.ConsumeRecoveryCodeParams{
		UsedAt: s.now().UTC().Format(time.RFC3339), UserULID: userULID, CodeHash: hash(code),
	})
	if err != nil {
		return 0, fmt.Errorf("recoverycodes: use: %w", err)
	}
	if n == 0 {
		return 0, ErrInvalid
	}
	st, err := s.Status(ctx, userULID)
	if err != nil {
		// The code is spent; only the count is unknown.
		log.ErrorContext(ctx, "recovery codes: count after a use", "err", err)
		return -1, nil
	}
	return st.Left, nil
}

// Valid reports whether input is an unused code of userULID's, spending
// nothing: a disabled account's page says it is disabled only to someone
// who holds one of its codes.
func (s *Store) Valid(ctx context.Context, userULID, input string) (bool, error) {
	code, ok := Normalize(input)
	if !ok {
		return false, nil
	}
	n, err := db.New(s.sqlDB).CountUnusedRecoveryCode(ctx, db.CountUnusedRecoveryCodeParams{UserULID: userULID, CodeHash: hash(code)})
	if err != nil {
		return false, fmt.Errorf("recoverycodes: check: %w", err)
	}
	return n > 0, nil
}

// Status reads userULID's set.
func (s *Store) Status(ctx context.Context, userULID string) (Status, error) {
	row, err := db.New(s.sqlDB).RecoveryCodeStatus(ctx, userULID)
	if err != nil {
		return Status{}, fmt.Errorf("recoverycodes: status: %w", err)
	}
	st := Status{Total: int(row.Total), Left: int(row.Unused)}
	if row.CreatedAt != "" {
		if t, err := time.Parse(time.RFC3339, row.CreatedAt); err == nil {
			st.CreatedAt = t
		}
	}
	return st, nil
}

// Hold keeps a new set under key (the browser's session) for HoldTTL, for
// the page that shows it until its owner confirms they saved it.
func (s *Store) Hold(ctx context.Context, key string, h Held) error {
	if err := s.held.Put(ctx, key, h, s.now().Add(HoldTTL)); err != nil {
		return fmt.Errorf("recoverycodes: hold: %w", err)
	}
	return nil
}

// Held returns the set held under key, leaving it held. An error means
// the store cannot say, never that nothing is held.
func (s *Store) Held(ctx context.Context, key string) (Held, bool, error) {
	return s.held.Get(ctx, key)
}

// Take returns the set held under key and forgets it, so only one caller
// ever gets it.
func (s *Store) Take(ctx context.Context, key string) (Held, bool, error) {
	return s.held.Take(ctx, key)
}

// SetClock replaces the store's clock, for tests that move time.
func (s *Store) SetClock(now func() time.Time) { s.now = now }
