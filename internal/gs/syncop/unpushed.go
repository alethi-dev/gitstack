package syncop

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gs/repostate"
	"github.com/alethi-dev/gitstack/internal/gs/reviewclient"
	"github.com/alethi-dev/gitstack/internal/manifest"
)

// editRefusal is the error sync returns instead of dropping the edit e
// (see repostate.UnpushedStackEdit).
func editRefusal(e repostate.StackEdit) error {
	why := "syncing would drop it"
	if !e.ServerUnchanged {
		why = "the server's stack changed since your last push, so syncing would drop it"
	}
	return repostate.RecoveryErr(
		fmt.Sprintf("your stack has a change the server has not seen (%s); %s", e.Change, why),
		"gs sync --discard-local-edits   (adopt the server's stack and drop that change; redo it after)",
	)
}

// editDiscardNote tells the user what --discard-local-edits dropped, and
// what became of each review the dropped change had carved (see
// retireDroppedCarves).
func editDiscardNote(e repostate.StackEdit, carves []string) string {
	if e.Change == "" {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "dropped a stack change the server had not seen (%s)\n", e.Change)
	for _, line := range carves {
		b.WriteString(line)
	}
	return b.String()
}

// droppedCarveReason is the abandon reason sync records on a dropped carve.
const droppedCarveReason = "gs sync --discard-local-edits dropped the change that carved it; it was never pushed"

// retireDroppedCarves abandons each review only the dropped edit e added
// that the server still holds open with no patchset: the clone carved it,
// its push never happened, and with the edit gone nothing ever will push it
// (issue #302). It returns one line per such review: abandoned, or, when
// the abandon cannot be made, how to retire it by hand. A review the server
// lists in its stack, one with a patchset, and one the local manifest
// still lists after the sync (a heal kept the local stack for the next
// push) are left alone.
func retireDroppedCarves(ctx context.Context, e repostate.StackEdit, server, local *manifest.Manifest, reviews branchReviewsFunc, abandon func(context.Context, string, string) error) []string {
	if e.Change == "" || len(e.Added) == 0 {
		return nil
	}
	var serverIDs, localIDs []string
	if server != nil {
		serverIDs = repostate.RowIDs(server)
	}
	if local != nil {
		localIDs = repostate.RowIDs(local)
	}
	var summaries []reviewclient.ReviewSummary
	if reviews != nil {
		summaries, _ = reviews(ctx)
	}
	var lines []string
	for _, id := range e.Added {
		if slices.Contains(serverIDs, id) || slices.Contains(localIDs, id) {
			continue
		}
		i := slices.IndexFunc(summaries, func(r reviewclient.ReviewSummary) bool { return r.ReviewID == id })
		if i >= 0 && (summaries[i].Status != "open" || len(summaries[i].Patchsets) > 0) {
			continue
		}
		if i >= 0 && abandon != nil {
			if err := abandon(ctx, id, droppedCarveReason); err == nil {
				lines = append(lines, fmt.Sprintf("abandoned %s (it was never pushed, so it held no commits)\n", id))
				continue
			}
		}
		lines = append(lines, fmt.Sprintf("%s stays open on the server with no commits; retire it with gs review abandon %s\n", id, id))
	}
	return lines
}
