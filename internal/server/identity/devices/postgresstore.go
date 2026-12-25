package devices

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// debounceWindow is the per-device "do not rewrite the last_seen row again"
// window for Touch. The auth middleware calls Touch on every authenticated
// request; without debounce, every API call would issue a DB write.
const debounceWindow = 60 * time.Second

// PostgresStore is the database-backed Store (Postgres). Touch keeps a
// per-device 60s debounce in memory: the auth middleware calls it on every
// authenticated request, and a row UPDATE per request is pointless
// write amplification. The debounce window lives in memory only; on
// restart it resets, which costs at most one extra write per device.
type PostgresStore struct {
	q  *db.Queries // reads (read pool)
	qw *db.Queries // writes (write pool)

	mu            sync.Mutex
	lastTouchedAt map[string]time.Time
}

// NewPostgresStore binds one handle for both reads and writes.
func NewPostgresStore(sqlDB *sql.DB) *PostgresStore {
	return NewPostgresStoreRW(sqlDB, sqlDB)
}

// NewPostgresStoreRW splits reads onto readDB and writes onto writeDB.
func NewPostgresStoreRW(readDB, writeDB *sql.DB) *PostgresStore {
	return &PostgresStore{
		q:             db.New(readDB),
		qw:            db.New(writeDB),
		lastTouchedAt: map[string]time.Time{},
	}
}

func deviceFromRow(r db.Device) Device {
	return Device{
		ULID: r.ULID, UserULID: r.UserULID, Name: r.Name,
		TokenHash: r.TokenHash, CreatedAt: r.CreatedAt,
		LastSeenAt: r.LastSeenAt, LastSeenIP: r.LastSeenIP,
		LastClientVersion: r.LastClientVersion,
		Agent:             r.Agent,
	}
}

func (s *PostgresStore) ByULID(ctx context.Context, dULID string) (Device, bool) {
	row, err := s.q.GetDeviceByULID(ctx, dULID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("devices store: lookup by ulid", "err", err)
		}
		return Device{}, false
	}
	return deviceFromRow(row), true
}

func (s *PostgresStore) ByTokenHash(ctx context.Context, hash string) (Device, bool) {
	if hash == "" {
		return Device{}, false
	}
	row, err := s.q.GetDeviceByTokenHash(ctx, hash)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("devices store: lookup by token hash", "err", err)
		}
		return Device{}, false
	}
	return deviceFromRow(row), true
}

func (s *PostgresStore) ByUser(ctx context.Context, userULID string) []Device {
	rows, err := s.q.ListDevicesByUser(ctx, userULID)
	if err != nil {
		log.Error("devices store: list by user", "err", err)
		return []Device{}
	}
	out := make([]Device, 0, len(rows))
	for _, r := range rows {
		out = append(out, deviceFromRow(r))
	}
	return out
}

func (s *PostgresStore) Create(ctx context.Context, d Device) error {
	if !ulid.Valid(d.ULID) {
		return fmt.Errorf("invalid ULID %q", d.ULID)
	}
	err := s.qw.InsertDevice(ctx, db.InsertDeviceParams{
		ULID: d.ULID, UserULID: d.UserULID, Name: d.Name,
		TokenHash: d.TokenHash, CreatedAt: d.CreatedAt,
		LastSeenAt: d.LastSeenAt, LastSeenIP: d.LastSeenIP,
		Agent: d.Agent,
	})
	if db.IsUniqueViolation(err) {
		return fmt.Errorf("%w: ulid %s or token_hash", ErrAlreadyExists, d.ULID)
	}
	return err
}

// Touch records a device's last use, at most once per debounceWindow. The
// mutex guards only the lastTouchedAt map and is not held across the write,
// so one device's slow write does not stall other requests. Two touches
// racing at window expiry may both write, which is idempotent.
func (s *PostgresStore) Touch(ctx context.Context, dULID string, when time.Time, ip string) error {
	s.mu.Lock()
	prev, ok := s.lastTouchedAt[dULID]
	s.mu.Unlock()
	if ok && when.Sub(prev) < debounceWindow {
		return nil
	}
	rows, err := s.qw.TouchDevice(ctx, db.TouchDeviceParams{
		LastSeenAt: when.Format(time.RFC3339),
		LastSeenIP: ip,
		ULID:       dULID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	// Only arm the debounce window after a successful write; otherwise
	// a transient failure would block retries for 60s.
	s.mu.Lock()
	if cur, ok := s.lastTouchedAt[dULID]; !ok || when.After(cur) {
		s.lastTouchedAt[dULID] = when
	}
	s.mu.Unlock()
	return nil
}

func (s *PostgresStore) SetClientVersion(ctx context.Context, dULID, version string) error {
	rows, err := s.qw.SetDeviceClientVersion(ctx, db.SetDeviceClientVersionParams{
		LastClientVersion: version,
		ULID:              dULID,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *PostgresStore) LatestClientVersion(ctx context.Context, userULID string) string {
	v, err := s.q.GetUserClientVersion(ctx, userULID)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.Error("devices store: latest client version", "err", err)
		}
		return ""
	}
	return v
}

func (s *PostgresStore) Delete(ctx context.Context, dULID string) error {
	rows, err := s.qw.DeleteDevice(ctx, dULID)
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	s.mu.Lock()
	delete(s.lastTouchedAt, dULID)
	s.mu.Unlock()
	return nil
}
