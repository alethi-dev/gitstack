package devices

import (
	"context"
	"time"
)

// Store is the read+write surface for devices. All concrete impls must pass
// the shared contract test in store_contract_test.go.
//
// Touch is debounced internally: impls coalesce writes within a per-device
// window (60s, in memory) so the auth middleware can call it on every
// authenticated request without thrashing the backing store.
type Store interface {
	ByULID(ctx context.Context, ulid string) (Device, bool)
	ByTokenHash(ctx context.Context, hash string) (Device, bool)
	ByUser(ctx context.Context, userULID string) []Device
	Create(ctx context.Context, d Device) error
	Touch(ctx context.Context, ulid string, when time.Time, ip string) error
	// SetClientVersion records the gs version the device reported. Callers
	// write only on change (they compare against the row they just read),
	// so it is not debounced.
	SetClientVersion(ctx context.Context, ulid, version string) error
	// LatestClientVersion is the gs version of the user's most recently
	// seen device that reported one, "" when none has.
	LatestClientVersion(ctx context.Context, userULID string) string
	Delete(ctx context.Context, ulid string) error
}
