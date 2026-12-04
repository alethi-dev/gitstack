package store

import "strings"

// The refs git kept review data in before the cutover to Postgres
// (docs/design/2026-10-20-review-data-in-postgres.md, What is in git
// today). Nothing reads or writes them any more, and the tests check that
// none reaches git (storetest.GitRecordRefs). Patchset pins and manifests
// are not among them: they stay in git, where gs reads them.

// Old review data ref kinds, as OldReviewDataRef names them.
const (
	OldRefOpLog       = "op_log"       // refs/reviews/<R>/users/<ulid>
	OldRefRecord      = "record"       // refs/gitstack/reviews/<R>/meta
	OldRefDescription = "description"  // refs/gitstack/branches/<b>/description
	OldRefCounter     = "counter"      // refs/gitstack/reviews/_next_id, refs/gitstack/branches/_next_push_id
	OldRefLandJournal = "land_journal" // refs/gitstack/staging/land-<ulid>
	OldRefCIRequest   = "ci_request"   // refs/gitstack/ci/<R>
)

// OldReviewDataRef names the kind of review data ref is, as git held it
// before the cutover, and "" for any other ref: a branch, a tag, a
// patchset pin, a manifest, or anything else.
func OldReviewDataRef(ref string) string {
	switch {
	case ref == "refs/gitstack/reviews/_next_id", ref == "refs/gitstack/branches/_next_push_id":
		return OldRefCounter
	case strings.HasPrefix(ref, "refs/reviews/"):
		return OldRefOpLog
	case strings.HasPrefix(ref, "refs/gitstack/reviews/"):
		rest := strings.TrimPrefix(ref, "refs/gitstack/reviews/")
		if id, tail, ok := strings.Cut(rest, "/"); ok && id != "" && tail == "meta" {
			return OldRefRecord
		}
	case strings.HasPrefix(ref, "refs/gitstack/branches/"):
		rest := strings.TrimPrefix(ref, "refs/gitstack/branches/")
		if branch, ok := strings.CutSuffix(rest, "/description"); ok && branch != "" {
			return OldRefDescription
		}
	case strings.HasPrefix(ref, "refs/gitstack/staging/land-"):
		return OldRefLandJournal
	case strings.HasPrefix(ref, "refs/gitstack/ci/"):
		return OldRefCIRequest
	}
	return ""
}
