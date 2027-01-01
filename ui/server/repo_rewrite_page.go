package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/aggregate"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
	"github.com/alethi-dev/gitstack/ui/views"
)

const (
	rewriteFilesShown    = 50 // files in the viewer
	rewriteCommitsShown  = 8  // commits listed at first, over all branches
	rewriteBranchesShown = 3  // branches listed at first
	rewriteCommitsMore   = 50 // commits a "Show more" adds
	rewriteNamesShown    = 5  // names in a notice

	rewritePollFast = "2s"
	rewritePollSlow = "10s" // while it waits for a retry or a person
)

// rewriteAdmin admits a repo admin, whenever they signed in.
func (s *Server) rewriteAdmin(w http.ResponseWriter, r *http.Request) (*registry.Repo, bool) {
	w.Header().Set("Cache-Control", "no-store")
	rec, _, ok := s.repoAccessManager(w, r)
	if ok && s.opts.Rewrites == nil {
		s.renderNotFound(w, r)
		return nil, false
	}
	return rec, ok
}

// repoRewrite is the request's rewrite, nil after it answered.
func (s *Server) repoRewrite(w http.ResponseWriter, r *http.Request, rec *registry.Repo) *gitserver.Rewrite {
	rw, err := s.opts.Rewrites.GetRewrite(r.Context(), rec.RepoID(), chi.URLParam(r, "id"))
	if rewriteGone(err) {
		s.renderNotFound(w, r)
		return nil
	}
	if err != nil {
		s.serverError(w, r, "read the history rewrite", err)
		return nil
	}
	return &rw
}

// rewriteGone reports that a rewrite is not there, or no longer waits.
func rewriteGone(err error) bool {
	var refused *gitserver.RewriteRefusal
	return errors.As(err, &refused) && refused.Code == gitserver.RewriteNotFound
}

func rewriteWaits(rw *gitserver.Rewrite, now time.Time) bool {
	return rw.State == gitserver.RewriteVerified && !rewriteExpired(*rw, now)
}

// handleRepoRewrite serves GET /{ns}/{name}/settings/rewrites/{id}. While
// the rewrite waits the page shows what it removes, so it takes a recent
// sign-in, as starting it does.
func (s *Server) handleRepoRewrite(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.rewriteAdmin(w, r)
	if !ok {
		return
	}
	rw := s.repoRewrite(w, r, rec)
	if rw == nil {
		return
	}
	now := time.Now()
	waiting := rewriteWaits(rw, now)
	if waiting {
		if _, _, _, ok := s.rewriteOwner(w, r, rewritePage(r)); !ok {
			return
		}
	}
	viewer, csrf, _ := s.currentUser(r)
	d := views.RepoRewriteData{Namespace: rec.Namespace, Name: rec.Name, CSRF: csrf, Base: repoRewritePath(rec, rw.ID), Progress: s.rewriteProgress(r.Context(), rec, rw, now)}
	if waiting {
		files, err := s.rewriteFiles(r.Context(), rec, rw)
		if err != nil {
			s.serverError(w, r, "read the files a history rewrite changes", err)
			return
		}
		d.Files = files
		d.DiffViewerSrc, d.BootstrapSrc = s.widgetSrc("diff-viewer"), s.bootstrapSrc()
		d.ModulePreloads = s.modulePreloads(d.BootstrapSrc, d.DiffViewerSrc)
		if len(rw.Moved) == 0 {
			d.Confirm = &views.RepoRewriteConfirm{Expires: settingsDate(rw.CreatedAt.Add(gitserver.RewriteWait), now), Loses: rewriteLoses(rw.Report),
				NeedReason: !ownsRepo(viewer, rec), Deletes: s.opts.StorageDeletes}
		}
	}
	commits, err := s.rewriteCommits(r.Context(), rec, rw, waiting)
	if err != nil {
		s.serverError(w, r, "read the commits of a history rewrite", err)
		return
	}
	d.Commits = commits
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoRewritePage(d).Render(r.Context(), w)
}

// handleRepoRewriteStatus serves GET .../settings/rewrites/{id}/status, the
// progress region asking for itself: 204 while it reads as it did at v.
func (s *Server) handleRepoRewriteStatus(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.rewriteAdmin(w, r)
	if !ok {
		return
	}
	rw := s.repoRewrite(w, r, rec)
	if rw == nil {
		return
	}
	p := s.rewriteProgress(r.Context(), rec, rw, time.Now())
	if p.URL != "" && strings.HasSuffix(p.URL, "?v="+r.URL.Query().Get("v")) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = views.RepoRewriteProgressFragment(p).Render(r.Context(), w)
}

// handleRepoRewriteCommits serves GET .../settings/rewrites/{id}/commits:
// with ref and skip the next commits of one branch, with old and new how
// one commit changes.
func (s *Server) handleRepoRewriteCommits(w http.ResponseWriter, r *http.Request) {
	rec, ok := s.rewriteAdmin(w, r)
	if !ok {
		return
	}
	rw := s.repoRewrite(w, r, rec)
	if rw == nil {
		return
	}
	waiting := rewriteWaits(rw, time.Now())
	if waiting {
		if _, _, _, ok := s.rewriteOwner(w, r, rewritePage(r)); !ok {
			return
		}
	}
	q := r.URL.Query()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if old := q.Get("old"); old != "" {
		s.rewriteCommitDiff(w, r, rec, rw, old, q.Get("new"))
		return
	}
	ref := q.Get("ref")
	skip, err := strconv.Atoi(q.Get("skip"))
	if ref == "" || err != nil || skip < 0 {
		http.Error(w, "ref and skip are required", http.StatusBadRequest)
		return
	}
	list, err := s.opts.Rewrites.RewriteCommits(r.Context(), gitserver.RewriteCommitsRequest{Repo: rec.RepoID(), ID: rw.ID, Ref: ref, Skip: skip, Limit: rewriteCommitsMore})
	if err != nil {
		s.serverError(w, r, "read the commits of a history rewrite", err)
		return
	}
	if len(list) == 0 {
		return
	}
	b := rewriteBranch(r.Context(), rec, rw, list[0], skip, waiting)
	_ = views.RepoRewriteCommitRows(b.Rows, b.More, waiting).Render(r.Context(), w)
}

// rewriteCommitDiff answers an opened commit with what changes in it.
func (s *Server) rewriteCommitDiff(w http.ResponseWriter, r *http.Request, rec *registry.Repo, rw *gitserver.Rewrite, old, to string) {
	say := func(msg string) {
		_ = views.RepoRewriteCommitDiff("", "", views.DiffViewerProps{}, msg).Render(r.Context(), w)
	}
	if !store.ValidSHA(old) || !store.ValidSHA(to) {
		http.Error(w, "old and new are commit ids", http.StatusBadRequest)
		return
	}
	rows, err := computeFileList(r.Context(), rewriteDiffs{s.diffs(), rw.ID}, rec.RepoID(), old, to, "", nil)
	switch {
	case rewriteGone(err):
		say("This rewrite no longer waits. Reload the page.")
	case err != nil:
		log.ErrorContext(r.Context(), "ui history rewrite", "op", "diff a commit", "repo", rec.QualifiedName(), "err", err)
		say("This commit could not be read. Reload the page to try again.")
	case len(rows) == 0:
		say("Same files")
	default:
		q := url.Values{"old": {old}, "new": {to}}
		_ = views.RepoRewriteCommitDiff("rewrite-"+old, s.widgetSrc("diff-viewer"), rewriteViewer(rec, diffViewerFiles(rows), rw.ID, q), "").Render(r.Context(), w)
	}
}

// handleRepoRewriteDiff serves GET .../settings/rewrites/{id}/diff?file=,
// one file's diff for the viewer: between old and new, or without them at
// the newest commit it changes in.
func (s *Server) handleRepoRewriteDiff(w http.ResponseWriter, r *http.Request) {
	rec, _, _, ok := s.rewriteOwner(w, r, rewritePage(r))
	if !ok {
		return
	}
	id, q := chi.URLParam(r, "id"), r.URL.Query()
	file, old, to := q.Get("file"), q.Get("old"), q.Get("new")
	fail := func(status int, msg string) { writeDiffError(w, status, msg) }
	if old == "" && to == "" {
		files, err := s.opts.Rewrites.RewriteFiles(r.Context(), rec.RepoID(), id, rewriteFilesShown)
		if err != nil && !rewriteGone(err) {
			log.ErrorContext(r.Context(), "ui history rewrite", "op", "find a file", "repo", rec.QualifiedName(), "err", err)
			fail(http.StatusInternalServerError, "the file could not be read")
			return
		}
		for _, f := range files {
			if f.Path == file {
				old, to = f.Old, f.New
			}
		}
	}
	if !store.ValidSHA(old) || !store.ValidSHA(to) {
		fail(http.StatusNotFound, "the file is not part of this rewrite")
		return
	}
	fd, err := ComputeFileDiff(r.Context(), rewriteDiffs{s.diffs(), id}, rec.RepoID(), old, to, "", "", file)
	switch {
	case errors.Is(err, ErrFileNotInDiff), rewriteGone(err):
		fail(http.StatusNotFound, "the file is not part of this rewrite")
		return
	case err != nil:
		log.ErrorContext(r.Context(), "ui history rewrite", "op", "diff a file", "repo", rec.QualifiedName(), "err", err)
		fail(http.StatusInternalServerError, "the file could not be read")
		return
	}
	// The viewer reads more lines, images and previews from the repo, which
	// does not have the new commits yet.
	fd.NewBlobLines, fd.Image, fd.BaseSHA, fd.TipSHA = 0, false, "", ""
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(fd)
}

func writeDiffError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": "diff_failed", "message": msg}})
}

// rewriteDiffs reads the diffs of the waiting rewrite id, whose new commits
// the repo does not have yet.
type rewriteDiffs struct {
	gitserver.Diffs
	id string
}

func (d rewriteDiffs) FileList(ctx context.Context, repo gitserver.RepoID, rng gitserver.DiffRange) (gitserver.FileList, error) {
	rng.Rewrite = d.id
	return d.Diffs.FileList(ctx, repo, rng)
}

func (d rewriteDiffs) FileDiff(ctx context.Context, req gitserver.FileDiffRequest, w io.Writer) (gitserver.FileDiffInfo, error) {
	req.Range.Rewrite = d.id
	return d.Diffs.FileDiff(ctx, req, w)
}

func (d rewriteDiffs) DiffBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	req.Rewrite = d.id
	return d.Diffs.DiffBlob(ctx, req)
}

func rewriteViewer(rec *registry.Repo, files []views.DiffViewerFile, id string, q url.Values) views.DiffViewerProps {
	u := repoRewritePath(rec, id) + "/diff"
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	return views.DiffViewerProps{ReviewID: "commit", Repo: rec.QualifiedName(), Base: "parent", Files: files,
		Comments: []aggregate.Comment{}, CommentsDisabled: true, DiffUrl: u}
}

// rewriteFiles is the Files section, nil for a rewrite that changes none.
func (s *Server) rewriteFiles(ctx context.Context, rec *registry.Repo, rw *gitserver.Rewrite) (*views.RepoRewriteFiles, error) {
	if rw.Report.FileCount == 0 {
		return nil, nil
	}
	list, err := s.opts.Rewrites.RewriteFiles(ctx, rec.RepoID(), rw.ID, rewriteFilesShown)
	if err != nil {
		return nil, err
	}
	changes := make([]gitserver.FileChange, len(list))
	for i, f := range list {
		changes[i] = f.FileChange
	}
	out := &views.RepoRewriteFiles{Count: rw.Report.FileCount, Listed: len(list), Viewer: rewriteViewer(rec, diffViewerFiles(fileListRows(changes)), rw.ID, nil)}
	var now []string
	for _, ref := range rw.Report.Refs {
		if name, ok := strings.CutPrefix(ref.Name, "refs/heads/"); ok && !ref.SameFiles {
			now = append(now, name)
		}
	}
	switch len(now) {
	case 0:
	case 1:
		out.Current = "Changes the current files on " + now[0] + " too"
	default:
		out.Current = "Changes the current files on " + strconv.Itoa(len(now)) + " branches too"
	}
	return out, nil
}

// rewriteCommits is the Commits section, nil for a rewrite that did not
// happen.
func (s *Server) rewriteCommits(ctx context.Context, rec *registry.Repo, rw *gitserver.Rewrite, waiting bool) (*views.RepoRewriteCommits, error) {
	if !waiting && rw.State != gitserver.RewriteSwitched && rw.State != gitserver.RewriteDone {
		return nil, nil
	}
	list, err := s.opts.Rewrites.RewriteCommits(ctx, gitserver.RewriteCommitsRequest{Repo: rec.RepoID(), ID: rw.ID, Limit: rewriteCommitsShown})
	if err != nil || len(list) == 0 {
		return nil, err
	}
	out := &views.RepoRewriteCommits{Base: repoRewritePath(rec, rw.ID), Count: groupedCount(rw.Report.Rewritten) + " of " + groupedCount(rw.Report.Commits), Open: waiting}
	if n := len(rw.Report.Lost); n > 0 {
		out.Lost = strconv.Itoa(n) + " old " + pluralWord(n, "patch loses its diff", "patches lose their diff")
	}
	for i, b := range list {
		v := rewriteBranch(ctx, rec, rw, b, 0, waiting)
		if i < rewriteBranchesShown {
			out.Shown = append(out.Shown, v)
		} else {
			out.Further = append(out.Further, v)
		}
	}
	return out, nil
}

// rewriteBranch is b, whose commits are the ones after the first skip.
func rewriteBranch(ctx context.Context, rec *registry.Repo, rw *gitserver.Rewrite, b gitserver.RewrittenBranch, skip int, waiting bool) views.RepoRewriteBranch {
	home := "/" + rec.Namespace + "/" + rec.Name
	page := repoRewritePath(rec, rw.ID) + "/commits?"
	v := views.RepoRewriteBranch{Ref: b.Ref, Label: rewriteRefLabel(ctx, b.Ref)}
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if name, ok := strings.CutPrefix(b.Ref, prefix); ok {
			v.URL, v.Tag = home+"/tree/"+url.PathEscape(name)+"/", prefix == "refs/tags/"
		}
	}
	for _, c := range b.Commits {
		row := views.RepoRewriteCommit{Old: c.Old, New: c.New, URL: home + "/commit/" + c.New, Title: c.Title, ReviewID: c.ReviewID, ReviewURL: home + "/reviews/" + c.ReviewID}
		if waiting {
			row.URL, row.DiffURL = home+"/commit/"+c.Old, page+url.Values{"old": {c.Old}, "new": {c.New}}.Encode()
		}
		v.Rows = append(v.Rows, row)
	}
	next := skip + len(b.Commits)
	if left := b.Total - next; left > 0 {
		v.More = views.RepoRewriteMore{Label: rewriteMoreLabel(min(left, rewriteCommitsMore), next == 0), URL: page + url.Values{"ref": {b.Ref}, "skip": {strconv.Itoa(next)}}.Encode()}
	}
	return v
}

func rewriteMoreLabel(n int, first bool) string {
	if first {
		return "Show " + countLabel(n, "commit")
	}
	return "Show " + strconv.Itoa(n) + " more"
}

func rewriteRefLabel(ctx context.Context, ref string) string {
	if ref == gitserver.RewrittenInReviews {
		return "Only in reviews"
	}
	for _, prefix := range []string{"refs/heads/", "refs/tags/"} {
		if name, ok := strings.CutPrefix(ref, prefix); ok {
			return name
		}
	}
	if lane, ok := strings.CutPrefix(ref, "refs/lanes/"); ok {
		return views.StackLabel(ctx, "@"+lane)
	}
	return ref
}

// rewriteLoses is what the commits lose besides the content.
func rewriteLoses(r gitserver.RewriteReport) string {
	var out []string
	for _, l := range []struct {
		n         int
		one, many string
	}{
		{r.Unsigned, "commit loses its signature.", "commits lose their signature."},
		{r.Authors, "commit gets another author or committer.", "commits get another author or committer."},
		{r.Dates, "commit gets another date.", "commits get another date."},
	} {
		if l.n > 0 {
			out = append(out, groupedCount(l.n)+" "+pluralWord(l.n, l.one, l.many))
		}
	}
	return strings.Join(out, " ")
}

// groupedCount is n with its thousands apart: "12,840".
func groupedCount(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// rewriteProgress is how far rw got, in the words of its page.
func (s *Server) rewriteProgress(ctx context.Context, rec *registry.Repo, rw *gitserver.Rewrite, now time.Time) views.RepoRewriteProgress {
	p := views.RepoRewriteProgress{Title: rewriteTitle(rw)}
	base := repoRewritePath(rec, rw.ID)
	switch {
	case rewriteWaits(rw, now):
		p.Mark, p.Line = views.RewriteMarkYou, "Nothing has changed yet"
		you, next := views.RepoRewriteStep{Mark: views.RewriteMarkYou, Status: "Waiting for you"}, views.RepoRewriteStep{Mark: views.RewriteMarkAuto, Status: "Automatic"}
		if len(rw.Moved) > 0 {
			p.Mark, p.Line = views.RewriteMarkWarn, rewriteMoved(ctx, rw.Moved)
			you = views.RepoRewriteStep{Mark: views.RewriteMarkAuto, Status: "Not started"}
			next = you
			p.Notices = []views.RepoRewriteNotice{{Key: "moved", Tone: views.ToneAmber, Text: "Discard this, then prepare it again.",
				Actions: []views.RepoRewriteAction{{Label: "Discard", Href: base + "/cancel", Post: true}}, Commands: []string{"gs repo rewrite-history remove"}}}
		} else {
			p.Notices = rewriteWarnings(rw.Report)
		}
		p.Steps = rewriteSteps(you, next, next, rw.Report.GitHub != nil)
	case rw.State == gitserver.RewriteUndone:
		at := settingsDate(rw.UndoneAt, now)
		p.Mark, p.Line, p.LineTitle = views.RewriteMarkUndo, "Undone "+at.Text+rewriteByline(s.handleFor(ctx, rw.UndoneBy))+". The old content is back.", at.Title
	case rw.State == gitserver.RewriteVerified:
		p.Mark, p.Line = views.RewriteMarkClose, "Expired. Nothing changed."
	case rw.State == gitserver.RewriteCancelled:
		p.Mark, p.Line = views.RewriteMarkClose, "Discarded. Nothing changed."
	default:
		rewriteRunning(&p, rec, rw, base)
	}
	if rw.State == gitserver.RewriteDone {
		p.Todos = s.rewriteTodos(rec, rw)
	}
	if p.URL != "" {
		// The region asks again with the key of what it shows.
		body, _ := json.Marshal(p)
		sum := sha256.Sum256(body)
		p.URL += "?v=" + hex.EncodeToString(sum[:8])
	}
	return p
}

func rewriteByline(handle string) string {
	if handle == "" {
		return ""
	}
	return " by " + handle
}

func rewriteTitle(rw *gitserver.Rewrite) string {
	files, done := rw.Report.FileCount, rw.State == gitserver.RewriteDone
	switch {
	case files == 0 && done:
		return "Rewrote " + countLabel(rw.Report.Rewritten, "commit")
	case files == 0:
		return "Rewrite " + countLabel(rw.Report.Rewritten, "commit")
	case done:
		return "Removed content from " + countLabel(files, "file")
	default:
		return "Remove content from " + countLabel(files, "file")
	}
}

func rewriteSteps(confirm, app, github views.RepoRewriteStep, mirrored bool) []views.RepoRewriteStep {
	confirm.Key, confirm.Label = "confirm", "Confirm"
	app.Key, app.Label = "gitstack", "Update GitStack"
	github.Key, github.Label = "github", "Push to GitHub"
	if !mirrored {
		return []views.RepoRewriteStep{confirm, app}
	}
	return []views.RepoRewriteStep{confirm, app, github}
}

// rewriteMoved names the branches and tags that changed since the rewrite
// was made. A push to a stack also moves refs of its own, which count as its
// branch.
func rewriteMoved(ctx context.Context, refs []string) string {
	var names []string
	for _, ref := range refs {
		if branch, ok := strings.CutPrefix(ref, "refs/gitstack/branches/"); ok {
			ref = "refs/heads/" + strings.TrimSuffix(branch, "/manifest")
		}
		if name := rewriteRefLabel(ctx, ref); name != ref && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	what := "The repo"
	if len(names) > 0 {
		what = names[0]
	}
	if n := len(names) - 1; n > 0 {
		what += " and " + strconv.Itoa(n) + " more"
	}
	return what + " changed after this was prepared"
}

// rewriteWarnings is what will get in the way on GitHub, and what is lost.
func rewriteWarnings(r gitserver.RewriteReport) []views.RepoRewriteNotice {
	var out []views.RepoRewriteNotice
	if gh := r.GitHub; gh != nil {
		if rules := rewriteRules(gh); len(rules) > 0 {
			out = append(out, views.RepoRewriteNotice{Key: "rules", Tone: views.ToneAmber, Text: "GitHub will refuse the push.", Items: rules,
				Actions: []views.RepoRewriteAction{rewriteRulesLink(gh.Repo, "")}})
		}
		if n := len(gh.Ahead); n > 0 {
			out = append(out, views.RepoRewriteNotice{Key: "ahead", Tone: views.ToneAmber, Text: pluralWord(n, "A branch", "Some branches") + " on GitHub " + pluralWord(n, "has", "have") + " newer commits.",
				Items: gh.Ahead[:min(n, rewriteNamesShown)], More: max(0, n-rewriteNamesShown), Actions: []views.RepoRewriteAction{rewriteAheadLink(gh.Repo, gh.Ahead, "")}})
		}
		if gh.Error != "" {
			out = append(out, views.RepoRewriteNotice{Key: "github", Tone: views.ToneAmber, Text: "GitHub could not be checked.", Items: []string{gh.Error}})
		}
	}
	if n := len(r.LeftBehind); n > 0 {
		out = append(out, views.RepoRewriteNotice{Key: "dropped", Tone: views.ToneAmber, Text: pluralWord(n, "This ref is", "These refs are") + " dropped.",
			Items: r.LeftBehind[:min(n, rewriteNamesShown)], More: max(0, n-rewriteNamesShown)})
	}
	return out
}

// rewriteRules are GitHub's reasons to refuse, each once.
func rewriteRules(gh *gitserver.RewriteGitHub) []string {
	var out []string
	for _, b := range gh.Branches {
		for _, why := range strings.Split(gh.Rules[b], "; ") {
			if why = strings.TrimSpace(why); why != "" && !slices.Contains(out, sentence(why)) {
				out = append(out, sentence(why))
			}
		}
	}
	return out[:min(len(out), rewriteNamesShown)]
}

func rewriteRulesLink(repo, kind string) views.RepoRewriteAction {
	return views.RepoRewriteAction{Label: "Open GitHub rules", Kind: kind, Href: "https://github.com/" + repo + "/settings/rules", GitHub: true}
}

func rewriteAheadLink(repo string, branches []string, kind string) views.RepoRewriteAction {
	if len(branches) == 1 {
		return views.RepoRewriteAction{Label: "See the commits", Kind: kind, Href: "https://github.com/" + repo + "/commits/" + escapePath(branches[0]), GitHub: true}
	}
	return views.RepoRewriteAction{Label: "See the branches", Kind: kind, Href: "https://github.com/" + repo + "/branches", GitHub: true}
}

// rewriteRunning fills in p for a rewrite, or the undo of one, that started.
func rewriteRunning(p *views.RepoRewriteProgress, rec *registry.Repo, rw *gitserver.Rewrite, base string) {
	gh := rw.Steps[gitserver.RewriteStepGitHub]
	refusal := rewriteStepError(gitserver.RewriteStepGitHub, gh)
	if gh.Code == gitserver.RewriteGitHubPushing {
		refusal = "" // it says that the pushes go on
	}
	undoing, done := rw.State == gitserver.RewriteUndoing, rw.State == gitserver.RewriteDone
	mirrored := gh.Code != gitserver.RewriteGitHubNone && (rw.Report.GitHub != nil || gh.Code != "" || gh.Error != "")
	var failed string // of GitStack's own steps
	running := false
	for _, name := range []string{gitserver.RewriteStepMarker, gitserver.RewriteStepApp, gitserver.RewriteStepFiles} {
		st := rw.Steps[name]
		switch {
		case done || st.Finished():
		case st.Error != "":
			failed = rewriteStepError(name, st)
		case name != gitserver.RewriteStepFiles || gh.Finished():
			running = true // the files wait for GitHub, which is not GitStack at work
		}
	}
	retry := views.RepoRewriteAction{Label: "Try again", Href: base + "/retry", Post: true}
	status := func(m views.RepoRewriteMark, text string) views.RepoRewriteStep {
		return views.RepoRewriteStep{Mark: m, Status: text}
	}
	finished := status(views.RewriteMarkDone, "Done")
	app, github := finished, finished
	still, updating := "Still on GitHub.", "Updating GitStack"
	if undoing {
		still, updating = "GitHub does not have the old history yet.", "Bringing the old history back"
	}
	if !done {
		p.URL, p.Poll = base+"/status", rewritePollFast
	}
	if gh.SkippedBy != "" {
		github = status(views.RewriteMarkAuto, "Skipped")
	}
	switch {
	case failed != "":
		app = status(views.RewriteMarkBad, "Failed")
	case running:
		app = status(views.RewriteMarkRun, "Running")
	}
	if !done && !gh.Finished() {
		switch {
		case refusal != "" || gh.Code == gitserver.RewriteGitHubAhead:
			github = status(views.RewriteMarkBad, "Failed")
		case failed != "" || running:
			github = status(views.RewriteMarkAuto, "Automatic")
		default:
			github = status(views.RewriteMarkRun, "Running")
		}
	}
	p.Steps = rewriteSteps(finished, app, github, mirrored)
	if undoing {
		p.Steps = p.Steps[1:]
	}
	repo := ""
	if rw.Report.GitHub != nil {
		repo = rw.Report.GitHub.Repo
	}
	switch {
	case failed != "":
		p.Mark, p.Line, p.Poll = views.RewriteMarkBad, updating+" failed", rewritePollSlow
		p.Notices = []views.RepoRewriteNotice{{Key: "failed", Tone: views.ToneRed, Text: "Trying again on its own.", Items: []string{failed}, Actions: []views.RepoRewriteAction{retry}}}
	case running:
		p.Mark, p.Line = views.RewriteMarkRun, updating
	case done && mirrored && gh.SkippedBy == "":
		p.Mark, p.Line = views.RewriteMarkDone, "GitStack and GitHub have the new history"
	case done && mirrored:
		p.Mark, p.Line = views.RewriteMarkWarn, "GitStack has the new history. GitHub was skipped."
	case done:
		p.Mark, p.Line = views.RewriteMarkDone, "GitStack has the new history"
	case gh.Code == gitserver.RewriteGitHubAhead:
		p.Mark, p.Line, p.Poll = views.RewriteMarkBad, still+" It has newer commits.", rewritePollSlow
		n := views.RepoRewriteNotice{Key: "ahead", Tone: views.ToneRed, Text: "Copy what you need, then overwrite them. Landing is paused.", Actions: []views.RepoRewriteAction{retry}}
		if repo != "" {
			n.Actions = append(n.Actions, rewriteAheadLink(repo, gh.Branches, "primary"))
		}
		for _, b := range gh.Branches[:min(len(gh.Branches), rewriteNamesShown)] {
			n.Commands = append(n.Commands, fmt.Sprintf("gs repo resync-github --force %s %s", b, rec.QualifiedName()))
		}
		n.More = max(0, len(gh.Branches)-rewriteNamesShown)
		p.Notices = []views.RepoRewriteNotice{n}
	case githubapp.IsProtectedBranchRejection(refusal):
		p.Mark, p.Line, p.Poll = views.RewriteMarkBad, still+" The push was refused.", rewritePollSlow
		n := views.RepoRewriteNotice{Key: "blocked", Tone: views.ToneRed, Text: "A GitHub rule blocks it. Landing is paused.", Actions: []views.RepoRewriteAction{retry}}
		if repo != "" {
			n.Items, n.Actions = rewriteRules(rw.Report.GitHub), append(n.Actions, rewriteRulesLink(repo, "primary"))
		}
		if len(n.Items) == 0 {
			n.Items = []string{refusal}
		}
		p.Notices = []views.RepoRewriteNotice{n}
	case refusal != "":
		p.Mark, p.Line, p.Poll = views.RewriteMarkBad, still+" The push failed.", rewritePollSlow
		p.Notices = []views.RepoRewriteNotice{{Key: "push", Tone: views.ToneRed, Text: "Trying again on its own. Landing is paused.", Items: []string{refusal}, Actions: []views.RepoRewriteAction{retry}}}
	default:
		p.Mark, p.Line = views.RewriteMarkRun, "Pushing to GitHub"
	}
}

// rewriteStepError is why a step failed, without its name.
func rewriteStepError(name string, st gitserver.RewriteStep) string {
	return strings.TrimPrefix(st.Error, "step "+name+": ")
}

const gitHubSupportDoc = "https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/removing-sensitive-data-from-a-repository"

const storageDeletesDoc = "https://gitstack.sh/docs/self-host-configuration"

// rewriteTodos is what the rewrite leaves to people.
func (s *Server) rewriteTodos(rec *registry.Repo, rw *gitserver.Rewrite) []views.RepoRewriteTodo {
	out := []views.RepoRewriteTodo{{Key: "clones", Text: "Replace old clones", Command: "gs clone " + rec.QualifiedName()}}
	if gh := rw.Report.GitHub; gh != nil {
		out = append(out, views.RepoRewriteTodo{Key: "github", Text: "Ask GitHub to clear the old commits",
			Action: &views.RepoRewriteAction{Label: "How to ask", Kind: "secondary", Href: gitHubSupportDoc, GitHub: true}})
		if n := len(gh.Unknown); n > 0 {
			out = append(out, views.RepoRewriteTodo{Key: "branches", Text: "Check " + strconv.Itoa(n) + " " + pluralWord(n, "branch", "branches") + " only GitHub has",
				Action: &views.RepoRewriteAction{Label: "See the branches", Kind: "secondary", Href: "https://github.com/" + gh.Repo + "/branches", GitHub: true}})
		}
	}
	var reviews []views.RepoRewriteLink
	for _, at := range rw.Report.Comments {
		if !slices.ContainsFunc(reviews, func(l views.RepoRewriteLink) bool { return l.Text == at.ReviewID }) {
			reviews = append(reviews, views.RepoRewriteLink{Text: at.ReviewID, URL: "/" + rec.QualifiedName() + "/reviews/" + at.ReviewID + "#comment-" + at.CommentID})
		}
	}
	if n := len(reviews); n > 0 {
		shown := min(n, rewriteNamesShown)
		out = append(out, views.RepoRewriteTodo{Key: "comments", Text: "Check comments that may quote it", Reviews: reviews[:shown], More: n - shown})
	}
	if !s.opts.StorageDeletes {
		out = append(out, views.RepoRewriteTodo{Key: "storage", Text: "Let this server delete the old files",
			Action: &views.RepoRewriteAction{Label: "How to", Kind: "secondary", Href: storageDeletesDoc}})
	}
	return out
}
