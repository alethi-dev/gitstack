package signup

import (
	"context"
	"errors"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// HandleState is what the handle picker says about a handle.
type HandleState string

const (
	// HandleFree is a valid handle nobody holds.
	HandleFree HandleState = "free"
	// HandleTaken belongs to another user or an org.
	HandleTaken HandleState = "taken"
	// HandleReserved is one of the site's own URL segments (/admin,
	// /signup, ...): the account's home page would sit behind the site's
	// page, and repo creation would refuse the namespace. Or a name the
	// server keeps for an account of its own (registry.ValidateNewHandle:
	// the demo).
	HandleReserved HandleState = "reserved"
	// HandleInvalid breaks the handle rules (users.ValidHandle).
	HandleInvalid HandleState = "invalid"
)

// ErrHandleTaken, ErrHandleReserved and ErrHandleInvalid refuse a picked
// handle; the picker asks for another.
var (
	ErrHandleTaken    = errors.New("handle taken")
	ErrHandleReserved = errors.New("handle reserved")
	ErrHandleInvalid  = errors.New("handle invalid")
)

// HandleLookup reports whether a handle belongs to a user or an org.
type HandleLookup func(ctx context.Context, handle string) (bool, error)

// NormalizeHandle is how a typed handle is read: trimmed and lowercased.
func NormalizeHandle(h string) string {
	return strings.ToLower(strings.TrimSpace(h))
}

// ValidateHandle checks a normalized handle's syntax and the reserved
// names, without asking who holds it: HandleFree, HandleInvalid or
// HandleReserved.
func ValidateHandle(h string) HandleState {
	switch err := registry.ValidateNewHandle(h); {
	case errors.Is(err, registry.ErrReservedNamespace):
		return HandleReserved
	case err != nil || !users.ValidHandle(h):
		return HandleInvalid
	}
	return HandleFree
}

// CheckHandle reports the state of a normalized handle: ValidateHandle, then
// whether someone holds it. The answer is advice for the picker; the account
// insert claims the handle in its own transaction and refuses a taken one.
func CheckHandle(ctx context.Context, h string, taken HandleLookup) (HandleState, error) {
	if st := ValidateHandle(h); st != HandleFree {
		return st, nil
	}
	held, err := taken(ctx, h)
	if err != nil {
		return "", err
	}
	if held {
		return HandleTaken, nil
	}
	return HandleFree, nil
}

// SuggestHandle turns a provider's username (a GitHub login) into a
// candidate handle: lowercased, every run of characters a handle cannot hold
// made one hyphen, hyphens trimmed from the ends, cut to 39 characters. ""
// when nothing usable is left. The caller still checks the result.
func SuggestHandle(name string) string {
	var b strings.Builder
	hyphen := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if hyphen && b.Len() > 0 {
				b.WriteByte('-')
			}
			hyphen = false
			b.WriteRune(r)
			continue
		}
		hyphen = true
	}
	h := b.String()
	if len(h) > 39 {
		h = strings.TrimRight(h[:39], "-")
	}
	if !users.ValidHandle(h) {
		return ""
	}
	return h
}

// SuggestHandleFromEmail is SuggestHandle on an email address's local part
// less any +tag: the candidate for a provider that sends no username
// (Google). "" when email has no @.
func SuggestHandleFromEmail(email string) string {
	local, _, ok := strings.Cut(email, "@")
	if !ok {
		return ""
	}
	local, _, _ = strings.Cut(local, "+")
	return SuggestHandle(local)
}
