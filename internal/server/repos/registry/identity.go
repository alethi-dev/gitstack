package registry

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/alethi-dev/gitstack/internal/server/db"
)

// A repo's identity as its owners set it: a tagline and an icon. The
// tagline is plain text that pages escape like any other; the icon is a
// PNG the server encoded itself (repoicon), never the bytes someone sent.

// MaxTaglineLen is the longest tagline, in characters: about what a link
// preview shows before it cuts the description off.
const MaxTaglineLen = 160

// ErrTaglineTooLong refuses a tagline over MaxTaglineLen characters.
var ErrTaglineTooLong = errors.New("tagline is too long")

// NormalizeTagline is the tagline a repo stores for raw: one line, with
// runs of whitespace (newlines included) folded to one space, control and
// format characters dropped (a bidi override cannot reorder the text
// around it), and the ends trimmed. "" clears the tagline.
func NormalizeTagline(raw string) (string, error) {
	var b strings.Builder
	space := false
	for _, r := range strings.ToValidUTF8(raw, "") {
		switch {
		case unicode.IsSpace(r):
			space = true
			continue
		case unicode.IsControl(r), unicode.In(r, unicode.Cf):
			continue
		}
		if space && b.Len() > 0 {
			b.WriteByte(' ')
		}
		space = false
		b.WriteRune(r)
	}
	t := b.String()
	if utf8.RuneCountInString(t) > MaxTaglineLen {
		return "", ErrTaglineTooLong
	}
	return t, nil
}

// IconVersionOf is the version a repo records for its icon png: the
// first 12 hex digits of its SHA-256.
func IconVersionOf(png []byte) string {
	sum := sha256.Sum256(png)
	return hex.EncodeToString(sum[:])[:12]
}

// SetTagline implements Store.
func (s *PostgresStore) SetTagline(ctx context.Context, ns, name, tagline string) error {
	rows, err := s.qw.SetRepoTagline(ctx, db.SetRepoTaglineParams{Tagline: tagline, Namespace: ns, Name: name})
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}

// SetIcon implements Store: the bytes and the version change in one
// transaction, so a version never names bytes that are not stored.
func (s *PostgresStore) SetIcon(ctx context.Context, ns, name string, png []byte) error {
	version := ""
	if len(png) > 0 {
		version = IconVersionOf(png)
	}
	return db.Tx(ctx, s.sqlDB, func(q *db.Queries) error {
		rows, err := q.SetRepoIconVersion(ctx, db.SetRepoIconVersionParams{IconVersion: version, Namespace: ns, Name: name})
		if err != nil {
			return err
		}
		if rows == 0 {
			return ErrNotFound
		}
		if version == "" {
			return q.DeleteRepoIcon(ctx, db.DeleteRepoIconParams{Namespace: ns, Name: name})
		}
		return q.UpsertRepoIcon(ctx, db.UpsertRepoIconParams{Namespace: ns, Name: name, Body: png})
	})
}

// Icon implements Store.
func (s *PostgresStore) Icon(ctx context.Context, ns, name string) ([]byte, error) {
	body, err := s.q.GetRepoIcon(ctx, db.GetRepoIconParams{Namespace: ns, Name: name})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return body, nil
}
