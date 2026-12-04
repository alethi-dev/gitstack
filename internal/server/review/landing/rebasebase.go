package landing

import (
	"bytes"
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/revertplan"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// RebaseBase is the commit a rebase-landed review's commits sit on, so
// that base..LandedCommitSHA is everything the land put on the base for
// it. A land records it (LandedBaseSHA); for a review that landed before
// that, it is derived: the landed patchset has N commits, so the candidate
// is the commit N first parents below the landed commit, and it counts
// only when the N commits above it carry the same changes as the
// patchset's, in order (by git patch-id, which ignores the messages a land
// rewrites and the base the commits were replayed onto). A rebase that
// dropped a commit it emptied leaves fewer commits on the base, so they
// no longer match. Two guards keep a match from reaching below the land,
// where a dropped commit's twin (landed by another review, pushed
// directly, or synced from GitHub) would otherwise stand in for it: each
// commit of the run is either the review's own commit unchanged (a land
// that fast-forwarded) or carries this review's Reviewed-on trailer (as a
// land that rewrote the commits gives each one), and every commit of the
// run changes something and differs from the others. A land made without
// the trailer (no public URL configured) is not derivable. It returns
// revertplan.ErrBaseUnknown when the base is neither recorded nor
// derivable. The reverts (server and gs revert, through the review page's
// landed_base_sha) and the review page's Revert ask this; the commit
// lookup and the activity counts use a recorded base and otherwise keep
// their own fallbacks.
func RebaseBase(ctx context.Context, bare string, rev *store.Review) (string, error) {
	if rev.LandedBaseSHA != "" {
		return rev.LandedBaseSHA, nil
	}
	if rev.Status != store.StatusLanded || rev.LandedMergeKind != store.MergeKindRebase ||
		!store.ValidSHA(rev.LandedCommitSHA) || len(rev.Patchsets) == 0 {
		return "", revertplan.ErrBaseUnknown
	}
	own := rev.Patchsets[len(rev.Patchsets)-1].CommitSHAs
	if len(own) == 0 {
		return "", revertplan.ErrBaseUnknown
	}
	landed, base, err := firstParentRun(ctx, bare, rev.LandedCommitSHA, len(own))
	if err != nil {
		return "", err
	}
	ids, err := patchIDs(ctx, bare, append(append([]string(nil), landed...), own...))
	if err != nil {
		return "", err
	}
	seen := make(map[string]bool, len(landed))
	var rewritten []string
	for i := range own {
		id := ids[landed[i]]
		if id == "" || seen[id] || id != ids[own[i]] {
			return "", revertplan.ErrBaseUnknown
		}
		seen[id] = true
		if landed[i] != own[i] {
			rewritten = append(rewritten, landed[i])
		}
	}
	if len(rewritten) > 0 {
		values, err := reviewedOnValues(ctx, bare, rewritten)
		if err != nil {
			return "", err
		}
		for _, sha := range rewritten {
			if !namesReview(values[sha], rev) {
				return "", revertplan.ErrBaseUnknown
			}
		}
	}
	return base, nil
}

// reviewedOnValues maps each commit to the values of its Reviewed-on
// trailers, as git parses the message's trailer block.
func reviewedOnValues(ctx context.Context, bare string, shas []string) (map[string][]string, error) {
	args := append([]string{"log", "--no-walk=unsorted",
		"--format=%H%x00%(trailers:key=" + ReviewedOnKey + ",valueonly,separator=%x00)%x01"}, shas...)
	args = append(args, "--")
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git log trailers: %w", err)
	}
	values := make(map[string][]string, len(shas))
	for _, rec := range strings.Split(string(out), "\x01") {
		f := strings.Split(strings.TrimLeft(rec, "\n"), "\x00")
		if len(f) == 0 || f[0] == "" {
			continue
		}
		for _, v := range f[1:] {
			if v = strings.TrimSpace(v); v != "" {
				values[f[0]] = append(values[f[0]], v)
			}
		}
	}
	return values, nil
}

// namesReview reports whether one of the Reviewed-on values is rev's URL as
// a land writes it: <public URL>/<namespace>/<name>/reviews/<review id>.
// The public URL is the app's to know, so only the path is compared, and
// it must end at the review id (R1 never matches R10). Any repo name in
// rev's namespace matches: a repo renamed since the land (renames stay in
// the namespace) has the old name in its trailers, and the commits were
// matched to the review by id already.
func namesReview(values []string, rev *store.Review) bool {
	ns, name, ok := strings.Cut(rev.Repo, "/")
	if !ok || ns == "" || name == "" || rev.ReviewID == "" {
		return false
	}
	for _, v := range values {
		u, err := url.Parse(v)
		if err != nil || u.RawQuery != "" || u.Fragment != "" {
			continue
		}
		seg := strings.Split(u.EscapedPath(), "/")
		n := len(seg)
		if n >= 5 && seg[n-1] == rev.ReviewID && seg[n-2] == "reviews" && seg[n-3] != "" && seg[n-4] == url.PathEscape(ns) {
			return true
		}
	}
	return false
}

// firstParentRun walks n first parents down from top: the n commits,
// oldest first, and the commit below them; revertplan.ErrBaseUnknown when
// the walk meets a merge commit or runs out of history first.
func firstParentRun(ctx context.Context, bare, top string, n int) (commits []string, base string, err error) {
	out, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare},
		"log", "--first-parent", "--format=%H %P", "--max-count="+strconv.Itoa(n), top, "--").Output()
	if err != nil {
		return nil, "", fmt.Errorf("git log %s: %w", top, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != n {
		return nil, "", revertplan.ErrBaseUnknown
	}
	commits = make([]string, n)
	for i, line := range lines {
		f := strings.Fields(line)
		if len(f) != 2 {
			return nil, "", revertplan.ErrBaseUnknown // a root or a merge
		}
		commits[n-1-i] = f[0]
		base = f[1]
	}
	return commits, base, nil
}

// patchIDs maps each commit to its stable patch-id; a commit that changes
// nothing has none and maps to "".
func patchIDs(ctx context.Context, bare string, shas []string) (map[string]string, error) {
	args := append([]string{"log", "--no-walk=unsorted", "--no-color", "--no-ext-diff", "--no-textconv",
		"--format=commit %H", "-p"}, shas...)
	args = append(args, "--")
	diffs, err := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git log -p: %w", err)
	}
	cmd := gitcmd.Command(ctx, gitcmd.Options{GitDir: bare}, "patch-id", "--stable")
	cmd.Stdin = bytes.NewReader(diffs)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git patch-id: %w", err)
	}
	ids := make(map[string]string, len(shas))
	for _, line := range strings.Split(string(out), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			ids[f[1]] = f[0]
		}
	}
	return ids, nil
}
