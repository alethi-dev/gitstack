package methods

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/passkeys"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Passkey is passkey sign-in's method name.
const Passkey = users.MethodPasskey

// The re-authentication page's refusal codes a passkey can answer.
const (
	// CodePasskeyFailed: the ceremony did not verify, was cancelled
	// server-side, or expired.
	CodePasskeyFailed = "passkey_failed"
	// CodePasskeyLocked: the passkey's signature counter went backwards
	// (passkeys.ErrCloneWarning), so it is locked and only removing it
	// helps.
	CodePasskeyLocked = "passkey_locked"
)

// Refused is a re-authentication a method turned down before it proved
// anything: the page shows Code (its ?err=) and the person tries again or
// picks another method.
type Refused struct {
	Code string
	Err  error
}

func (e Refused) Error() string {
	return fmt.Sprintf("re-authentication refused (%s): %v", e.Code, e.Err)
}

func (e Refused) Unwrap() error { return e.Err }

// PasskeyMethod is passkey sign-in, on a server whose public URL is a
// domain (passkeys.Check). Its re-authentication is a WebAuthn ceremony on
// the page: POST /auth/passkey/reauth/begin hands the browser the options
// and sets the ceremony cookie, and the browser's answer comes back in the
// re-authentication form's credential field, which BeginReauth finishes at
// once.
type PasskeyMethod struct {
	Users users.Store
	// RP is the server's relying party; nil when passkeys are unusable
	// here.
	RP *passkeys.RelyingParty
	// CeremonyKey reads the browser's ceremony key (its cookie) and
	// expires it: a key finishes one ceremony.
	CeremonyKey func(w http.ResponseWriter, r *http.Request) string
}

// Name is Passkey.
func (PasskeyMethod) Name() string { return Passkey }

// Label is "Passkey".
func (PasskeyMethod) Label() string { return "Passkey" }

// Usable reports whether this server has a relying party.
func (p PasskeyMethod) Usable() bool { return p.RP != nil && p.Users != nil }

// Has reports whether u has a passkey that works here.
func (p PasskeyMethod) Has(ctx context.Context, u *users.User) (bool, error) {
	ids, err := p.Users.Identities(ctx, u.ULID)
	if err != nil {
		return false, fmt.Errorf("passkey method: identities: %w", err)
	}
	for _, id := range ids {
		if p.Works(id) {
			return true, nil
		}
	}
	return false, nil
}

// Works reports whether id is a passkey that signs in here: made for this
// server's RP ID, readable, and not locked by a clone warning.
func (p PasskeyMethod) Works(id users.Identity) bool {
	if id.Method != Passkey || p.RP == nil || !p.RP.Usable(id.Provider) {
		return false
	}
	c, err := passkeys.Decode(id.Credential)
	return err == nil && !passkeys.Locked(c)
}

// IsLocked reports whether id is a passkey a clone warning locked.
func IsLocked(id users.Identity) bool {
	if id.Method != Passkey {
		return false
	}
	c, err := passkeys.Decode(id.Credential)
	return err == nil && passkeys.Locked(c)
}

// Account is u as the ceremonies see them, with u's passkeys for this
// relying party: every one when all is set (a registration's exclusions,
// a sign-in's lookup), the working ones otherwise (a re-authentication's
// allowed credentials). An unreadable credential is left out.
func (p PasskeyMethod) Account(ctx context.Context, u *users.User, all bool) (passkeys.Account, error) {
	id, err := passkeys.UserID(u.ULID)
	if err != nil {
		return passkeys.Account{}, err
	}
	ids, err := p.Users.Identities(ctx, u.ULID)
	if err != nil {
		return passkeys.Account{}, fmt.Errorf("passkey method: identities: %w", err)
	}
	return p.accountFrom(id, u, ids, all), nil
}

// AccountFrom is Account over ids, u's identities as the caller read them.
func (p PasskeyMethod) AccountFrom(u *users.User, ids []users.Identity, all bool) (passkeys.Account, error) {
	id, err := passkeys.UserID(u.ULID)
	if err != nil {
		return passkeys.Account{}, err
	}
	return p.accountFrom(id, u, ids, all), nil
}

func (p PasskeyMethod) accountFrom(id []byte, u *users.User, ids []users.Identity, all bool) passkeys.Account {
	acct := passkeys.Account{ID: id, Name: u.Handle, DisplayName: u.DisplayName}
	for _, ident := range ids {
		if ident.Method != Passkey || !p.RP.Usable(ident.Provider) {
			continue
		}
		c, err := passkeys.Decode(ident.Credential)
		if err != nil || (!all && passkeys.Locked(c)) {
			continue
		}
		acct.Credentials = append(acct.Credentials, c)
	}
	return acct
}

// RecordUse stores what a sign-in with cred changed (its signature
// counter) and when it was used. A failed write is returned for the caller
// to log: the sign-in itself stands.
func (p PasskeyMethod) RecordUse(ctx context.Context, userULID string, cred webauthn.Credential) error {
	enc, err := passkeys.Encode(cred)
	if err != nil {
		return err
	}
	subject := passkeys.Subject(cred.ID)
	if err := p.Users.SetIdentityCredential(ctx, userULID, Passkey, p.RP.ID(), subject, enc); err != nil {
		return fmt.Errorf("record passkey use: %w", err)
	}
	if err := p.Users.TouchIdentity(ctx, Passkey, p.RP.ID(), subject); err != nil {
		return fmt.Errorf("record passkey use: %w", err)
	}
	return nil
}

// Lock stores cred, which a clone warning marked (passkeys.Locked), so the
// passkey stops counting as a working method and Settings shows it locked.
func (p PasskeyMethod) Lock(ctx context.Context, userULID string, cred webauthn.Credential) error {
	enc, err := passkeys.Encode(cred)
	if err != nil {
		return err
	}
	if err := p.Users.SetIdentityCredential(ctx, userULID, Passkey, p.RP.ID(), passkeys.Subject(cred.ID), enc); err != nil {
		return fmt.Errorf("lock passkey: %w", err)
	}
	return nil
}

// BeginReauth finishes the ceremony the page ran: the browser's answer is
// the form's credential field, its key the ceremony cookie. A ceremony
// begun for another account (the browser signed in as someone else since)
// proves no account; one that fails is Refused.
func (p PasskeyMethod) BeginReauth(w http.ResponseWriter, r *http.Request, in Reauth) (Step, error) {
	key := p.CeremonyKey(w, r)
	acct, err := p.Account(r.Context(), in.User, false)
	if err != nil {
		return Step{}, err
	}
	cred, err := p.RP.FinishReauth(r.Context(), key, acct, strings.NewReader(r.PostFormValue("credential")))
	switch {
	case errors.Is(err, passkeys.ErrWrongUser):
		return Step{Proof: &Proof{Method: Passkey}}, nil
	case errors.Is(err, passkeys.ErrCloneWarning):
		if lerr := p.Lock(r.Context(), in.User.ULID, *cred); lerr != nil {
			return Step{}, lerr
		}
		return Step{}, Refused{Code: CodePasskeyLocked, Err: err}
	case errors.Is(err, passkeys.ErrCeremonyUnknown), errors.Is(err, passkeys.ErrVerify), errors.Is(err, passkeys.ErrUnknownCredential):
		return Step{}, Refused{Code: CodePasskeyFailed, Err: err}
	case err != nil:
		return Step{}, err
	}
	if err := p.RecordUse(r.Context(), in.User.ULID, *cred); err != nil {
		log.ErrorContext(r.Context(), "passkey re-authentication", "handle", in.User.Handle, "err", err)
	}
	return Step{Proof: &Proof{Method: Passkey, UserULID: in.User.ULID}}, nil
}
