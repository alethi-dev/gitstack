// Package integrations stores a repo's integrations with outside services
// and the tokens that belong to them
// (docs/design/2026-10-03-connectors.md, Data model). An integration is a
// repo's use of one service for one job, with its settings and its sealed
// secrets; an integration token is a credential that belongs to an
// integration rather than a person, such as the read-only fetch token a CI
// service's agents clone the repo with.
//
// Phase 1's namespace-level connections do not exist yet, so every
// integration holds its own credentials (ConnectionID ""). When
// connections land, an integration points at one and its secrets move
// there.
package integrations

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/sealed"
	"github.com/alethi-dev/gitstack/internal/ulid"
)

// Jobs an integration does.
const (
	JobCI = "ci"
	// JobIssues is an issue tracker (docs/design/2026-11-24-issue-trackers.md).
	JobIssues = "issues"
)

// Integration statuses.
const (
	StatusActive = "active"
	// StatusBroken: the service refused the integration's credentials (a
	// revoked token, say). Its checks read as missing until it is
	// connected again.
	StatusBroken = "broken"
	// StatusOff: an owner turned the integration off (a repo's GitStack
	// issues). The row stays, with everything that hangs off it, so
	// turning it on again restores it as it was.
	StatusOff = "off"
)

// Token kinds.
const (
	// TokenFetch is a read-only git credential for the integration's repo:
	// it can clone and fetch any commit by id, including review commits a
	// plain clone skips, and nothing else.
	TokenFetch = "fetch"
)

// Token scopes: what a token may do, always in its one repo. Every token
// can fetch.
const (
	// ScopeFetch: clone and fetch any commit by id.
	ScopeFetch = "fetch"
	// ScopeChecks: post checks through the checks API.
	ScopeChecks = "checks"
	// ScopeTags: create tags (never move or delete one).
	ScopeTags = "tags"
	// ScopeBranches: push branches matching the token's patterns, never
	// the base branch or a stack branch.
	ScopeBranches = "branches"
	// ScopeComment: post a review-wide comment, shown as the integration.
	ScopeComment = "comment"
)

// Scopes are every scope, in display order.
var Scopes = []string{ScopeFetch, ScopeChecks, ScopeTags, ScopeBranches, ScopeComment}

// TokenSpec is the rights an owner gives a new token.
type TokenSpec struct {
	Scopes []string
	// Branches are the globs (path.Match) a token with ScopeBranches may
	// push.
	Branches []string
}

// Normalize checks spec and returns it in canonical form: fetch always
// in, scopes known and in display order, branch globs valid and present
// exactly when ScopeBranches is.
func (spec TokenSpec) Normalize() (TokenSpec, error) {
	want := map[string]bool{ScopeFetch: true}
	for _, s := range spec.Scopes {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !slices.Contains(Scopes, s) {
			return TokenSpec{}, fmt.Errorf("unknown token scope %q", s)
		}
		want[s] = true
	}
	var out TokenSpec
	for _, s := range Scopes {
		if want[s] {
			out.Scopes = append(out.Scopes, s)
		}
	}
	for _, g := range spec.Branches {
		g = strings.TrimSpace(g)
		if g == "" {
			continue
		}
		if _, err := path.Match(g, ""); err != nil || strings.Contains(g, ",") {
			return TokenSpec{}, fmt.Errorf("invalid branch pattern %q", g)
		}
		out.Branches = append(out.Branches, g)
	}
	switch {
	case want[ScopeBranches] && len(out.Branches) == 0:
		return TokenSpec{}, errors.New("the branches scope needs at least one branch pattern")
	case !want[ScopeBranches] && len(out.Branches) > 0:
		return TokenSpec{}, errors.New("branch patterns need the branches scope")
	}
	return out, nil
}

// TokenPrefix starts every integration token, so the auth middleware can
// tell one from a person's device token without a lookup.
const TokenPrefix = "gsi_"

// Integration is one integration, its secrets opened.
type Integration struct {
	ID     string
	RepoID string
	// ConnectionID is the namespace connection it uses, "" while it holds
	// its own credentials (always, until Phase 1's connections).
	ConnectionID string
	// Kind is the connector kind ("buildkite").
	Kind string
	// Job is what it does for the repo (JobCI, JobIssues).
	Job string
	// RemoteID is the service's id for what it points at.
	RemoteID     string
	Settings     map[string]string
	Secrets      map[string]string
	Status       string
	StatusDetail string
	// LastEventAt is when the service last reached GitStack with a
	// delivery that verified (RFC 3339), "" for never.
	LastEventAt string
	// CreatedBy is who connected it, and SecretBy who made its current
	// secrets (its creator, until someone makes a new signing secret); ""
	// for a row from before it was recorded.
	CreatedBy string
	SecretBy  string
	CreatedAt string
	UpdatedAt string
	// Name is a CI integration's name as a builder
	// (docs/design/2026-12-05-policy-star-checks.md): what policy.star's
	// check(by = ...) names, unique among the repo's CI integrations. ""
	// for an integration that is no builder (an issue tracker), or a CI
	// integration an older server connected.
	Name string
	// Timeout is how long the builder has to report the checks a request
	// lists; zero is DefaultTimeoutFor its kind.
	Timeout time.Duration
}

// Token is an integration token's record; the token itself is shown once,
// when it is made, and only its hash is kept.
type Token struct {
	ID            string
	IntegrationID string
	Kind          string
	// Scopes and Branches are the rights the owner gave it (TokenSpec).
	Scopes     []string
	Branches   []string
	CreatedBy  string
	CreatedAt  string
	LastUsedAt string
}

// Builder timeouts: how long a builder has to report a request's checks.
// DefaultTimeout is for a kind DefaultTimeoutFor does not name.
const (
	DefaultTimeout = time.Hour
	MinTimeout     = time.Minute
	MaxTimeout     = 24 * time.Hour
)

// DefaultTimeoutFor is the timeout a new builder of kind gets: an hour for
// GitHub Actions, 90 minutes for Buildkite, 20 minutes for a webhook.
func DefaultTimeoutFor(kind string) time.Duration {
	switch kind {
	case "buildkite":
		return 90 * time.Minute
	case "webhook":
		return 20 * time.Minute
	}
	return DefaultTimeout
}

// MaxNameLen caps a builder's name.
const MaxNameLen = 32

// ValidName reports whether name may name a builder: 1 to MaxNameLen
// lowercase letters, digits, '-' and '_', starting with a letter or digit.
func ValidName(name string) bool {
	if name == "" || len(name) > MaxNameLen {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case (r == '-' || r == '_') && i > 0:
		default:
			return false
		}
	}
	return true
}

// ValidTimeout reports whether d is a builder timeout GitStack takes.
func ValidTimeout(d time.Duration) bool { return d >= MinTimeout && d <= MaxTimeout }

// ErrNameTaken is a builder name another CI integration of the repo has.
var ErrNameTaken = errors.New("integrations: the repo already has a builder with this name")

// ErrNotFound is an id that names no integration.
var ErrNotFound = errors.New("integrations: not found")

// ErrDuplicate is a second integration of the same kind pointing at the
// same remote on one repo.
var ErrDuplicate = errors.New("integrations: the repo already has this integration")

// sealPurpose keys the secrets apart from every other use of the server's
// secret key (sealed.Key).
const sealPurpose = "gitstack integration secrets"

// Store is the integrations on the app database.
type Store struct {
	write *sql.DB
	q, qw *db.Queries
	key   [32]byte
	now   func() time.Time
}

// NewStore binds the store to the app database's read and write pools,
// sealing secrets under secretKey (GITSTACK_SECRET_KEY).
func NewStore(readDB, writeDB *sql.DB, secretKey string) *Store {
	return &Store{write: writeDB, q: db.New(readDB), qw: db.New(writeDB), key: sealed.Key(sealPurpose, secretKey), now: time.Now}
}

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339Nano) }

// sealAD binds sealed secrets to their integration, so a row's secrets
// never open as another's.
func sealAD(id string) []byte { return []byte("integration:" + id) }

func (s *Store) seal(id string, secrets map[string]string) ([]byte, error) {
	if secrets == nil {
		secrets = map[string]string{}
	}
	body, err := json.Marshal(secrets)
	if err != nil {
		return nil, err
	}
	return sealed.Seal(s.key, body, sealAD(id))
}

func (s *Store) fromRow(r db.Integration) (Integration, error) {
	in := Integration{
		ID: r.ID, RepoID: r.RepoID, ConnectionID: r.ConnectionID, Kind: r.Kind, Job: r.Job, RemoteID: r.RemoteID,
		Status: r.Status, StatusDetail: r.StatusDetail, LastEventAt: r.LastEventAt,
		CreatedBy: r.CreatedBy, SecretBy: r.SecretBy, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
		Name: r.Name, Timeout: time.Duration(r.TimeoutSeconds) * time.Second,
		Settings: map[string]string{}, Secrets: map[string]string{},
	}
	if err := json.Unmarshal([]byte(r.SettingsJSON), &in.Settings); err != nil {
		return Integration{}, fmt.Errorf("integration %s: settings: %w", r.ID, err)
	}
	// An empty box is no secrets: a row SQL wrote for a tracker that holds
	// none (GitHub's issues, which use the App installation).
	if len(r.SecretsSealed) == 0 {
		return in, nil
	}
	body, err := sealed.Open(s.key, r.SecretsSealed, sealAD(r.ID))
	if err != nil {
		return Integration{}, fmt.Errorf("integration %s: secrets: %w", r.ID, err)
	}
	if err := json.Unmarshal(body, &in.Secrets); err != nil {
		return Integration{}, fmt.Errorf("integration %s: secrets: %w", r.ID, err)
	}
	return in, nil
}

// Create adds in to its repo and returns it as stored, with a new ID. The
// repo's CI integration count moves in the same transaction. A CI
// integration with no Name gets the first free one of its kind ("webhook",
// "webhook-2", ...), and one with no Timeout gets DefaultTimeoutFor its
// kind.
// ErrNameTaken when another CI integration of the repo has in.Name.
func (s *Store) Create(ctx context.Context, in Integration) (Integration, error) {
	if in.RepoID == "" || in.Kind == "" || in.Job == "" {
		return Integration{}, fmt.Errorf("integrations: create needs a repo, kind and job")
	}
	if in.Timeout == 0 {
		in.Timeout = DefaultTimeoutFor(in.Kind)
	}
	if in.Job == JobCI && in.Name == "" {
		name, err := s.freeName(ctx, in.RepoID, in.Kind)
		if err != nil {
			return Integration{}, err
		}
		in.Name = name
	}
	id, err := ulid.New()
	if err != nil {
		return Integration{}, err
	}
	settings, err := json.Marshal(nonNil(in.Settings))
	if err != nil {
		return Integration{}, err
	}
	box, err := s.seal(id, in.Secrets)
	if err != nil {
		return Integration{}, err
	}
	now := s.stamp()
	err = s.tx(ctx, func(q *db.Queries) error {
		if err := q.InsertIntegration(ctx, db.InsertIntegrationParams{
			ID: id, RepoID: in.RepoID, ConnectionID: in.ConnectionID, Kind: in.Kind, Job: in.Job, RemoteID: in.RemoteID,
			SettingsJSON: string(settings), SecretsSealed: box, CreatedBy: in.CreatedBy, CreatedAt: now,
			Name: in.Name, TimeoutSeconds: int64(in.Timeout / time.Second),
		}); err != nil {
			return err
		}
		return q.RecountRepoCIIntegrations(ctx, in.RepoID)
	})
	if err != nil {
		if db.IsUniqueViolationOf(err, builderNameIndex) {
			return Integration{}, ErrNameTaken
		}
		if db.IsUniqueViolation(err) {
			return Integration{}, ErrDuplicate
		}
		return Integration{}, err
	}
	got, ok, err := s.Get(ctx, id)
	if err == nil && !ok {
		err = ErrNotFound
	}
	return got, err
}

// builderNameIndex keeps builder names unique per repo.
const builderNameIndex = "integrations_builder_name"

// freeName is the first name of kind no CI integration of the repo has:
// kind, then kind-2, kind-3, ...
func (s *Store) freeName(ctx context.Context, repoID, kind string) (string, error) {
	all, err := s.ForRepo(ctx, repoID)
	if err != nil {
		return "", err
	}
	taken := map[string]bool{}
	for _, in := range all {
		if in.Job == JobCI {
			taken[in.Name] = true
		}
	}
	base := strings.ToLower(kind)
	if len(base) > MaxNameLen-4 {
		base = base[:MaxNameLen-4]
	}
	name := base
	for n := 2; taken[name]; n++ {
		name = fmt.Sprintf("%s-%d", base, n)
	}
	return name, nil
}

// Builder is the repo's CI integration named name; false when there is
// none.
func (s *Store) Builder(ctx context.Context, repoID, name string) (Integration, bool, error) {
	all, err := s.ForRepo(ctx, repoID)
	if err != nil {
		return Integration{}, false, err
	}
	for _, in := range all {
		if in.Job == JobCI && in.Name == name && name != "" {
			return in, true, nil
		}
	}
	return Integration{}, false, nil
}

// Builders is the repo's CI integrations, oldest first: its builders.
func (s *Store) Builders(ctx context.Context, repoID string) ([]Integration, error) {
	all, err := s.ForRepo(ctx, repoID)
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, in := range all {
		if in.Job == JobCI {
			out = append(out, in)
		}
	}
	return out, nil
}

// SetBuilder renames builder id and sets its timeout (zero is
// DefaultTimeout). ErrNameTaken when another builder of the repo has
// name, ErrNotFound when id names none.
func (s *Store) SetBuilder(ctx context.Context, id, name string, timeout time.Duration) error {
	if timeout == 0 {
		timeout = DefaultTimeout
	}
	n, err := s.qw.SetIntegrationBuilder(ctx, db.SetIntegrationBuilderParams{ID: id, Name: name,
		TimeoutSeconds: int64(timeout / time.Second), UpdatedAt: s.stamp()})
	switch {
	case db.IsUniqueViolationOf(err, builderNameIndex):
		return ErrNameTaken
	case err == nil && n == 0:
		return ErrNotFound
	}
	return err
}

// SetConfig replaces the integration's settings and the remote id they
// point at, as its connector validated them. ErrDuplicate when another
// integration of the repo and kind points at remoteID.
func (s *Store) SetConfig(ctx context.Context, id string, settings map[string]string, remoteID string) error {
	body, err := json.Marshal(nonNil(settings))
	if err != nil {
		return err
	}
	n, err := s.qw.SetIntegrationConfig(ctx, db.SetIntegrationConfigParams{ID: id, SettingsJSON: string(body), RemoteID: remoteID, UpdatedAt: s.stamp()})
	switch {
	case db.IsUniqueViolation(err):
		return ErrDuplicate
	case err == nil && n == 0:
		return ErrNotFound
	}
	return err
}

func nonNil(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func (s *Store) tx(ctx context.Context, fn func(q *db.Queries) error) error {
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(s.qw.WithTx(tx)); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Get reads one integration; false when there is none.
func (s *Store) Get(ctx context.Context, id string) (Integration, bool, error) {
	r, err := s.q.GetIntegration(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return Integration{}, false, nil
	}
	if err != nil {
		return Integration{}, false, err
	}
	in, err := s.fromRow(r)
	return in, err == nil, err
}

// ForRepo is the repo's integrations, oldest first.
func (s *Store) ForRepo(ctx context.Context, repoID string) ([]Integration, error) {
	rows, err := s.q.ListRepoIntegrations(ctx, repoID)
	if err != nil {
		return nil, err
	}
	return s.all(rows)
}

// OfKind is every integration of one connector kind.
func (s *Store) OfKind(ctx context.Context, kind string) ([]Integration, error) {
	rows, err := s.q.ListIntegrationsByKind(ctx, kind)
	if err != nil {
		return nil, err
	}
	return s.all(rows)
}

func (s *Store) all(rows []db.Integration) ([]Integration, error) {
	out := make([]Integration, 0, len(rows))
	for _, r := range rows {
		in, err := s.fromRow(r)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	return out, nil
}

// Delete removes an integration with its tokens and the checks it
// reported, so a required check it reported reads as missing again. The
// repo's CI integration count moves in the same transaction.
func (s *Store) Delete(ctx context.Context, id string) error {
	in, ok, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotFound
	}
	return s.tx(ctx, func(q *db.Queries) error {
		if err := q.DeleteIntegrationChecks(ctx, id); err != nil {
			return err
		}
		if _, err := q.DeleteIntegration(ctx, id); err != nil {
			return err
		}
		return q.RecountRepoCIIntegrations(ctx, in.RepoID)
	})
}

// SetStatus records whether the integration works, with why not.
func (s *Store) SetStatus(ctx context.Context, id, status, detail string) error {
	return s.qw.SetIntegrationStatus(ctx, db.SetIntegrationStatusParams{ID: id, Status: status, StatusDetail: detail, UpdatedAt: s.stamp()})
}

// SetSettings replaces the integration's settings: an issue tracker's
// prefixes, default and visibility, which its repo's settings page edits.
func (s *Store) SetSettings(ctx context.Context, id string, settings map[string]string) error {
	body, err := json.Marshal(nonNil(settings))
	if err != nil {
		return err
	}
	n, err := s.qw.SetIntegrationSettings(ctx, db.SetIntegrationSettingsParams{ID: id, SettingsJSON: string(body), UpdatedAt: s.stamp()})
	if err == nil && n == 0 {
		err = ErrNotFound
	}
	return err
}

// SetSecrets replaces the integration's secrets with ones by made.
func (s *Store) SetSecrets(ctx context.Context, id string, secrets map[string]string, by string) error {
	box, err := s.seal(id, secrets)
	if err != nil {
		return err
	}
	return s.qw.SetIntegrationSecrets(ctx, db.SetIntegrationSecretsParams{ID: id, SecretsSealed: box, SecretBy: by, UpdatedAt: s.stamp()})
}

// NoteEvent records a delivery from the service that verified.
func (s *Store) NoteEvent(ctx context.Context, id string) error {
	return s.qw.NoteIntegrationEvent(ctx, db.NoteIntegrationEventParams{ID: id, LastEventAt: s.stamp()})
}

// Has reports whether the token has scope.
func (t Token) Has(scope string) bool { return slices.Contains(t.Scopes, scope) }

// MayPushBranch reports whether the token may push branch: it has the
// branches scope and one of its patterns matches. The caller refuses the
// base branch and stack branches whatever the patterns say.
func (t Token) MayPushBranch(branch string) bool {
	if !t.Has(ScopeBranches) {
		return false
	}
	for _, g := range t.Branches {
		if ok, _ := path.Match(g, branch); ok {
			return true
		}
	}
	return false
}

// NewToken makes a token of kind for the integration with the rights in
// spec and returns it, the only time it is shown, with its record. It
// replaces the integration's tokens of that kind, which stop working at
// once.
func (s *Store) NewToken(ctx context.Context, integrationID, kind, createdBy string, spec TokenSpec) (string, Token, error) {
	spec, err := spec.Normalize()
	if err != nil {
		return "", Token{}, err
	}
	raw, err := auth.NewToken()
	if err != nil {
		return "", Token{}, err
	}
	plain := TokenPrefix + raw
	id, err := ulid.New()
	if err != nil {
		return "", Token{}, err
	}
	tok := Token{ID: id, IntegrationID: integrationID, Kind: kind, Scopes: spec.Scopes, Branches: spec.Branches, CreatedBy: createdBy, CreatedAt: s.stamp()}
	err = s.tx(ctx, func(q *db.Queries) error {
		if err := q.DeleteIntegrationTokens(ctx, db.DeleteIntegrationTokensParams{IntegrationID: integrationID, Kind: kind}); err != nil {
			return err
		}
		return q.InsertIntegrationToken(ctx, db.InsertIntegrationTokenParams{
			ID: id, IntegrationID: integrationID, Kind: kind, Hash: auth.HashToken(plain), CreatedBy: createdBy, CreatedAt: tok.CreatedAt,
			Scopes: strings.Join(spec.Scopes, ","), Branches: strings.Join(spec.Branches, ","),
		})
	})
	if err != nil {
		return "", Token{}, err
	}
	return plain, tok, nil
}

// Tokens is the integration's token records.
func (s *Store) Tokens(ctx context.Context, integrationID string) ([]Token, error) {
	rows, err := s.q.ListIntegrationTokens(ctx, integrationID)
	if err != nil {
		return nil, err
	}
	out := make([]Token, 0, len(rows))
	for _, r := range rows {
		out = append(out, tokenFromRow(r))
	}
	return out, nil
}

func tokenFromRow(r db.IntegrationToken) Token {
	return Token{ID: r.ID, IntegrationID: r.IntegrationID, Kind: r.Kind, Scopes: splitList(r.Scopes), Branches: splitList(r.Branches),
		CreatedBy: r.CreatedBy, CreatedAt: r.CreatedAt, LastUsedAt: r.LastUsedAt}
}

func splitList(s string) []string {
	if s == "" {
		return nil
	}
	return strings.Split(s, ",")
}

// TokenOf is the integration's token of kind; false when it has none.
func (s *Store) TokenOf(ctx context.Context, integrationID, kind string) (Token, bool, error) {
	r, err := s.q.GetIntegrationTokenOfKind(ctx, db.GetIntegrationTokenOfKindParams{IntegrationID: integrationID, Kind: kind})
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, false, nil
	}
	if err != nil {
		return Token{}, false, err
	}
	return tokenFromRow(r), true, nil
}

// IsToken reports whether plain looks like an integration token.
func IsToken(plain string) bool { return strings.HasPrefix(plain, TokenPrefix) }

// Resolve finds the token plain is and its integration; false when it is
// no token of a live integration.
func (s *Store) Resolve(ctx context.Context, plain string) (Token, Integration, bool, error) {
	if !IsToken(plain) {
		return Token{}, Integration{}, false, nil
	}
	r, err := s.q.GetIntegrationTokenByHash(ctx, auth.HashToken(plain))
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, Integration{}, false, nil
	}
	if err != nil {
		return Token{}, Integration{}, false, err
	}
	in, ok, err := s.Get(ctx, r.IntegrationID)
	if err != nil || !ok {
		return Token{}, Integration{}, false, err
	}
	return tokenFromRow(r), in, true, nil
}

// TouchToken records a use of the token.
func (s *Store) TouchToken(ctx context.Context, id string) error {
	return s.qw.TouchIntegrationToken(ctx, db.TouchIntegrationTokenParams{ID: id, LastUsedAt: s.stamp()})
}

// RepoName is the current namespace and name of the repo with the stable
// id repoID; false when there is none.
func (s *Store) RepoName(ctx context.Context, repoID string) (ns, name string, ok bool, err error) {
	r, err := s.q.GetRepoNameByID(ctx, repoID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return r.Namespace, r.Name, true, nil
}
