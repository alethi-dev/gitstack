package notices

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/email"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
)

// Contacts finds the address a user's notices go to: "" with a nil error
// for a user with none. contactemail.Store is one.
type Contacts interface {
	Contact(ctx context.Context, u *users.User) (string, error)
}

// Notifier renders and queues notices. Its methods never fail the caller:
// a notice that cannot be queued is logged, since the change it reports
// has already happened. A nil *Notifier sends nothing, for servers and
// tests wired without one.
type Notifier struct {
	outbox   *Outbox
	contacts Contacts
	base     string
	host     string
	support  string
	now      func() time.Time
}

// NewNotifier queues notices on outbox for the contact emails contacts
// finds. publicURL is the server's external base URL, which the notices
// link to and name.
func NewNotifier(outbox *Outbox, contacts Contacts, publicURL string) *Notifier {
	base := strings.TrimRight(publicURL, "/")
	host := base
	if u, err := url.Parse(base); err == nil && u.Host != "" {
		host = u.Host
	}
	return &Notifier{outbox: outbox, contacts: contacts, base: base, host: host, now: time.Now}
}

// WithSupport names support, the server's help address
// (GITSTACK_SUPPORT_EMAIL), in the notices that send the reader for help.
// It returns n.
func (n *Notifier) WithSupport(support string) *Notifier {
	n.support = support
	return n
}

// URL is path on this server, absolute.
func (n *Notifier) URL(path string) string { return n.base + path }

// Host names this server in a notice ("gitstack.sh").
func (n *Notifier) Host() string { return n.host }

// Settings pages a security notice sends the reader to.
const (
	SignInSettings  = "/settings#sign-in"
	AccountSettings = "/settings#account"
)

// Contact is u's contact email, "" when they have none or it cannot be
// read (logged).
func (n *Notifier) Contact(ctx context.Context, u *users.User) string {
	if n == nil || u == nil {
		return ""
	}
	to, err := n.contacts.Contact(ctx, u)
	if err != nil {
		log.ErrorContext(ctx, "notices: read contact email", "user", u.ULID, "err", err)
		return ""
	}
	return to
}

// Security sends s to u's contact email, when they have one. Handle, At,
// Host and SettingsURL are filled in when s leaves them empty
// (SettingsURL to the sign-in methods).
func (n *Notifier) Security(ctx context.Context, u *users.User, s email.Security) {
	if n == nil || u == nil {
		return
	}
	n.SecurityTo(ctx, n.Contact(ctx, u), u, s)
}

// SecurityTo is Security to the address to: the old contact email after a
// change, or one read before the account was deleted. "" sends nothing.
func (n *Notifier) SecurityTo(ctx context.Context, to string, u *users.User, s email.Security) {
	if n == nil || u == nil || to == "" {
		return
	}
	if s.Handle == "" {
		s.Handle = u.Handle
	}
	if s.At.IsZero() {
		s.At = n.now()
	}
	if s.Location == nil {
		s.Location = n.Zone(ctx, u)
	}
	if s.Host == "" {
		s.Host = n.host
	}
	if s.Support == "" {
		s.Support = n.support
	}
	if s.BaseURL == "" {
		s.BaseURL = n.base
	}
	if s.SettingsURL == "" && s.Kind != email.AccountDeleted {
		s.SettingsURL = n.URL(SignInSettings)
	}
	msg, err := email.RenderSecurity(to, s)
	if err != nil {
		log.ErrorContext(ctx, "notices: render security notice", "user", u.ULID, "kind", s.Kind, "err", err)
		return
	}
	// The request that made the change runs once, so each notice is its
	// own: a random key.
	if _, err := n.outbox.Enqueue(ctx, "security", "security:"+u.ULID+":"+randomKey(), msg); err != nil {
		log.ErrorContext(ctx, "notices: queue security notice", "user", u.ULID, "kind", s.Kind, "err", err)
	}
}

// Queued reports whether a notice with key was ever queued; an error
// reads as true (logged), so a caller skips rather than risks a second
// send.
func (n *Notifier) Queued(ctx context.Context, key string) bool {
	if n == nil {
		return true
	}
	has, err := n.outbox.Has(ctx, key)
	if err != nil {
		log.ErrorContext(ctx, "notices: read outbox", "err", err)
		return true
	}
	return has
}

// Grace queues g for to under key, once: a key queued before is a no-op.
// Host is filled in when g leaves it empty.
func (n *Notifier) Grace(ctx context.Context, key, to string, g email.Grace) {
	if n == nil || to == "" {
		return
	}
	if g.Host == "" {
		g.Host = n.host
	}
	msg, err := email.RenderGrace(to, g)
	if err != nil {
		log.ErrorContext(ctx, "notices: render grace notice", "namespace", g.Namespace, "err", err)
		return
	}
	if _, err := n.outbox.Enqueue(ctx, "grace", key, msg); err != nil {
		log.ErrorContext(ctx, "notices: queue grace notice", "namespace", g.Namespace, "err", err)
	}
}

// Issue queues notice, an issue email (package issuemail), under key,
// once: a key queued before is a no-op. BaseURL is filled in when the
// notice leaves it empty.
func (n *Notifier) Issue(ctx context.Context, key string, notice email.Notice) {
	if n == nil || notice.To == "" {
		return
	}
	if notice.BaseURL == "" {
		notice.BaseURL = n.base
	}
	msg, err := email.RenderNotice(notice)
	if err != nil {
		log.ErrorContext(ctx, "notices: render issue email", "key", key, "err", err)
		return
	}
	if _, err := n.outbox.Enqueue(ctx, "issue", key, msg); err != nil {
		log.ErrorContext(ctx, "notices: queue issue email", "key", key, "err", err)
	}
}

// Zone is u's time zone (users.time_zone, the one their contribution
// chart uses), UTC when they set none or it cannot be read. A notice sent
// after the account is gone reads it first and passes it in.
func (n *Notifier) Zone(ctx context.Context, u *users.User) *time.Location {
	if n == nil || u == nil {
		return time.UTC
	}
	ulid := u.ULID
	prefs, err := db.New(n.outbox.sqlDB).GetUserChartPrefs(ctx, ulid)
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			log.WarnContext(ctx, "notices: read time zone", "user", ulid, "err", err)
		}
		return time.UTC
	}
	if prefs.TimeZone == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(prefs.TimeZone)
	if err != nil {
		return time.UTC
	}
	return loc
}

// SetClock replaces the notifier's clock, for tests.
func (n *Notifier) SetClock(now func() time.Time) { n.now = now }

// randomKey is 16 random bytes in hex.
func randomKey() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// SignInChanged sends the notice for a sign-in method of u's added or
// removed: a passkey by its name, GitHub by its login, single sign-on by
// oidcLabel (the provider's name, "" for "Single sign-on") and the
// account's name there.
func (n *Notifier) SignInChanged(ctx context.Context, u *users.User, id users.Identity, oidcLabel string, added bool) {
	if n == nil {
		return
	}
	s := email.Security{Detail: MethodLabel(id, oidcLabel)}
	switch {
	case id.Method == users.MethodPasskey && added:
		s.Kind = email.PasskeyAdded
	case id.Method == users.MethodPasskey:
		s.Kind = email.PasskeyRemoved
	case added:
		s.Kind = email.SignInAdded
	default:
		s.Kind = email.SignInRemoved
	}
	n.Security(ctx, u, s)
}

// MethodLabel names a sign-in method in a notice: a passkey's name,
// "GitHub (@login)", or "<provider> (<account>)".
func MethodLabel(id users.Identity, oidcLabel string) string {
	switch id.Method {
	case users.MethodPasskey:
		if id.Name == "" {
			return "Passkey"
		}
		return id.Name
	case users.MethodGitHub:
		if id.Name == "" {
			return "GitHub"
		}
		return "GitHub (@" + id.Name + ")"
	}
	label := oidcLabel
	if label == "" {
		label = "Single sign-on"
	}
	if id.Name == "" {
		return label
	}
	return label + " (" + id.Name + ")"
}
