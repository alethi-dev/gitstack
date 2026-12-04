// Package refs holds the review refs that stay in git: patchset pins, the
// branch manifest ref, the server's synthetic identities, and the
// git-plumbing primitives that write refs.
//
// The rest of the review data (records, op logs, descriptions, counters,
// land journals, CI requests) is Postgres rows, read and written through
// internal/server/review/store.
package refs

import (
	"fmt"

	"github.com/alethi-dev/gitstack/internal/reviewid"
	"github.com/alethi-dev/gitstack/internal/stackref"
)

// Server-side committer identity. Author identity is per-user and is built
// from the user's ULID via UserAuthorName/UserAuthorEmail; committer is fixed.
const (
	CommitterName  = "gitstack-server"
	CommitterEmail = "server@gitstack"
)

// SystemULID is the synthetic actor used to author server-initiated ops such
// as LGTM auto-reset and split-induced comment migration (design D15, D11).
// 26 ASCII characters from Crockford's base32 alphabet, padded so the
// ulid.Valid check passes.
const SystemULID = "00000000000000000000SYSTEM"

// AutomergeULID is the synthetic lander recorded on a review that the
// automerge evaluator landed (no human pressed land). Same shape rules as
// SystemULID so it passes ulid.Valid; identity resolvers label it
// "automerge".
const AutomergeULID = "00000000000000000000AMERGE"

// AutorevertULID is the synthetic actor of the server's own reverts
// (internal/server/autorevert): it authors and lands the revert of a land
// that turned a base branch red, and posts the comments that say so. Same
// shape rules as SystemULID; identity resolvers label it "auto-revert".
// No session can act as it, which is what lets the land gate trust a
// review it authored.
const AutorevertULID = "0000000000000000000AREVERT"

// AutorevertHandle is how AutorevertULID is shown.
const AutorevertHandle = "auto-revert"

// Synthetic reports whether ulid is one of the server's synthetic actors,
// which have no users-store row.
func Synthetic(ulid string) bool {
	return ulid == SystemULID || ulid == AutomergeULID || ulid == AutorevertULID
}

// UserAuthorName / UserAuthorEmail derive the synthetic git identity for a
// user from their ULID. The reviews data model never surfaces these strings —
// they exist only so the underlying commit object has well-formed author
// fields without consulting ambient git config.
func UserAuthorName(userULID string) string  { return "user-" + userULID }
func UserAuthorEmail(userULID string) string { return userULID + "@users.gitstack" }

// ValidBranchName reports whether branch is a name gitstack accepts for a
// stacked branch (stackref.ValidBranchName).
func ValidBranchName(branch string) error { return stackref.ValidBranchName(branch) }

// PatchsetRef returns refs/gitstack/reviews/<R-id>/patchsets/<N> — the
// per-patchset GC pin (design §4 D14, plan §8.2). N must be ≥1.
func PatchsetRef(reviewID string, num int) (string, error) {
	if !reviewid.Valid(reviewID) {
		return "", fmt.Errorf("invalid review_id %q", reviewID)
	}
	if num <= 0 {
		return "", fmt.Errorf("invalid patchset num %d", num)
	}
	return fmt.Sprintf("refs/gitstack/reviews/%s/patchsets/%d", reviewID, num), nil
}

// ValidStackKey validates key as the name review data keeps a stack
// under: an owner branch, or a lane's "@<ulid>/<branch>" (see stack.go).
func ValidStackKey(key string) error {
	_, err := ParseStackKey(key)
	return err
}

// ManifestRef returns the ref whose blob is the most-recently-accepted
// manifest of the stack named by key (design §4 storage, D12):
// refs/gitstack/branches/<branch>/manifest for an owner branch,
// refs/gitstack/lanes/<ulid>/<branch>/manifest for a lane.
func ManifestRef(key string) (string, error) {
	s, err := ParseStackKey(key)
	if err != nil {
		return "", err
	}
	return s.ManifestRef(), nil
}
