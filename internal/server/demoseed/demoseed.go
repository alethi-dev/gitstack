package demoseed

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/ops"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// Deps are the runtime stores and the git side Seed needs to materialize
// the demo.
type Deps struct {
	Users *users.SQLiteStore
	Repos *registry.SQLiteStore
	// DB is the raw handle used to project the GitHub side of the demo (the
	// fake link, CI checks, issues, the PR with its conversation) and run
	// the PR materializer. Optional: when nil (e.g. the in-memory demoseed
	// unit test), that part is skipped.
	DB *sql.DB
	// Git writes the demo repos' content (SeedRepo) and removes them on a
	// reseed (DeleteRepo).
	Git gitserver.Lifecycle
	// Reviews appends the demo conversations' ops (AppendOps).
	Reviews gitserver.Reviews
	// PullRequests returns the git side's PR operations answering cb, for
	// seeding the demo PR (SeedPR). Needed only with DB.
	PullRequests func(cb gitserver.PullRequestCallbacks) gitserver.PullRequests
}

// repoSpec is one demo repository: its main branch's first tree, then its
// stacks in review-id order. Landed stacks' reviews are the squash commits
// that build main up; open stacks branch from main's tip.
type repoSpec struct {
	Name string
	// RootAt dates main's first commit, Root its tree.
	RootAt string
	Root   map[string]string
	Stacks []stackSpec
	// Writers get write access, so their LGTMs count.
	Writers []person
	// GitHubRepo and GitHubRepoID name the fake GitHub repo the demo
	// links, so the GitHub-backed views (checks, issues) render.
	GitHubRepo   string
	GitHubRepoID int64
	Issues       []issueSpec
	// PR seeds the mirrored GitHub pull request on top of main.
	PR bool
}

// stackSpec is one stack: a branch of reviews by Author, opened At.
type stackSpec struct {
	Branch      string
	Author      person
	At          string
	Description string
	// Landed, when set, lands every review: their commits go on main.
	Landed  *landSpec
	Reviews []reviewSpec
}

type landSpec struct {
	At string
	By person
	ID string
}

// reviewSpec is one review: its commit's changes (Files is path to new
// contents, layered on the commit below) and the conversation on it.
type reviewSpec struct {
	Title string
	// At dates the review's commit and patchset; "" is the stack's At.
	At        string
	Files     map[string]string
	Reviewers []person
	// Checks run on the review's tip.
	Checks  []checkSpec
	LGTMs   []eventSpec
	Threads []threadSpec
}

// checkSpec is one CI check on a commit: State is "success", "failure"
// or "running".
type checkSpec struct {
	Name  string
	State string
	At    string
}

type eventSpec struct {
	By person
	At string
}

// threadSpec is a comment thread: on File at Line, or review-wide when
// File is "".
type threadSpec struct {
	By       person
	At       string
	Body     string
	File     string
	Line     int
	Replies  []replySpec
	Resolved *eventSpec
}

type replySpec struct {
	By   person
	At   string
	Body string
}

// issueSpec is one issue on the fake GitHub repo.
type issueSpec struct {
	Number   int
	Title    string
	Body     string
	Author   person
	Labels   []string
	At       string
	ClosedAt string // "" is open
	Comments int
}

// Seed materializes the demo namespace: its users, then each repo that
// does not exist yet. Idempotent: a repo already in the registry is left
// as it is (Reseed rebuilds them), but for naming its pull request's
// pusher (healPullRequest).
func Seed(ctx context.Context, d Deps) error {
	if err := ensureUsers(ctx, d); err != nil {
		return fmt.Errorf("demoseed: ensure users: %w", err)
	}
	for i := range repos {
		if err := seedRepo(ctx, d, &repos[i]); err != nil {
			return fmt.Errorf("demoseed: %s: %w", repos[i].Name, err)
		}
	}
	return nil
}

// Reseed tears the demo repos down and rebuilds them from scratch. Unlike
// Seed (which leaves an existing repo alone), this is for picking up demo
// content changes on a running server without a restart: deploy the new
// binary, then Reseed once.
//
// Deleting a registry row cascade-deletes the repo's GitHub-inbound rows
// (gh_pull_requests/comments/reviews/issues/checks) and its grants (all FK
// ON DELETE CASCADE on repos), and the git side's removal of the repo drops
// every ref (reviews, the gh-pr branch) along with its per-repo state (the
// pre-receive gate's manifest records). Seed then rebuilds the lot. The
// seed is deterministic, so the rebuilt repos have the same object SHAs as
// a fresh deploy would.
func Reseed(ctx context.Context, d Deps) error {
	for _, spec := range repos {
		rec, ok := d.Repos.Get(ctx, Namespace, spec.Name)
		if !ok {
			continue
		}
		if err := d.Repos.Delete(ctx, Namespace, spec.Name); err != nil && !errors.Is(err, registry.ErrNotFound) {
			return fmt.Errorf("demoseed: delete registry row %s: %w", spec.Name, err)
		}
		if err := d.Git.DeleteRepo(ctx, rec.RepoID()); err != nil {
			return fmt.Errorf("demoseed: remove bare repo %s: %w", spec.Name, err)
		}
	}
	return Seed(ctx, d)
}

// seedRepo writes one demo repo: the registry row and grants, the git
// content and reviews, the conversations, and (with a DB) the GitHub side.
func seedRepo(ctx context.Context, d Deps, spec *repoSpec) error {
	if rec, ok := d.Repos.Get(ctx, Namespace, spec.Name); ok {
		if err := healReadyLines(ctx, d, spec, rec.RepoID()); err != nil {
			return err
		}
		return healPullRequest(ctx, d, spec, rec.RepoID())
	}
	rec, err := ensureRepo(ctx, d, spec)
	if err != nil {
		return fmt.Errorf("ensure repo: %w", err)
	}
	repoID := rec.RepoID()
	plan := planRepo(spec, repoID)
	res, err := d.Git.SeedRepo(ctx, plan.req)
	if err != nil {
		var step *gitserver.StepError
		if errors.As(err, &step) {
			return fmt.Errorf("%s: %w", step.Step, step.Err)
		}
		return fmt.Errorf("seed repo: %w", err)
	}
	for si, st := range spec.Stacks {
		for ri, rv := range st.Reviews {
			id := res.ReviewIDs[si][ri]
			tip := res.Commits[plan.commits[si][ri]]
			if err := converse(ctx, d.Reviews, repoID, id, tip, st.Author, rv); err != nil {
				return fmt.Errorf("%s conversation: %w", id, err)
			}
		}
		if st.Landed == nil && len(st.Reviews) > 0 {
			if err := markStackReady(ctx, d, repoID, res.ReviewIDs[si][len(st.Reviews)-1], st.Author); err != nil {
				return err
			}
		}
	}
	if d.DB == nil {
		return nil
	}
	if err := d.Repos.SetGitHubLink(ctx, Namespace, spec.Name, registry.GitHubLink{
		Owner:            fakeGHOwner,
		Repo:             spec.GitHubRepo,
		RepoID:           spec.GitHubRepoID,
		InstallationID:   fakeGHInstallID,
		AllowMergeCommit: true,
		AllowSquashMerge: true,
	}); err != nil {
		return fmt.Errorf("set github link: %w", err)
	}
	gh := githubinbound.NewSQLiteStore(d.DB)
	if err := seedChecks(ctx, gh, spec, plan, res); err != nil {
		return err
	}
	if err := seedIssues(ctx, gh, spec); err != nil {
		return err
	}
	if spec.PR {
		if err := seedPullRequest(ctx, d, gh, spec, repoID, res.Commits[plan.mainTip], res.Commits[plan.prCommit]); err != nil {
			return fmt.Errorf("seed pull request: %w", err)
		}
	}
	return nil
}

// markStackReady puts a demo stack's ready line at top, its top review.
// Every open demo stack is out for review, so a visitor's dashboard lists
// it as other people's work, which only ready reviews are.
func markStackReady(ctx context.Context, d Deps, repo gitserver.RepoID, top string, author person) error {
	if _, err := d.Reviews.SetReadyLine(ctx, gitserver.ReadyLineRequest{
		Repo: repo, ReviewID: top, Ready: true, ActorULID: author.ULID,
	}); err != nil {
		return fmt.Errorf("%s ready: %w", top, err)
	}
	return nil
}

// healReadyLines marks ready the open stacks of a repo seeded before
// stacks had ready lines, so its demo dashboard does not empty out after
// a deploy; a stack with anything ready is left as it is.
func healReadyLines(ctx context.Context, d Deps, spec *repoSpec, repo gitserver.RepoID) error {
	for _, st := range spec.Stacks {
		if st.Landed != nil {
			continue
		}
		rs, err := d.Reviews.ReadyReviews(ctx, repo, st.Branch)
		if err != nil {
			return fmt.Errorf("%s ready line: %w", st.Branch, err)
		}
		if rs.Ready > 0 || len(rs.Reviews) == 0 {
			continue
		}
		if err := markStackReady(ctx, d, repo, rs.Reviews[len(rs.Reviews)-1].ReviewID, st.Author); err != nil {
			return err
		}
	}
	return nil
}

// repoPlan is a repo's SeedRepo request plus where each review's commit
// landed in it.
type repoPlan struct {
	req gitserver.SeedRepoRequest
	// commits[s][r] is stack s's review r's commit index.
	commits [][]int
	// mainTip is main's last commit; prCommit the PR head's (spec.PR).
	mainTip  int
	prCommit int
}

// planRepo lays a repo spec out as commits: main's root, the landed
// stacks' squash commits on top of it (main ends at the last), then each
// open stack's reviews over main's tip, then the PR head.
func planRepo(spec *repoSpec, repo gitserver.RepoID) repoPlan {
	p := repoPlan{req: gitserver.SeedRepoRequest{Repo: repo}}
	commit := func(files map[string]string, parent int, by person, authored, committed, msg string) int {
		p.req.Commits = append(p.req.Commits, gitserver.SeedCommit{
			Files:          copyMap(files),
			Parent:         parent,
			AuthorName:     by.Name,
			AuthorEmail:    by.email(),
			AuthorWhen:     authored,
			CommitterName:  refs.CommitterName,
			CommitterEmail: refs.CommitterEmail,
			CommitterWhen:  committed,
			Message:        msg,
		})
		return len(p.req.Commits) - 1
	}
	mainFiles := copyMap(spec.Root)
	p.mainTip = commit(mainFiles, -1, demoUser, spec.RootAt, spec.RootAt, "initial commit")
	p.commits = make([][]int, len(spec.Stacks))
	// Landed stacks first: each review is a squash commit on main.
	for si, st := range spec.Stacks {
		if st.Landed == nil {
			continue
		}
		for _, rv := range st.Reviews {
			overlay(mainFiles, rv.Files)
			p.mainTip = commit(mainFiles, p.mainTip, st.Author, reviewAt(st, rv), st.Landed.At, rv.Title)
			p.commits[si] = append(p.commits[si], p.mainTip)
		}
	}
	p.req.Commits[p.mainTip].Branch = BaseBranch
	for si, st := range spec.Stacks {
		if st.Landed != nil {
			continue
		}
		files := copyMap(mainFiles)
		parent := p.mainTip
		for _, rv := range st.Reviews {
			overlay(files, rv.Files)
			at := reviewAt(st, rv)
			parent = commit(files, parent, st.Author, at, at, rv.Title)
			p.commits[si] = append(p.commits[si], parent)
		}
	}
	for si, st := range spec.Stacks {
		base := p.mainTip
		if st.Landed != nil {
			// The first landed review's parent is the commit below it on main.
			base = p.req.Commits[p.commits[si][0]].Parent
		}
		stack := gitserver.SeedStack{
			Branch:      st.Branch,
			BaseBranch:  BaseBranch,
			Base:        base,
			CreatedAt:   st.At,
			AuthorULID:  st.Author.ULID,
			Description: st.Description,
		}
		if l := st.Landed; l != nil {
			stack.Landed = &gitserver.SeedLanding{At: l.At, ByULID: l.By.ULID, LandID: l.ID}
		}
		for ri, rv := range st.Reviews {
			stack.Reviews = append(stack.Reviews, gitserver.SeedReview{
				Title:         rv.Title,
				Commit:        p.commits[si][ri],
				PushID:        fmt.Sprintf("demo-%s-%d", st.Branch, ri+1),
				CreatedAt:     reviewAt(st, rv),
				ReviewerULIDs: ulids(rv.Reviewers),
			})
		}
		p.req.Stacks = append(p.req.Stacks, stack)
	}
	if spec.PR {
		p.prCommit = len(p.req.Commits)
		p.req.Commits = append(p.req.Commits, prHeadCommit(mainFiles, p.mainTip))
	}
	return p
}

// reviewAt is when rv was pushed: its own At, else its stack's.
func reviewAt(st stackSpec, rv reviewSpec) string {
	if rv.At != "" {
		return rv.At
	}
	return st.At
}

func ulids(ps []person) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.ULID)
	}
	return out
}

// overlay writes changes over files.
func overlay(files, changes map[string]string) {
	for k, v := range changes {
		files[k] = v
	}
}

// seedChecks writes each review's CI checks against its tip.
func seedChecks(ctx context.Context, gh *githubinbound.SQLiteStore, spec *repoSpec, plan repoPlan, res gitserver.SeedRepoResult) error {
	id := int64(0)
	for si, st := range spec.Stacks {
		for ri, rv := range st.Reviews {
			sha := res.Commits[plan.commits[si][ri]]
			for _, c := range rv.Checks {
				id++
				in := githubinbound.Check{
					Namespace:  Namespace,
					Name:       spec.Name,
					CommitSHA:  sha,
					CheckName:  c.Name,
					GitHubID:   spec.GitHubRepoID*1000 + id,
					Kind:       "check_run",
					DetailsURL: fmt.Sprintf("https://github.com/%s/%s/actions", fakeGHOwner, spec.GitHubRepo),
					StartedAt:  c.At,
					UpdatedAt:  c.At,
				}
				switch c.State {
				case "running":
					in.Status = "in_progress"
				default:
					in.Status = "completed"
					in.Conclusion = c.State
					in.CompletedAt = c.At
				}
				if err := gh.UpsertCheck(ctx, in); err != nil {
					return fmt.Errorf("upsert check %s on %s: %w", c.Name, sha, err)
				}
			}
		}
	}
	return nil
}

// demoLabelColors are the fake GitHub repos' label colors, as GitHub would
// send them. A name missing here gets no color and shows neutral.
var demoLabelColors = map[string]string{
	"bug":           "d73a4a",
	"feature":       "a2eeef",
	"docs":          "0075ca",
	"security":      "b60205",
	"webhooks":      "1d76db",
	"billing":       "0e8a16",
	"ledger":        "c5def5",
	"customers":     "ededed",
	"ci":            "bfd4f2",
	"observability": "d4c5f9",
	"checkout":      "f9d0c4",
	"cart":          "fef2c0",
}

// demoLabels gives each label name its demo color.
func demoLabels(names []string) []githubinbound.Label {
	out := make([]githubinbound.Label, 0, len(names))
	for _, n := range names {
		out = append(out, githubinbound.Label{Name: n, Color: demoLabelColors[n]})
	}
	return out
}

// seedIssues writes the repo's issues.
func seedIssues(ctx context.Context, gh *githubinbound.SQLiteStore, spec *repoSpec) error {
	for _, is := range spec.Issues {
		state, reason, updated := "open", "", is.At
		if is.ClosedAt != "" {
			state, reason, updated = "closed", "completed", is.ClosedAt
		}
		if err := gh.UpsertIssue(ctx, githubinbound.Issue{
			Namespace:     Namespace,
			Name:          spec.Name,
			Number:        is.Number,
			GitHubID:      spec.GitHubRepoID*1000 + int64(is.Number),
			Title:         is.Title,
			Body:          is.Body,
			State:         state,
			StateReason:   reason,
			AuthorLogin:   is.Author.Handle,
			Labels:        demoLabels(is.Labels),
			CommentsCount: is.Comments,
			HTMLURL:       fmt.Sprintf("https://github.com/%s/%s/issues/%d", fakeGHOwner, spec.GitHubRepo, is.Number),
			CreatedAt:     is.At,
			UpdatedAt:     updated,
			ClosedAt:      is.ClosedAt,
		}); err != nil {
			return fmt.Errorf("upsert issue #%d: %w", is.Number, err)
		}
	}
	return nil
}

// ensureUsers inserts the demo user and the Acme team, and brings an
// account an older seed made up to date (a teammate's handle or name).
func ensureUsers(ctx context.Context, d Deps) error {
	for _, p := range people {
		u := users.User{ULID: p.ULID, Handle: p.Handle, DisplayName: p.Name, CreatedAt: seedTime}
		err := d.Users.Add(ctx, u)
		if err == nil {
			continue
		}
		if !isAlreadyExistsErr(err) {
			return err
		}
		cur, ok := d.Users.ByULID(ctx, p.ULID)
		if !ok || (cur.Handle == p.Handle && cur.DisplayName == p.Name) {
			// Taken by another account (the handle): nothing to update.
			continue
		}
		cur.Handle, cur.DisplayName = p.Handle, p.Name
		if err := d.Users.Update(ctx, *cur); err != nil && !isAlreadyExistsErr(err) {
			return fmt.Errorf("update %s: %w", p.Handle, err)
		}
	}
	return nil
}

// isAlreadyExistsErr returns true for errors produced by users.SQLiteStore.Add
// on a duplicate ULID, handle, or github_id (the store returns a formatted
// error containing "already exists").
func isAlreadyExistsErr(err error) bool {
	if err == nil {
		return false
	}
	// users.Add: "user %s, handle %q, or github_id %d already exists"
	// registry.Create: ErrAlreadyExists sentinel
	if errors.Is(err, registry.ErrAlreadyExists) {
		return true
	}
	// users store does not export a sentinel; check the message.
	return strings.Contains(err.Error(), "already exists")
}

// ensureRepo creates the registry row, under a fresh stable id, and the
// writers' grants, and returns the row; the git side makes the bare repo
// at the id's place.
func ensureRepo(ctx context.Context, d Deps, spec *repoSpec) (*registry.Repo, error) {
	id, err := registry.NewID()
	if err != nil {
		return nil, fmt.Errorf("mint repo id: %w", err)
	}
	r := registry.Repo{
		ID:            id,
		Namespace:     Namespace,
		Name:          spec.Name,
		OwnerULID:     AuthorULID,
		CreatedAt:     spec.RootAt,
		Visibility:    registry.VisibilityPublic,
		DefaultBranch: BaseBranch,
	}
	if err := d.Repos.Create(ctx, r); err != nil && !errors.Is(err, registry.ErrAlreadyExists) {
		return nil, fmt.Errorf("registry create: %w", err)
	}
	// Read back: a row another seeder created first keeps its own id.
	rec, ok := d.Repos.Get(ctx, Namespace, spec.Name)
	if !ok {
		return nil, fmt.Errorf("registry create: %s/%s not found after create", Namespace, spec.Name)
	}
	for _, w := range spec.Writers {
		if err := d.Repos.SetGrant(ctx, Namespace, spec.Name, w.ULID, registry.RoleWrite, AuthorULID); err != nil {
			return nil, fmt.Errorf("grant %s: %w", w.Handle, err)
		}
	}
	return rec, nil
}

// copyMap returns a shallow copy of m.
func copyMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// seedTime dates the demo accounts.
const seedTime = "2026-07-20T16:00:00Z"

// converse writes rv's conversation on review id (tip is its patchset-1
// tip): the threads with their replies and resolves, then the LGTMs, each
// at its own time. author is the stack's author.
func converse(ctx context.Context, git gitserver.Reviews, repo gitserver.RepoID, id, tip string, author person, rv reviewSpec) error {
	for _, th := range rv.Threads {
		anchor := map[string]any{"kind": "change"}
		if th.File != "" {
			anchor = map[string]any{
				"kind":       "line",
				"file":       th.File,
				"start_line": th.Line,
				"end_line":   th.Line,
				"commit_sha": tip,
			}
		}
		root, err := appendComment(ctx, git, repo, id, th.By, th.At, th.Body, anchor, "")
		if err != nil {
			return fmt.Errorf("comment: %w", err)
		}
		for _, rp := range th.Replies {
			if _, err := appendComment(ctx, git, repo, id, rp.By, rp.At, rp.Body, map[string]any{"kind": "change"}, root); err != nil {
				return fmt.Errorf("reply: %w", err)
			}
		}
		if r := th.Resolved; r != nil {
			if err := appendOp(ctx, git, repo, id, r.By, r.At, map[string]any{"op": "thread_resolved", "thread_id": root}, nil); err != nil {
				return fmt.Errorf("resolve: %w", err)
			}
		}
	}
	for _, l := range rv.LGTMs {
		if err := appendOp(ctx, git, repo, id, l.By, l.At, map[string]any{"op": "lgtm_given", "patchset": 1}, ops.ApplyLGTMGivenOverrides); err != nil {
			return fmt.Errorf("lgtm: %w", err)
		}
	}
	return nil
}

// appendComment appends a comment_created op by who on reviewID, a reply
// to parent when it is set, and returns the minted comment id (= the
// thread root id for a root comment).
func appendComment(ctx context.Context, git gitserver.Reviews, repo gitserver.RepoID, reviewID string, who person, at, body string, anchor map[string]any, parent string) (string, error) {
	raw := map[string]any{"op": "comment_created", "body": body, "anchor": anchor}
	if parent != "" {
		raw["parent_id"] = parent
	}
	var id string
	err := appendOp(ctx, git, repo, reviewID, who, at, raw, func(env []byte) ([]byte, error) {
		out, cid, err := ops.ApplyCommentCreatedOverrides(env)
		id = cid
		return out, err
	})
	return id, err
}

// appendOp signs raw as who at time at, applies the op kind's overrides
// (when given), and appends it to who's ref on reviewID through the git
// side: one commit, dated at.
func appendOp(ctx context.Context, git gitserver.Reviews, repo gitserver.RepoID, reviewID string, who person, at string, raw map[string]any, kind func([]byte) ([]byte, error)) error {
	when, err := time.Parse(time.RFC3339, at)
	if err != nil {
		return fmt.Errorf("op time %q: %w", at, err)
	}
	rawJSON, err := json.Marshal(raw)
	if err != nil {
		return fmt.Errorf("marshal op: %w", err)
	}
	out, _, err := ops.ApplyServerOverrides(rawJSON, ops.OverrideArgs{AuthorULID: who.ULID, Now: when})
	if err != nil {
		return fmt.Errorf("server overrides: %w", err)
	}
	if kind != nil {
		if out, err = kind(out); err != nil {
			return err
		}
	}
	_, err = git.AppendOps(ctx, gitserver.AppendOpsRequest{
		Repo:                repo,
		ReviewID:            reviewID,
		ActorULID:           who.ULID,
		Ops:                 []json.RawMessage{out},
		At:                  when,
		Message:             fmt.Sprintf("demoseed: %s", raw["op"]),
		AllowDuplicateOpIDs: true,
	})
	return err
}
