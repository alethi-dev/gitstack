package store

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/reviewid"
)

// PinnedReviewNumber reads, from the repo's git refs alone, the highest
// review number a patchset pin or a manifest row (an owner branch's or a
// lane's) names: what a restore of the review database must raise its
// review counter past (gitstack-server reviews raise-counters), since the
// pins and manifests stay in git and outlive the rows a restore loses. It costs one for-each-ref and one
// cat-file --batch over the manifests.
//
// A manifest that does not parse still counts: its review ids are read
// from its text (unreadableManifestIDs). A manifest whose blob is gone, or
// whose text names no review id, fails the read, naming the manifest, so
// the floor is never lowered by a manifest nobody could read.
func PinnedReviewNumber(ctx context.Context, bare string) (int, error) {
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "for-each-ref",
		"--format=%(objectname) %(refname)", "refs/gitstack/reviews/", "refs/gitstack/branches/", "refs/gitstack/lanes/")
	var out, errb bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &errb
	if err := cmd.Run(); err != nil {
		return 0, fmt.Errorf("for-each-ref: %w\n%s", err, errb.String())
	}
	review := 0
	var manifests []string
	for line := range strings.Lines(out.String()) {
		sha, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		switch {
		case (strings.HasPrefix(ref, "refs/gitstack/branches/") || strings.HasPrefix(ref, "refs/gitstack/lanes/")) &&
			strings.HasSuffix(ref, "/manifest"):
			manifests = append(manifests, sha)
		case strings.HasPrefix(ref, "refs/gitstack/reviews/"):
			id, tail, _ := strings.Cut(strings.TrimPrefix(ref, "refs/gitstack/reviews/"), "/")
			if strings.HasPrefix(tail, "patchsets/") {
				review = max(review, reviewNumberOf(id))
			}
		}
	}
	err := forEachBlob(ctx, bare, manifests, func(i int, body []byte) error {
		if body == nil {
			return fmt.Errorf("manifest blob %s is missing, so the review numbers it names cannot be read", manifests[i])
		}
		ids, err := ManifestReviewIDs(body)
		if err != nil {
			if ids = unreadableManifestIDs(body); len(ids) == 0 {
				return fmt.Errorf("manifest blob %s does not parse and names no review id: %w", manifests[i], err)
			}
		}
		for _, id := range ids {
			review = max(review, reviewNumberOf(id))
		}
		return nil
	})
	return review, err
}

// manifestIDRe finds a review id in a manifest's text.
var manifestIDRe = regexp.MustCompile(`"review_id"\s*:\s*"(R[0-9]+)"`)

// unreadableManifestIDs is every review id the text of a manifest that does
// not parse names.
func unreadableManifestIDs(body []byte) []string {
	var ids []string
	for _, m := range manifestIDRe.FindAllSubmatch(body, -1) {
		ids = append(ids, string(m[1]))
	}
	return ids
}

// ManifestReviewIDs returns the review ids a manifest body's rows name.
func ManifestReviewIDs(body []byte) ([]string, error) {
	var m struct {
		Reviews []struct {
			ReviewID string `json:"review_id"`
		} `json:"reviews"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(m.Reviews))
	for _, r := range m.Reviews {
		ids = append(ids, r.ReviewID)
	}
	return ids, nil
}

// reviewNumberOf is the n of a review id R<n>, 0 for anything else.
func reviewNumberOf(id string) int {
	if !reviewid.Valid(id) {
		return 0
	}
	n, err := strconv.Atoi(id[1:])
	if err != nil {
		return 0
	}
	return n
}
