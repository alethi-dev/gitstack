// Package devices owns the per-device token model and storage abstraction.
//
// A Device is a (user, hashed-token, name) triple that authenticates a single
// CLI install or remembered browser session. The plaintext token is never
// stored; only auth.HashToken(plaintext) lands in TokenHash.
package devices

import "errors"

// Device is the canonical per-device authentication record. ULID is the
// primary key; TokenHash is the sha256-prefixed hash of the plaintext token
// that the holder presents.
type Device struct {
	ULID       string
	UserULID   string
	Name       string
	TokenHash  string
	CreatedAt  string
	LastSeenAt string
	LastSeenIP string
	// LastClientVersion is the gs version (X-GS-Client-Version) this
	// device last reported; "" until it makes an API call.
	LastClientVersion string
	// Agent marks an agent's token (gs login --agent): the pushes and ops
	// made with it count as an agent's. Set at Create, never changed.
	Agent bool
}

// ErrNotFound is returned by Store mutations referencing an absent device.
var ErrNotFound = errors.New("device not found")

// ErrAlreadyExists is returned by Create when the ULID or TokenHash collides.
var ErrAlreadyExists = errors.New("device already exists")
