package aggregate

import (
	"context"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// Identity is the wire shape every ULID-bearing field on a review API
// response uses: the raw ULID plus the resolved handle, display name, and
// GitHub avatar URL. Unknown ULIDs come back with empty fields — never an
// error. AvatarURL is empty for users without a GitHub avatar; the UI falls
// back to initials.
type Identity struct {
	ULID      string `json:"ulid"`
	Handle    string `json:"handle"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	// Bot: an integration's token acted (a CI service's comment), not a
	// person. Handle and Name are then the integration's label.
	Bot bool `json:"bot,omitempty"`
}

// IntegrationIdentity is how an integration's actor (an
// "integration:<id>" ULID) is shown: label, or "integration" when it
// cannot be named (removed since).
func IntegrationIdentity(ulid, label string) Identity {
	if label == "" {
		label = "integration"
	}
	return Identity{ULID: ulid, Handle: label, Name: label, Bot: true}
}

func resolveIdentity(ctx context.Context, deps Deps, ulid string) Identity {
	if ulid == refs.SystemULID {
		// Server-initiated work (settings-proposal reviews, LGTM auto-reset,
		// split-induced comment migration) is authored by the synthetic
		// system actor, which has no users-store row. Label it "gitstack" —
		// the same name httpapi's commit identity uses — instead of leaking
		// an empty handle into the UI.
		return Identity{ULID: ulid, Handle: "gitstack", Name: "gitstack"}
	}
	if ulid == refs.AutorevertULID {
		return Identity{ULID: ulid, Handle: refs.AutorevertHandle, Name: refs.AutorevertHandle}
	}
	if id, ok := strings.CutPrefix(ulid, gitserver.IntegrationActorPrefix); ok {
		label := ""
		if deps.IntegrationLabel != nil {
			label = deps.IntegrationLabel(ctx, id)
		}
		return IntegrationIdentity(ulid, label)
	}
	if ulid == "" || deps.Users == nil {
		return Identity{}
	}
	id := Identity{ULID: ulid}
	if u, ok := deps.UserByULID(ctx, ulid); ok && u != nil {
		id.Handle = u.Handle
		id.Name = u.DisplayName
		id.AvatarURL = u.GitHubAvatarURL
	} else if deps.IntegrationLabel != nil {
		// No person: an integration's comment carries its id.
		if label := deps.IntegrationLabel(ctx, ulid); label != "" {
			return IntegrationIdentity(ulid, label)
		}
	}
	return id
}

// ResolveLander resolves Review.LandedByULID: nil when no lander was
// recorded (a review landed before landed_by existed, or a PR merged on
// GitHub), the automerge sentinel as "automerge", otherwise the user.
func ResolveLander(ctx context.Context, deps Deps, ulid string) *Identity {
	if ulid == "" {
		return nil
	}
	if ulid == refs.AutomergeULID {
		return &Identity{ULID: ulid, Handle: "automerge", Name: "automerge"}
	}
	id := resolveIdentity(ctx, deps, ulid)
	return &id
}

// ResolveReviewers resolves a review's requested-reviewer entries. gs review
// reviewers --add stores what was typed, usually a handle, so an entry that
// is not a known ULID is looked up as a handle: it then displays with the
// user's name and lines up with that user's LGTM. An entry that is neither
// comes back as a bare ULID, as before.
func ResolveReviewers(ctx context.Context, deps Deps, entries []string) []Identity {
	out := make([]Identity, len(entries))
	for i, e := range entries {
		out[i] = resolveReviewer(ctx, deps, e)
	}
	return out
}

func resolveReviewer(ctx context.Context, deps Deps, entry string) Identity {
	id := resolveIdentity(ctx, deps, entry)
	if id.Handle != "" || deps.Users == nil || entry == "" {
		return id
	}
	if u, ok := deps.Users.ByHandle(ctx, strings.ToLower(entry)); ok && u != nil {
		return Identity{ULID: u.ULID, Handle: u.Handle, Name: u.DisplayName, AvatarURL: u.GitHubAvatarURL}
	}
	return id
}
