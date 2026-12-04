package activity

import (
	"bufio"
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/db"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/jobs"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The commit index counts each repo's default-branch commits into
// user_activity_days.commits, for the chart's Commits mode
// (docs/design/2026-10-12-contribution-chart.md, "Commits mode"). It runs
// when the default branch moves, never at read time: a kick queues the
// repo, and one background job walks only the commits since the tip it
// counted last (repo_commit_index).
//
// A commit GitStack's land records name is credited to the landed
// review's author, the way GitHub credits a squash merge to the PR
// author: the server writes land commits, so their git author is the
// lander or the server itself. Every other commit is credited by its
// author email (Directory), and one authored with a GitStack noreply
// address only when the server recorded writing it for that address's
// user (server_commits, Directory.MatchServerWritten).

// AuthorLogger is the git-side read the index walks history through
// (gitserver.History.AuthorLog).
type AuthorLogger interface {
	AuthorLog(ctx context.Context, req gitserver.AuthorLogRequest, w io.Writer) (gitserver.AuthorLogResult, error)
}

// ReviewLister is the git-side read the index takes land records from
// (gitserver.ReviewReads.ListReviews).
type ReviewLister interface {
	ListReviews(ctx context.Context, repo gitserver.RepoID, filter store.Filter) ([]gitserver.ReviewRecord, error)
}

// CommitTarget is a repo and its default branch, the branch whose
// commits count.
type CommitTarget struct {
	Repo   gitserver.RepoID
	Branch string
}

// commitBatch is how many rows one write transaction upserts, so a whole
// history is written in transactions of bounded size.
const commitBatch = 500

// commitSweep is how often the job walks every repo as a backstop for
// branch moves no kick reported.
const commitSweep = time.Hour

// commitRunTimeout bounds one repo's walk and writes.
const commitRunTimeout = 10 * time.Minute

// CommitIndex counts commits into the rollup. A nil *CommitIndex indexes
// nothing. Safe for concurrent use; one repo is indexed at a time.
type CommitIndex struct {
	q       *db.Queries
	writeDB *sql.DB
	git     AuthorLogger
	reviews ReviewLister
	now     func() time.Time
	batch   int

	run sync.Mutex // held for each Index

	mu        sync.Mutex
	pending   map[string]CommitTarget // by repo id
	wake      chan struct{}
	lastSweep time.Time
}

// NewCommitIndex returns an index over rec's database that walks history
// through git and reads land records through reviews (nil: none, so every
// commit is credited by email).
func NewCommitIndex(rec *Recorder, git AuthorLogger, reviews ReviewLister) *CommitIndex {
	return &CommitIndex{
		q: rec.q, writeDB: rec.writeDB, git: git, reviews: reviews, now: rec.now, batch: commitBatch,
		pending: map[string]CommitTarget{}, wake: make(chan struct{}, 1),
	}
}

// Kick queues t for the background job, which walks the commits its
// default branch gained since the last walk. It never blocks; kicks of
// one repo before the job gets to it coalesce.
func (ix *CommitIndex) Kick(t CommitTarget) {
	if ix == nil || t.Repo.ID == "" || t.Branch == "" {
		return
	}
	ix.mu.Lock()
	ix.pending[t.Repo.ID] = t
	ix.mu.Unlock()
	select {
	case ix.wake <- struct{}{}:
	default:
	}
}

// Start runs the index's job on runner until ctx is done: it drains the
// kicks as they come, and once an hour it kicks every repo all lists, the
// backstop for a move no kick reported (an import, the demo seed, a
// default-branch change, a kick lost to a restart). The first sweep runs
// an hour after start.
func (ix *CommitIndex) Start(ctx context.Context, runner jobs.Runner, all func(context.Context) []CommitTarget) {
	if ix == nil || runner == nil {
		return
	}
	ix.mu.Lock()
	ix.lastSweep = ix.now()
	ix.mu.Unlock()
	runner.Start(ctx, jobs.Job{
		Name:     "commit-index",
		Scope:    jobs.Cluster,
		Interval: commitSweep,
		Wake:     ix.wake,
		Run: func(ctx context.Context) {
			ix.mu.Lock()
			sweep := all != nil && ix.now().Sub(ix.lastSweep) >= commitSweep
			if sweep {
				ix.lastSweep = ix.now()
			}
			ix.mu.Unlock()
			if sweep {
				for _, t := range all(ctx) {
					ix.Kick(t)
				}
			}
			ix.Drain(ctx)
		},
	})
}

// Drain indexes every queued repo, logging failures. A failed repo keeps
// its stored tip, so a later kick or sweep retries the same range.
func (ix *CommitIndex) Drain(ctx context.Context) {
	if ix == nil {
		return
	}
	for ctx.Err() == nil {
		ix.mu.Lock()
		var next CommitTarget
		found := false
		for id, t := range ix.pending {
			next, found = t, true
			delete(ix.pending, id)
			break
		}
		ix.mu.Unlock()
		if !found {
			return
		}
		runCtx, cancel := context.WithTimeout(ctx, commitRunTimeout)
		res, err := ix.Index(runCtx, next, false)
		cancel()
		if err != nil {
			log.WarnContext(ctx, "commit index", "repo", next.Repo.String(), "branch", next.Branch, "err", err)
			continue
		}
		if res.Commits > 0 || res.Rebuilt {
			log.InfoContext(ctx, "commit index", "repo", next.Repo.String(), "branch", next.Branch,
				"commits", res.Commits, "matched", res.Matched, "rows", res.Rows, "rebuilt", res.Rebuilt)
		}
	}
}

// IndexResult is what one Index run did.
type IndexResult struct {
	// Tip is the default branch's tip now counted ("" when the branch
	// does not exist).
	Tip string `json:"tip"`
	// Commits is how many non-merge commits the walk read; Matched how
	// many of them a user authored.
	Commits int `json:"commits"`
	Matched int `json:"matched"`
	// Rows is how many (user, day) rows the run added to.
	Rows int `json:"rows"`
	// Rebuilt is true when the run replaced the repo's counts with a
	// walk of the whole history.
	Rebuilt bool `json:"rebuilt"`
}

// errIndexMoved refuses a write whose stored tip changed under the walk.
var errIndexMoved = errors.New("activity: the commit index moved during the walk")

// Index brings t's commit counts up to its default branch's tip, now. It
// walks only the commits since the stored tip, unless rebuild is set,
// there is no stored tip, the stored tip is for another branch, or the
// branch was rewritten past it: then it walks the whole history and
// replaces the repo's counts. Running it again changes nothing.
func (ix *CommitIndex) Index(ctx context.Context, t CommitTarget, rebuild bool) (IndexResult, error) {
	var res IndexResult
	if ix == nil {
		return res, nil
	}
	if t.Repo.ID == "" || t.Branch == "" {
		return res, fmt.Errorf("activity: commit index needs a repo id and branch")
	}
	ix.run.Lock()
	defer ix.run.Unlock()

	state, err := ix.q.GetRepoCommitIndex(ctx, t.Repo.ID)
	hasState := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return res, err
	}
	since := ""
	if hasState && !rebuild && state.Branch == t.Branch {
		since = state.Tip
	}
	users, err := commitUsers(ctx, ix.q)
	if err != nil {
		return res, err
	}
	acc := newCommitCounts(NewDirectory(users))
	// The land records are read once per walk, and only once the walk
	// turns up a commit: a kick that finds nothing new reads none.
	acc.loadLands = func() (map[string][]landCredit, error) { return ix.landCredits(ctx, t.Repo) }
	acc.loadServer = func() (map[string]string, error) { return serverCommits(ctx, ix.q, t.Repo.ID) }

	walk, err := ix.walk(ctx, gitserver.AuthorLogRequest{Repo: t.Repo, Branch: t.Branch, Since: since}, acc)
	if err != nil {
		return res, err
	}
	res.Tip, res.Commits, res.Matched = walk.Tip, acc.commits, acc.matched
	if walk.Tip == "" {
		// No such branch: nothing on it counts.
		res.Rebuilt = true
		return res, ix.clear(ctx, t.Repo.ID, hasState, state)
	}
	if !walk.Rewalked && walk.Tip == since {
		return res, nil
	}
	res.Rebuilt = walk.Rewalked
	rows := acc.rows()
	res.Rows = len(rows)
	return res, ix.write(ctx, t, walk, hasState, state, rows)
}

// commitUsers is every user's commit identity, with their verified
// emails.
func commitUsers(ctx context.Context, q *db.Queries) ([]CommitUser, error) {
	identities, err := q.ListCommitIdentities(ctx)
	if err != nil {
		return nil, err
	}
	emails, err := q.ListAllUserEmails(ctx)
	if err != nil {
		return nil, err
	}
	byUser := map[string][]string{}
	for _, e := range emails {
		byUser[e.UserULID] = append(byUser[e.UserULID], e.Email)
	}
	users := make([]CommitUser, len(identities))
	for i, u := range identities {
		users[i] = CommitUser{
			ULID: u.ULID, Handle: u.Handle, Email: u.Email,
			GitHubID: u.GitHubID, GitHubLogin: u.GitHubLogin, TimeZone: u.TimeZone,
			Emails: byUser[u.ULID],
		}
	}
	return users, nil
}

// walk streams AuthorLog's lines into acc as git writes them.
func (ix *CommitIndex) walk(ctx context.Context, req gitserver.AuthorLogRequest, acc *commitCounts) (gitserver.AuthorLogResult, error) {
	pr, pw := io.Pipe()
	var res gitserver.AuthorLogResult
	var logErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		res, logErr = ix.git.AuthorLog(ctx, req, pw)
		// A nil error closes the pipe with EOF.
		pw.CloseWithError(logErr)
	}()
	scanErr := acc.read(pr)
	// Unblock a writer the reader gave up on.
	pr.CloseWithError(cmp.Or(scanErr, io.ErrClosedPipe))
	<-done
	if logErr != nil {
		return res, logErr
	}
	return res, scanErr
}

// landCredits reads repo's land records into credits by landed commit:
// a squash land's commit is its review's; a rebase land wrote one commit
// per commit of the review's landed patchset, its tip the recorded one.
// A merge land's commit is a merge, which the walk skips, so the review's
// own commits keep their authors. Reviews synced from GitHub pull
// requests were merged on GitHub; their commits go by email.
func (ix *CommitIndex) landCredits(ctx context.Context, repo gitserver.RepoID) (map[string][]landCredit, error) {
	out := map[string][]landCredit{}
	if ix.reviews == nil {
		return out, nil
	}
	recs, err := ix.reviews.ListReviews(ctx, repo, store.Filter{Status: store.StatusLanded})
	if err != nil {
		return nil, err
	}
	for i := range recs {
		rev := &recs[i].Review
		if rev.Status != store.StatusLanded || rev.LandedCommitSHA == "" || rev.AuthorULID == "" || rev.Origin != "" {
			continue
		}
		cr := landCredit{author: rev.AuthorULID, left: 1}
		if rev.LandedMergeKind == store.MergeKindRebase {
			switch {
			case rev.LandedBaseSHA != "":
				cr.base = rev.LandedBaseSHA
			case len(rev.Patchsets) > 0:
				cr.left = max(1, len(rev.Patchsets[len(rev.Patchsets)-1].CommitSHAs))
			}
		}
		out[rev.LandedCommitSHA] = append(out[rev.LandedCommitSHA], cr)
	}
	return out, nil
}

// clear drops repoID's commit counts and stored tip.
func (ix *CommitIndex) clear(ctx context.Context, repoID string, hasState bool, state db.GetRepoCommitIndexRow) error {
	return db.Tx(ctx, ix.writeDB, func(q *db.Queries) error {
		if err := checkIndex(ctx, q, repoID, hasState, state); err != nil {
			return err
		}
		if err := clearRepoCommits(ctx, q, repoID); err != nil {
			return err
		}
		return q.DeleteRepoCommitIndex(ctx, repoID)
	})
}

// write adds rows to the rollup and stores the walk's tip, in
// transactions of ix.batch rows. A whole-history walk clears the repo's
// counts in the first. A run that needs more than one transaction drops
// the stored tip in its first, so one cut short leaves the repo to be
// rebuilt rather than counted twice.
func (ix *CommitIndex) write(ctx context.Context, t CommitTarget, walk gitserver.AuthorLogResult, hasState bool, state db.GetRepoCommitIndexRow, rows []commitRow) error {
	repoID := t.Repo.ID
	n := max(1, (len(rows)+ix.batch-1)/ix.batch)
	for i := range n {
		chunk := rows[min(i*ix.batch, len(rows)):min((i+1)*ix.batch, len(rows))]
		err := db.Tx(ctx, ix.writeDB, func(q *db.Queries) error {
			if i == 0 {
				if err := checkIndex(ctx, q, repoID, hasState, state); err != nil {
					return err
				}
				if n > 1 {
					if err := q.DeleteRepoCommitIndex(ctx, repoID); err != nil {
						return err
					}
				}
				if walk.Rewalked {
					if err := clearRepoCommits(ctx, q, repoID); err != nil {
						return err
					}
				}
			} else if err := checkIndex(ctx, q, repoID, false, state); err != nil {
				// The first transaction dropped the stored tip.
				return err
			}
			for _, r := range chunk {
				if err := q.AddUserCommits(ctx, db.AddUserCommitsParams{
					UserULID: r.user, Day: r.day.String(), RepoID: repoID, Commits: int64(r.n),
				}); err != nil {
					return err
				}
			}
			if i < n-1 {
				return nil
			}
			return q.SetRepoCommitIndex(ctx, db.SetRepoCommitIndexParams{
				RepoID: repoID, Branch: t.Branch, Tip: walk.Tip,
				IndexedAt: ix.now().UTC().Format(time.RFC3339),
			})
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// checkIndex refuses when repoID's stored tip is no longer the one the
// walk started from (hasState false: none stored).
func checkIndex(ctx context.Context, q *db.Queries, repoID string, hasState bool, want db.GetRepoCommitIndexRow) error {
	got, err := q.GetRepoCommitIndex(ctx, repoID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if hasState {
			return errIndexMoved
		}
		return nil
	case err != nil:
		return err
	case !hasState || got != want:
		return errIndexMoved
	}
	return nil
}

// clearRepoCommits zeroes repoID's commit counts and drops the rows left
// all zero.
func clearRepoCommits(ctx context.Context, q *db.Queries, repoID string) error {
	if err := q.DeleteRepoCommitOnlyRows(ctx, repoID); err != nil {
		return err
	}
	return q.ClearRepoCommits(ctx, repoID)
}

// commitCounts adds up a walk's commits per (user, local day): its size
// grows with the user-days in the walk, never with its commit count.
type commitCounts struct {
	dir     *Directory
	per     map[commitKeyDay]int
	commits int
	matched int

	// loadLands reads the land records, before the first commit.
	loadLands func() (map[string][]landCredit, error)
	// loadServer reads the commits the server wrote (server_commits), by
	// id, before the first commit authored with a GitStack noreply
	// address; server is what it read, nil until then.
	loadServer func() (map[string]string, error)
	server     map[string]string
	serverErr  error
	// lands are the land commits by id; pending are the rebase-land
	// commits still expected below a land tip, by id.
	lands   map[string][]landCredit
	pending map[string][]landCredit
}

// landCredit credits a land commit to a review's author. A rebase land
// that recorded its base credits every commit down its first parents to
// that base; otherwise left is how many commits the land wrote from this
// one down: 1 for a squash, the review's commit count for an older rebase
// land.
type landCredit struct {
	author string
	left   int
	base   string
}

type commitKeyDay struct {
	user string
	day  Date
}

type commitRow struct {
	user string
	day  Date
	n    int
}

func newCommitCounts(dir *Directory) *commitCounts {
	return &commitCounts{dir: dir, per: map[commitKeyDay]int{}, pending: map[string][]landCredit{}}
}

// read consumes AuthorLog lines from r until EOF.
func (c *commitCounts) read(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 4096), 1<<20)
	for sc.Scan() {
		if c.lands == nil && c.loadLands != nil {
			lands, err := c.loadLands()
			if err != nil {
				return fmt.Errorf("land records: %w", err)
			}
			c.lands = lands
		}
		c.add(sc.Text())
		if c.serverErr != nil {
			// Left uncounted, the commit would never be counted: the
			// walk fails, and a later one tries the same range again.
			return fmt.Errorf("server commits: %w", c.serverErr)
		}
	}
	return sc.Err()
}

// add counts one AuthorLog line: for the review authors a land record
// names it under, else for the user its email matches.
func (c *commitCounts) add(line string) {
	e, ok := gitserver.ParseAuthorLine(line)
	if !ok {
		return
	}
	c.commits++
	credits := append(c.pending[e.SHA], c.lands[e.SHA]...)
	if len(credits) > 0 {
		delete(c.pending, e.SHA)
		credited := false
		for _, cr := range credits {
			if loc, known := c.dir.Zone(cr.author); known {
				c.per[commitKeyDay{user: cr.author, day: DateOf(e.At.In(loc))}]++
				credited = true
			}
			// AuthorLog lists a commit before its parents, so the rest of
			// a rebase land's commits come later in the walk.
			switch {
			case cr.base != "":
				if e.FirstParent != "" && e.FirstParent != cr.base {
					c.pending[e.FirstParent] = append(c.pending[e.FirstParent], cr)
				}
			case cr.left > 1 && e.FirstParent != "":
				c.pending[e.FirstParent] = append(c.pending[e.FirstParent], landCredit{author: cr.author, left: cr.left - 1})
			}
		}
		if credited {
			c.matched++
		}
		return
	}
	var user string
	var loc *time.Location
	if _, gitstack := users.GitStackNoreplyHandle(e.Email); gitstack {
		user, loc, ok = c.dir.MatchServerWritten(e.Email, c.writtenFor(e.SHA))
	} else {
		user, loc, ok = c.dir.Match(e.Email)
	}
	if !ok {
		return
	}
	c.matched++
	c.per[commitKeyDay{user: user, day: DateOf(e.At.In(loc))}]++
}

// writtenFor is the user the server recorded writing commit sha for, ""
// for none. The records are read once, at the first commit that needs
// them; a failed read is kept in serverErr, which ends the walk.
func (c *commitCounts) writtenFor(sha string) string {
	if c.server == nil && c.serverErr == nil && c.loadServer != nil {
		c.server, c.serverErr = c.loadServer()
		if c.server == nil && c.serverErr == nil {
			c.server = map[string]string{}
		}
	}
	return c.server[sha]
}

// rows are the counts in (user, day) order.
func (c *commitCounts) rows() []commitRow {
	out := make([]commitRow, 0, len(c.per))
	for k, n := range c.per {
		out = append(out, commitRow{user: k.user, day: k.day, n: n})
	}
	slices.SortFunc(out, func(a, b commitRow) int {
		return cmp.Or(cmp.Compare(a.user, b.user), cmp.Compare(a.day, b.day))
	})
	return out
}
