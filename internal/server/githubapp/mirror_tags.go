package githubapp

import (
	"context"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// tagConflictPrefix starts the error of a per-ref status row that records a
// tag GitHub and GitStack have at different objects.
const tagConflictPrefix = "tag conflict: "

// TagConflictError is the status row error for tag, which GitHub has at
// github and GitStack keeps at local.
func TagConflictError(tag, github, local string) string {
	return tagConflictPrefix + "GitHub has " + tag + " at " + github + ", GitStack keeps " + local + "; tags never move"
}

// IsTagConflict reports whether a status row error records a tag conflict
// (TagConflictError).
func IsTagConflict(errText string) bool {
	return strings.HasPrefix(errText, tagConflictPrefix)
}

// IsTagRef reports whether ref is a tag, refs/tags/<name>.
func IsTagRef(ref string) bool {
	return strings.HasPrefix(ref, "refs/tags/") && strings.TrimPrefix(ref, "refs/tags/") != ""
}

// TagConflictHint says how to settle a tag conflict on tag.
func TagConflictHint(tag string) string {
	return "GitStack keeps its own " + tag + ". To take GitHub's instead, a repo owner deletes the tag in GitStack and runs `gs repo pull-github --tags`; to keep GitStack's, delete it on GitHub."
}

// RecordTags records what an inbound tag pull saw in the per-ref status
// rows, so `gs repo mirror-status` shows the tags the two sides disagree
// on:
//
//   - TagConflict sets the tag's row to GitHub's object with a
//     TagConflictError. GitStack's tag stays where it is.
//   - TagCreated and TagUpToDate mean GitHub has the tag at the object
//     GitStack now has too: a failing row for it is cleared. No row is
//     added for a tag in sync, so a repo's every tag does not become a row.
//   - TagLocalOnly means GitHub lacks the tag: a conflict row for it is
//     dropped, since there is nothing left to disagree on. Any other row is
//     the outbound mirror's, and stays.
//
// The tip GitHub has becomes the ref's lease base, as RecordInSync does for
// branches, and refs with a push pending or an outcome recorded since mark
// are left to that push.
func (m *Mirror) RecordTags(ctx context.Context, rec registry.Repo, acts []gitserver.TagAction, mark OutcomeMark) {
	if m == nil || m.Repos == nil || len(acts) == 0 {
		return
	}
	if !rec.GitHubLink.Configured() || !rec.GitHubLink.MirrorEnabled {
		return
	}
	ns, name := rec.Namespace, rec.Name
	rows, err := m.Repos.ListGitHubMirrorRefStatus(ctx, ns, name)
	if err != nil {
		log.WarnContext(ctx, "github mirror status read failed", "repo", rec.QualifiedName(), "err", err)
		return
	}
	current := make(map[string]registry.MirrorRefStatus, len(rows))
	for _, st := range rows {
		current[st.Ref] = st
	}
	q := m.queue(ctx, rec)
	q.mu.Lock()
	defer q.mu.Unlock()
	busy := map[string]bool{q.inflight: true}
	for _, p := range q.pending {
		busy[p.update.Ref] = true
	}
	when := m.now().UTC().Format(time.RFC3339)
	for _, a := range acts {
		ref := "refs/tags/" + a.Tag
		if !IsTagRef(ref) || busy[ref] || q.outcomes[ref] != mark[ref] {
			continue
		}
		st, hasRow := current[ref]
		switch a.Action {
		case gitserver.TagConflict:
			q.lastPushed[ref] = a.GitHub
			errText := TagConflictError(a.Tag, a.GitHub, a.Local)
			if hasRow && st.SHA == a.GitHub && st.Error == errText {
				continue
			}
			if err := m.Repos.SetGitHubMirrorRefStatus(ctx, ns, name, ref, a.GitHub, when, errText); err != nil {
				log.WarnContext(ctx, "github mirror ref status update failed", "repo", rec.QualifiedName(), "ref", ref, "err", err)
			}
		case gitserver.TagCreated, gitserver.TagUpToDate:
			if a.GitHub == "" {
				continue
			}
			q.lastPushed[ref] = a.GitHub
			if !hasRow || (st.Error == "" && st.SHA == a.GitHub) {
				continue
			}
			if err := m.Repos.SetGitHubMirrorRefStatus(ctx, ns, name, ref, a.GitHub, when, ""); err != nil {
				log.WarnContext(ctx, "github mirror ref status update failed", "repo", rec.QualifiedName(), "ref", ref, "err", err)
			}
		case gitserver.TagLocalOnly:
			if !hasRow || !IsTagConflict(st.Error) {
				continue
			}
			delete(q.lastPushed, ref)
			if err := m.Repos.DeleteGitHubMirrorRefStatus(ctx, ns, name, ref); err != nil {
				log.WarnContext(ctx, "github mirror ref status delete failed", "repo", rec.QualifiedName(), "ref", ref, "err", err)
			}
		}
	}
}
