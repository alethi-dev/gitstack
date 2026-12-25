// Package settings holds the server settings an admin changes in the app,
// in Postgres beside the env variables that set them
// (docs/design/2026-11-11-setup-wizard.md). An env variable, when set,
// decides over its stored value, so the hosted service, which sets them
// all, keeps running on env. Secrets are stored sealed under
// GITSTACK_SECRET_KEY.
package settings

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/sealed"
)

// Name is a setting's name, its key in server_settings.
type Name string

// The settings. Each has a Def in defs.
const (
	// SignupMode is who can sign up without an invite: closed (invited
	// only) or open (anyone). allowlist stays env-only.
	SignupMode Name = "signup_mode"

	// The GitHub App the setup wizard made from a manifest. Its OAuth
	// client is also GitHub sign-in's.
	GitHubAppID            Name = "gh_app_id"
	GitHubAppSlug          Name = "gh_app_slug"
	GitHubAppClientID      Name = "gh_app_client_id"
	GitHubAppClientSecret  Name = "gh_app_client_secret"
	GitHubAppPrivateKey    Name = "gh_app_private_key"
	GitHubAppWebhookSecret Name = "gh_app_webhook_secret"
	// What the admin saw before storing the App: its name, its page and
	// its owner, shown on the admin page. No env variable sets them.
	GitHubAppName     Name = "gh_app_name"
	GitHubAppURL      Name = "gh_app_url"
	GitHubAppOwner    Name = "gh_app_owner"
	GitHubAppOwnerURL Name = "gh_app_owner_url"

	// UsagePing is the usage ping opt-in: "on" or "off".
	UsagePing Name = "usage_ping"

	// PrivateTrial is the hosted trial of private repos
	// (billing/trial.go): "on" holds free namespaces' private repos to it,
	// anything else (the default) leaves them writable. Only the admin
	// page sets it, so it changes without a deploy.
	PrivateTrial Name = "private_trial"

	// Homepage is which homepage the hosted service serves:
	// HomepageFactory, or anything else (the default) for the original.
	// Only the admin page sets it, so it changes without a deploy.
	Homepage Name = "homepage"

	// InstanceID is the random id the usage ping names the server by,
	// made once at first boot.
	InstanceID Name = "instance_id"
)

// The homepages Homepage picks from.
const (
	HomepageOriginal = "original"
	HomepageFactory  = "factory"
)

// Def is what the server knows about a setting.
type Def struct {
	Name Name
	// Env is the variable that decides over the stored value; "" for a
	// setting only the app sets.
	Env string
	// Secret settings are stored sealed and never shown.
	Secret bool
}

var defs = map[Name]Def{
	SignupMode:             {Name: SignupMode, Env: "GITSTACK_SIGNUP_MODE"},
	GitHubAppID:            {Name: GitHubAppID, Env: "GITSTACK_GH_APP_ID"},
	GitHubAppSlug:          {Name: GitHubAppSlug, Env: "GITSTACK_GH_APP_SLUG"},
	GitHubAppClientID:      {Name: GitHubAppClientID, Env: "GITSTACK_GH_APP_CLIENT_ID"},
	GitHubAppClientSecret:  {Name: GitHubAppClientSecret, Env: "GITSTACK_GH_APP_CLIENT_SECRET", Secret: true},
	GitHubAppPrivateKey:    {Name: GitHubAppPrivateKey, Env: "GITSTACK_GH_APP_PRIVATE_KEY", Secret: true},
	GitHubAppWebhookSecret: {Name: GitHubAppWebhookSecret, Env: "GITSTACK_GH_APP_WEBHOOK_SECRET", Secret: true},
	GitHubAppName:          {Name: GitHubAppName},
	GitHubAppURL:           {Name: GitHubAppURL},
	GitHubAppOwner:         {Name: GitHubAppOwner},
	GitHubAppOwnerURL:      {Name: GitHubAppOwnerURL},
	UsagePing:              {Name: UsagePing, Env: "GITSTACK_USAGE_PING"},
	PrivateTrial:           {Name: PrivateTrial},
	Homepage:               {Name: Homepage},
	InstanceID:             {Name: InstanceID},
}

// Names lists every setting the server knows, sorted.
func Names() []Name {
	out := slices.Collect(maps.Keys(defs))
	slices.Sort(out)
	return out
}

// Lookup is the Def of name; ok is false for a name the server does not
// know.
func Lookup(name Name) (Def, bool) {
	d, ok := defs[name]
	return d, ok
}

// Source is where a setting's value came from.
type Source int

const (
	// Unset: neither env nor a stored row.
	Unset Source = iota
	// Env: the setting's variable, which a stored row cannot change.
	Env
	// Stored: a row in server_settings.
	Stored
)

// ErrSetByEnv refuses a write to a setting its env variable decides.
var ErrSetByEnv = errors.New("settings: set by its env variable")

// ErrUnknown refuses a name the server does not know.
var ErrUnknown = errors.New("settings: unknown setting")

// Store is the settings, read once by Load and kept in memory: one server
// owns its database's settings, and every write goes through Set. Safe for
// concurrent use.
type Store struct {
	db  *sql.DB
	key [32]byte
	// env reads a variable; os.LookupEnv outside tests. Set but empty
	// counts as unset, as it does for the server's other settings.
	env func(string) (string, bool)

	mu     sync.RWMutex
	stored map[Name]string // opened values
	subs   []func([]Name)
}

// Options are Open's knobs for tests.
type Options struct {
	// Env replaces os.LookupEnv.
	Env func(string) (string, bool)
}

// New is a store over sqlDB that holds nothing until Load: the server
// builds it while it wires itself, before the database is ready, and loads
// it behind the ready gate. Until then Get answers from env alone.
func New(sqlDB *sql.DB, secretKey string, opts Options) (*Store, error) {
	if secretKey == "" {
		return nil, errors.New("settings: GITSTACK_SECRET_KEY is empty")
	}
	s := &Store{db: sqlDB, key: sealKey(secretKey), env: opts.Env, stored: map[Name]string{}}
	if s.env == nil {
		s.env = os.LookupEnv
	}
	return s, nil
}

// Open is New and Load.
func Open(ctx context.Context, sqlDB *sql.DB, secretKey string, opts Options) (*Store, error) {
	s, err := New(sqlDB, secretKey, opts)
	if err != nil {
		return nil, err
	}
	if err := s.Load(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// Load reads every stored setting and opens the sealed ones, then tells
// the OnChange subscribers which settings it read. A sealed row that does
// not open is an *OpenError naming it, and nothing is loaded: the server
// was started with another GITSTACK_SECRET_KEY than the one it sealed
// with, and must not run without what the row held.
func (s *Store) Load(ctx context.Context) error {
	rows, err := db.New(s.db).ListServerSettings(ctx)
	if err != nil {
		return fmt.Errorf("settings: read: %w", err)
	}
	stored := make(map[Name]string, len(rows))
	var bad []string
	for _, r := range rows {
		v := r.Value
		if r.Sealed {
			if v, err = s.open(Name(r.Name), r.Value); err != nil {
				bad = append(bad, r.Name)
				continue
			}
		}
		stored[Name(r.Name)] = v
	}
	if len(bad) > 0 {
		return &OpenError{Names: bad}
	}
	names := make([]Name, 0, len(stored))
	for n := range stored {
		names = append(names, n)
	}
	s.mu.Lock()
	s.stored = stored
	subs := append([]func([]Name){}, s.subs...)
	s.mu.Unlock()
	if len(names) > 0 {
		for _, f := range subs {
			f(names)
		}
	}
	return nil
}

// OpenError is Open's refusal: stored settings sealed under another key.
type OpenError struct{ Names []string }

func (e *OpenError) Error() string {
	return fmt.Sprintf("stored server settings do not open with this GITSTACK_SECRET_KEY (%s): start the server with the key from the same backup as its database, or, if that key is lost, remove the stored GitHub App with `gitstack-server settings forget-github`",
		strings.Join(e.Names, ", "))
}

// Get is name's value and where it came from: its env variable when that
// is set, else its stored value.
func (s *Store) Get(name Name) (string, Source) {
	d := defs[name]
	if d.Env != "" {
		if v, ok := s.env(d.Env); ok && strings.TrimSpace(v) != "" {
			return v, Env
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if v, ok := s.stored[name]; ok {
		return v, Stored
	}
	return "", Unset
}

// Current is Get as the database holds it now, not as this server loaded
// it: a setting another server changed since this one started. Its env
// variable, when set, still decides. It reads one row, so a job that runs
// on whichever server holds its lease reads it each pass.
func (s *Store) Current(ctx context.Context, name Name) (string, Source, error) {
	d, ok := defs[name]
	if !ok {
		return "", Unset, fmt.Errorf("%w: %q", ErrUnknown, name)
	}
	if d.Env != "" {
		if v, ok := s.env(d.Env); ok && strings.TrimSpace(v) != "" {
			return v, Env, nil
		}
	}
	row, err := db.New(s.db).GetServerSetting(ctx, string(name))
	if errors.Is(err, sql.ErrNoRows) {
		return "", Unset, nil
	}
	if err != nil {
		return "", Unset, fmt.Errorf("settings: read %s: %w", name, err)
	}
	v := row.Value
	if row.Sealed {
		if v, err = s.open(name, row.Value); err != nil {
			return "", Unset, &OpenError{Names: []string{row.Name}}
		}
	}
	return v, Stored, nil
}

// SignupMode is who can sign up without an invite, as the server enforces
// it: GITSTACK_SIGNUP_MODE when set, else the mode Admin > Server stored,
// else closed (Unset).
func (s *Store) SignupMode() (string, Source) {
	if v, src := s.Get(SignupMode); v != "" {
		return v, src
	}
	return "closed", Unset
}

// PasskeySignupWarning is auth's PasskeySignupWarning for the signup mode
// the server enforces (SignupMode).
func (s *Store) PasskeySignupWarning(auth config.AuthConfig) string {
	mode, src := s.SignupMode()
	return auth.PasskeySignupWarning(mode, src == Stored)
}

// Value is Get without the source.
func (s *Store) Value(name Name) string {
	v, _ := s.Get(name)
	return v
}

// Set stores values in one transaction, as by the admin with ULID by, and
// tells the OnChange subscribers which settings changed. A value of ""
// deletes the setting's row. A setting its env variable decides refuses
// the whole write with ErrSetByEnv.
func (s *Store) Set(ctx context.Context, values map[Name]string, by string) error {
	for n := range values {
		d, ok := defs[n]
		if !ok {
			return fmt.Errorf("%w: %q", ErrUnknown, n)
		}
		if _, src := s.Get(n); src == Env {
			return fmt.Errorf("%w: %s", ErrSetByEnv, d.Env)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	sealed := make(map[Name]string, len(values))
	for n, v := range values {
		if v == "" || !defs[n].Secret {
			sealed[n] = v
			continue
		}
		c, err := s.seal(n, v)
		if err != nil {
			return err
		}
		sealed[n] = c
	}
	err := db.Tx(ctx, s.db, func(q *db.Queries) error {
		for n, v := range sealed {
			if v == "" {
				if err := q.DeleteServerSetting(ctx, string(n)); err != nil {
					return err
				}
				continue
			}
			if err := q.UpsertServerSetting(ctx, db.UpsertServerSettingParams{
				Name: string(n), Value: v, Sealed: defs[n].Secret, UpdatedAt: now, UpdatedBy: by,
			}); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("settings: write: %w", err)
	}
	changed := make([]Name, 0, len(values))
	s.mu.Lock()
	for n, v := range values {
		if v == "" {
			delete(s.stored, n)
		} else {
			s.stored[n] = v
		}
		changed = append(changed, n)
	}
	subs := append([]func([]Name){}, s.subs...)
	s.mu.Unlock()
	for _, f := range subs {
		f(changed)
	}
	return nil
}

// Ensure stores value for name unless it has a row, and returns the value
// the store then holds: for a value the server makes once (InstanceID).
func (s *Store) Ensure(ctx context.Context, name Name, value string) (string, error) {
	if v, src := s.Get(name); src != Unset {
		return v, nil
	}
	if defs[name].Secret {
		return "", fmt.Errorf("settings: Ensure on secret %s", name)
	}
	q := db.New(s.db)
	if err := q.InsertServerSettingIfAbsent(ctx, db.InsertServerSettingIfAbsentParams{
		Name: string(name), Value: value, UpdatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		return "", fmt.Errorf("settings: write %s: %w", name, err)
	}
	row, err := q.GetServerSetting(ctx, string(name))
	if err != nil {
		return "", fmt.Errorf("settings: read %s: %w", name, err)
	}
	s.mu.Lock()
	s.stored[name] = row.Value
	s.mu.Unlock()
	return row.Value, nil
}

// OnChange calls f after Load with the names it read, and after each Set
// with the names it wrote.
func (s *Store) OnChange(f func([]Name)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs = append(s.subs, f)
}

const sealPrefix = "v1:"

// sealKey derives the settings' AES-256 key from GITSTACK_SECRET_KEY, apart
// from every other use of the key.
func sealKey(secretKey string) [32]byte {
	return sealed.Key("gitstack server settings", secretKey)
}

// seal encrypts v for name: the name is the additional data, so a sealed
// value opens only as the setting it was sealed for.
func (s *Store) seal(name Name, v string) (string, error) {
	c, err := sealed.Seal(s.key, []byte(v), []byte(name))
	if err != nil {
		return "", err
	}
	return sealPrefix + base64.RawURLEncoding.EncodeToString(c), nil
}

func (s *Store) open(name Name, c string) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(c, sealPrefix))
	if err != nil || !strings.HasPrefix(c, sealPrefix) {
		return "", errors.New("settings: not a sealed value")
	}
	v, err := sealed.Open(s.key, raw, []byte(name))
	if err != nil {
		return "", err
	}
	return string(v), nil
}

// PrivateTrialOn reports whether an admin turned the hosted trial of
// private repos on (PrivateTrial). Nil-receiver safe: no store, no trial.
func (s *Store) PrivateTrialOn() bool {
	return s != nil && s.Value(PrivateTrial) == "on"
}

// HomepageShown is the homepage visitors get (Homepage): HomepageFactory
// when an admin picked it, else HomepageOriginal. Nil-receiver safe.
func (s *Store) HomepageShown() string {
	if s != nil && s.Value(Homepage) == HomepageFactory {
		return HomepageFactory
	}
	return HomepageOriginal
}
