package autostack

import (
	"context"
	"fmt"
	"strings"

	"github.com/alethi-dev/gitstack/internal/autostack/decompose"
	"github.com/alethi-dev/gitstack/internal/autostack/review"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// postReviewComments posts a description comment and any recorded flag comments
// to each review in the manifest. For each review i:
//   - A description comment is posted first, summarising the unit's title and files.
//   - One comment per flag whose Entry == i is posted after, in slice order.
func postReviewComments(ctx context.Context, rc ReviewClient, repo string, m *manifest.Manifest, cut decompose.Cut, flags []review.Finding) error {
	for i, row := range m.Reviews {
		var unit decompose.Unit
		if i < len(cut.Units) {
			unit = cut.Units[i]
		}

		// Description comment.
		desc := buildDescriptionComment(unit)
		if err := rc.PostReviewComment(ctx, repo, row.ReviewID, desc); err != nil {
			return fmt.Errorf("post description on %s: %w", row.ReviewID, err)
		}

		// Flag comments for this entry, in slice order.
		for _, f := range flags {
			if f.Entry != i {
				continue
			}
			body := buildFlagComment(f)
			if err := rc.PostReviewComment(ctx, repo, row.ReviewID, body); err != nil {
				return fmt.Errorf("post flag on %s: %w", row.ReviewID, err)
			}
		}
	}
	return nil
}

// buildDescriptionComment formats the description comment body for a unit.
func buildDescriptionComment(unit decompose.Unit) string {
	var sb strings.Builder
	sb.WriteString("## ")
	sb.WriteString(unit.Title)
	fmt.Fprintf(&sb, "\n\nIntroduces %d file(s):\n", len(unit.Files))
	for _, f := range unit.Files {
		sb.WriteString("- ")
		sb.WriteString(f)
		sb.WriteString("\n")
	}
	return sb.String()
}

// buildFlagComment formats the body for a single flag finding.
func buildFlagComment(f review.Finding) string {
	if f.File == "" {
		return "**" + f.Category + "**: " + f.Message
	}
	if f.Line == 0 {
		return "**" + f.Category + "** (" + f.File + "): " + f.Message
	}
	return "**" + f.Category + "** (" + f.File + ":" + fmt.Sprintf("%d", f.Line) + "): " + f.Message
}
