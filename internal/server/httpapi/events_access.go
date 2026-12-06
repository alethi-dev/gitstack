package httpapi

import (
	"context"
	"math/rand/v2"
	"net/http"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/identity/auth"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/identity/sessions"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/reqmemo"
)

// defaultEventsRecheck is how often an open event stream checks that its
// caller may still read the repo. A stream is authorized when it opens and
// then lives as long as the page; without the check, a collaborator
// removed, a user disabled or signed out, or a repo made private would
// keep hearing the repo's events.
const defaultEventsRecheck = time.Minute

func (s *Server) eventsRecheckEvery() time.Duration {
	if s.eventsRecheck > 0 {
		return s.eventsRecheck
	}
	return defaultEventsRecheck
}

// defaultEventsMaxAge bounds how long one event stream stays open, so
// nothing a stream was granted at its open outlives it by more than this,
// whatever the rechecks miss. The browser reconnects a stream the server
// ends (ui/widgets/shared/sse.ts, ui/static/stacks.js), and the reconnect
// is authorized afresh; its hello makes the page fetch again what it
// shows, so a page pays one refresh an hour.
const defaultEventsMaxAge = time.Hour

// eventsLifetime is how long a stream opened now stays open: the max age
// less up to a tenth of it at random, so the streams a deploy reconnects
// all at once do not all reconnect again at the same moment.
func (s *Server) eventsLifetime() time.Duration {
	maxAge := s.eventsMaxAge
	if maxAge <= 0 {
		maxAge = defaultEventsMaxAge
	}
	if spread := int64(maxAge / 10); spread > 0 {
		maxAge -= time.Duration(rand.Int64N(spread))
	}
	return maxAge
}

// streamReadable reports whether the caller of r, an event stream on repo,
// may still read it, judged as the stream's open was:
//
//   - the caller still signs in as they did (streamCaller);
//   - the repo is still registered under its name with the same id (a
//     repo deleted and created again under the name is another repo);
//   - that user may read it (authz.CanRead).
//
// Each check reads afresh: a new request memo, so the entity cache serves
// only what no write since has dropped. A lookup that fails reads as no
// access: the stream closes and the browser reconnects, and the reconnect
// is authorized as any request is.
func (s *Server) streamReadable(r *http.Request, repo *registry.Repo) bool {
	ctx := reqmemo.With(r.Context())
	u, ok := s.streamCaller(ctx, r)
	if !ok {
		return false
	}
	now, ok := s.repos.Get(ctx, repo.Namespace, repo.Name)
	if !ok || now.ID != repo.ID {
		return false
	}
	return authz.CanRead(u, now)
}

// streamCaller is who the caller of r, an event stream, is now, read with
// ctx: ok while the credential r carried still signs in, its device token
// still resolving or its session still existing, to the same user, who is
// not disabled. The user comes with their org memberships read afresh. An
// anonymous caller stays anonymous (nil, true).
func (s *Server) streamCaller(ctx context.Context, r *http.Request) (*users.User, bool) {
	var u *users.User
	via, _ := r.Context().Value(ctxKeyAuthVia).(string)
	switch via {
	case "bearer", "basic":
		token := bearerToken(r)
		if via == "basic" {
			_, token, _ = r.BasicAuth()
		}
		if token == "" || integrations.IsToken(token) {
			return nil, false
		}
		d, ok := s.devices.ByTokenHash(ctx, auth.HashToken(token))
		if !ok {
			return nil, false
		}
		if u, ok = s.users.ByULID(ctx, d.UserULID); !ok {
			return nil, false
		}
	case "cookie":
		c, err := r.Cookie(sessions.CookieName)
		if err != nil || c.Value == "" {
			return nil, false
		}
		sess, ok, err := s.sessions.Lookup(ctx, c.Value)
		if err != nil || !ok || sess.Recovery() {
			return nil, false
		}
		if u, ok = s.users.ByULID(ctx, sess.UserULID); !ok {
			return nil, false
		}
	case "anonymous":
		return nil, true
	default:
		// No other credential opens a stream (an integration token is
		// refused on this route).
		return nil, false
	}
	if u.Disabled {
		return nil, false
	}
	if was := ctxUser(r); was == nil || was.ULID != u.ULID {
		return nil, false
	}
	return s.withOrgMemberships(ctx, u), true
}
