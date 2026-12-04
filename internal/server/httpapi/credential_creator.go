package httpapi

import (
	"context"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/identity/authz"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A repo's integration credentials (an integration token, a CI webhook's
// signing secret) belong to the repo, but a repo admin made each one and
// could keep a copy. So a credential works only while the person who made
// it still administers the repo: their account exists, is not disabled,
// and passes authz.CanAdmin (a site admin does). It is decided each time
// the credential is presented, not swept, so it takes effect at once and
// comes back if they are made admin again. A credential from before its
// maker was recorded (created_by or secret_by "") keeps working.

// Refusal messages, which name the fix.
const (
	tokenCreatorLapsedMsg  = "this token was created by someone who no longer administers this repo; a repo admin replaces it in Settings > CI checks"
	secretCreatorLapsedMsg = "this webhook's signing secret was made by someone who no longer administers this repo; a repo admin makes a new one in Settings > CI checks"
)

// creatorAdministers reports whether the user creator still administers
// rec. One cached user read, plus the org memberships only when nothing
// else makes them an admin. A failed user read is an error, not a lapse:
// the caller answers it as unavailable and audits nothing.
func (s *Server) creatorAdministers(ctx context.Context, rec *registry.Repo, creator string) (bool, error) {
	if creator == "" {
		return true, nil
	}
	found, err := s.users.ByULIDs(ctx, []string{creator})
	if err != nil {
		return false, err
	}
	u := found[creator]
	if u == nil || u.Disabled {
		return false, nil
	}
	return authz.CanAdmin(u, rec) || authz.CanAdmin(s.withOrgMemberships(ctx, u), rec), nil
}

// refuseLapsedCredential answers a request whose credential's creator no
// longer administers the repo: 403 with msg, as plain text on a git route,
// which git prints to the CI log as "remote: <msg>", else as the API's
// JSON error.
func refuseLapsedCredential(w http.ResponseWriter, r *http.Request, code, msg string) {
	if isGitRoute(r.URL.Path) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, msg+"\n")
		return
	}
	writeErr(w, http.StatusForbidden, code, msg)
}

// lapsedNoteEvery is how often one credential's refusal is written to the
// log and the audit trail, so a CI loop retrying it does not flood them.
const lapsedNoteEvery = time.Hour

// lapsedNotes remembers which credentials' refusals were noted lately.
type lapsedNotes struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// first reports whether key was not noted in the last lapsedNoteEvery,
// and notes it.
func (n *lapsedNotes) first(key string, now time.Time) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if at, ok := n.seen[key]; ok && now.Sub(at) < lapsedNoteEvery {
		return false
	}
	if n.seen == nil || len(n.seen) >= 4096 {
		// Bounded: forgetting early only writes one more row.
		n.seen = map[string]time.Time{}
	}
	n.seen[key] = now
	return true
}

// noteCreatorLapsed logs and audits a refusal of rec's credential (kind
// "token" or "signing_secret", id its token or integration id) because
// creator no longer administers rec, at most once an hour a credential.
func (s *Server) noteCreatorLapsed(ctx context.Context, rec *registry.Repo, integrationID, kind, id, creator string) {
	if !s.lapsed.first(kind+"\x00"+id, time.Now()) {
		return
	}
	log.WarnContext(ctx, "integration credential refused: its creator no longer administers the repo",
		"repo", rec.QualifiedName(), "integration", integrationID, "credential", kind, "id", id, "created_by", creator)
	s.RecordAuditAs(ctx, "", "integration.creator_not_admin", "repo", rec.ID, map[string]any{
		"repo": rec.QualifiedName(), "integration": integrationID, "credential": kind, "id": id, "created_by": creator})
}
