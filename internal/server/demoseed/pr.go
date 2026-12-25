package demoseed

import (
	"context"
	"fmt"

	"github.com/alethi-dev/gitstack/internal/server/gitcallbacks"
	"github.com/alethi-dev/gitstack/internal/server/githubinbound"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/review/refs"
)

// PR-synced demo constants. The fake GitHub link makes GitHubLink.Configured()
// true so the materializer's remote path is reachable; the seed intercepts the
// PR head fetch (there is no real GitHub remote in the sandbox) and points the
// gh-pr/<n> branch at a locally-built commit instead.
const (
	prNumber = 7

	prTitle = "Add a request rate limiter"
	prBody  = "Adds a small token-bucket rate limiter in front of the login " +
		"handler so we stop getting paged about credential-stuffing bursts.\n\n" +
		"This PR is mirrored from GitHub. Read the diff, conversation, and " +
		"reviews here, then comment / merge / close without leaving GitStack."

	prAuthorLogin  = "octo-contributor"
	prAuthorAvatar = "https://avatars.githubusercontent.com/u/583231?v=4"
	// prAuthorID is the contributor's GitHub user id, made up like the
	// other GitHub ids of the seed.
	prAuthorID int64 = 9_000_007

	prReviewerLogin  = "robin-reviewer"
	prReviewerAvatar = "https://avatars.githubusercontent.com/u/9919?v=4"

	// The fake GitHub links' owner and installation (each repoSpec names its
	// repo). Non-empty and non-zero so Configured() returns true.
	fakeGHOwner           = "acme"
	fakeGHInstallID int64 = 909090
)

// prHeadFiles is the single-file change the demo PR introduces, layered on top
// of the demo main commit.
var prHeadFiles = map[string]string{
	"middleware/ratelimit.go": "package middleware\n\n" +
		"import \"time\"\n\n" +
		"// Limiter is a tiny token-bucket rate limiter.\n" +
		"type Limiter struct {\n\ttokens   int\n\tmax      int\n\trefill   time.Duration\n\tlastSeen time.Time\n}\n\n" +
		"func New(max int, refill time.Duration) *Limiter {\n\treturn &Limiter{tokens: max, max: max, refill: refill, lastSeen: time.Now()}\n}\n\n" +
		"func (l *Limiter) Allow() bool {\n\tnow := time.Now()\n\tif now.Sub(l.lastSeen) >= l.refill {\n\t\tl.tokens = l.max\n\t\tl.lastSeen = now\n\t}\n\tif l.tokens <= 0 {\n\t\treturn false\n\t}\n\tl.tokens--\n\treturn true\n}\n",
}

// seedPullRequest seeds a fake open PR (#7) on spec's repo, whose fake
// GitHubLink seedRepo has set: a gh_pull_requests row, two conversation
// comments (gh_issue_comments), one formal PR review (gh_pr_reviews), then
// runs the materializer so a gh-pr/<n> branch + synthetic Origin=github-pr
// review exist.
//
// It is idempotent: the gh-pr branch ref and the projection's review pointer
// both make a second run a no-op (the materializer short-circuits when the head
// is unchanged).
func seedPullRequest(ctx context.Context, d Deps, ghStore *githubinbound.PostgresStore, spec *repoSpec, repo gitserver.RepoID, baseSHA, headSHA string) error {
	fakeGHRepo := spec.GitHubRepo
	// The PR head commit (base = demo main, so the synthetic review renders
	// a real one-file diff) was written with the rest of the seed
	// (prHeadCommit).

	// 3. Project the PR + conversation + a formal review into the inbound store.
	pr := githubinbound.PullRequest{
		Namespace:           Namespace,
		Name:                Name,
		Number:              prNumber,
		GitHubID:            1_000_000 + prNumber,
		Title:               prTitle,
		Body:                prBody,
		State:               "open",
		AuthorLogin:         prAuthorLogin,
		AuthorID:            prAuthorID,
		AuthorAvatarURL:     prAuthorAvatar,
		Labels:              []string{"enhancement", "needs-review"},
		HeadRef:             "rate-limiter",
		HeadSHA:             headSHA,
		HeadRepoFullName:    fakeGHOwner + "/" + fakeGHRepo,
		BaseRef:             BaseBranch,
		BaseSHA:             baseSHA,
		CommentsCount:       2,
		ReviewCommentsCount: 0,
		HTMLURL:             fmt.Sprintf("https://github.com/%s/%s/pull/%d", fakeGHOwner, fakeGHRepo, prNumber),
		CreatedAt:           "2026-09-25T09:00:00Z",
		UpdatedAt:           "2026-09-25T12:30:00Z",
	}
	if err := ghStore.UpsertPullRequest(ctx, pr); err != nil {
		return fmt.Errorf("upsert pull request: %w", err)
	}

	// PR conversation comments arrive on the issue_comment event; the inbound
	// store keeps them in gh_issue_comments keyed by the PR number.
	for _, c := range []githubinbound.IssueComment{
		{
			Namespace: Namespace, Name: Name, GitHubID: 2_000_001, IssueNumber: prNumber,
			Body:        "Thanks! Could you add a test for the refill window?",
			AuthorLogin: prReviewerLogin, AuthorAvatarURL: prReviewerAvatar,
			HTMLURL:   fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-2000001", fakeGHOwner, fakeGHRepo, prNumber),
			Origin:    "github",
			CreatedAt: "2026-09-25T10:15:00Z", UpdatedAt: "2026-09-25T10:15:00Z",
		},
		{
			Namespace: Namespace, Name: Name, GitHubID: 2_000_002, IssueNumber: prNumber,
			Body:        "Good call. Will push a follow-up commit shortly.",
			AuthorLogin: prAuthorLogin, AuthorAvatarURL: prAuthorAvatar,
			HTMLURL:   fmt.Sprintf("https://github.com/%s/%s/pull/%d#issuecomment-2000002", fakeGHOwner, fakeGHRepo, prNumber),
			Origin:    "github",
			CreatedAt: "2026-09-25T10:42:00Z", UpdatedAt: "2026-09-25T10:42:00Z",
		},
	} {
		if err := ghStore.UpsertComment(ctx, c); err != nil {
			return fmt.Errorf("upsert pr comment %d: %w", c.GitHubID, err)
		}
	}

	// One formal PR review (changes requested) on the head commit.
	if err := ghStore.UpsertPRReview(ctx, githubinbound.PRReview{
		Namespace: Namespace, Name: Name, GitHubID: 3_000_001, PRNumber: prNumber,
		State:       "changes_requested",
		Body:        "Looks good overall; please cover the refill path before merge.",
		AuthorLogin: prReviewerLogin, AuthorAvatarURL: prReviewerAvatar,
		CommitSHA:   headSHA,
		HTMLURL:     fmt.Sprintf("https://github.com/%s/%s/pull/%d#pullrequestreview-3000001", fakeGHOwner, fakeGHRepo, prNumber),
		SubmittedAt: "2026-09-25T11:05:00Z", UpdatedAt: "2026-09-25T11:05:00Z",
	}); err != nil {
		return fmt.Errorf("upsert pr review: %w", err)
	}

	// 4. Materialize: builds gh-pr/<n> + a synthetic Origin=github-pr review.
	// The PR head was written locally, so the git side points the gh-pr
	// branch at it in place of the GitHub fetch (SeedPR).
	if d.PullRequests == nil {
		return fmt.Errorf("materialize pr: no git side for pull requests")
	}
	prs := d.PullRequests(gitcallbacks.NewPullRequests(ghStore, remoteOf))
	// The seed's author opened the pull request at its head, so the head is
	// theirs (the review's LGTMs count as on any contributor's PR).
	push := &gitserver.PullRequestPush{SenderID: prAuthorID, Opened: true, After: headSHA}
	if _, err := prs.SeedPR(ctx, repo, prNumber, headSHA, push); err != nil {
		return fmt.Errorf("materialize pr: %w", err)
	}
	return nil
}

// remoteOf is the demo pull request's GitHub remote: never dialed, since
// SeedPR answers the fetch.
func remoteOf(context.Context, string, string) (string, error) {
	return "local-demo-seed", nil
}

// healPullRequest names the demo pull request's author as the pusher of
// its head on a repo seeded before pushers were recorded, so its review
// takes LGTMs (policy.UnknownPusher) without a reseed. Once named, the
// materialize it runs changes nothing.
func healPullRequest(ctx context.Context, d Deps, spec *repoSpec, repo gitserver.RepoID) error {
	if !spec.PR || d.DB == nil || d.PullRequests == nil {
		return nil
	}
	gh := githubinbound.NewPostgresStore(d.DB)
	pr, ok, err := gh.GetPullRequest(ctx, Namespace, Name, prNumber)
	if err != nil {
		return fmt.Errorf("heal pull request: %w", err)
	}
	if !ok || pr.State != "open" {
		return nil
	}
	if pr.AuthorID == 0 {
		pr.AuthorID = prAuthorID
		if err := gh.UpsertPullRequest(ctx, pr); err != nil {
			return fmt.Errorf("heal pull request: upsert: %w", err)
		}
	}
	prs := d.PullRequests(gitcallbacks.NewPullRequests(gh, remoteOf))
	push := &gitserver.PullRequestPush{SenderID: prAuthorID, Opened: true, After: pr.HeadSHA}
	if _, err := prs.SeedPR(ctx, repo, prNumber, pr.HeadSHA, push); err != nil {
		return fmt.Errorf("heal pull request: materialize: %w", err)
	}
	return nil
}

// prHeadCommit is the PR head: prHeadFiles layered on main's tree, over
// main's tip (commit index parent). No branch: SeedPR points gh-pr/<n> at
// it.
func prHeadCommit(mainFiles map[string]string, parent int) gitserver.SeedCommit {
	files := copyMap(mainFiles)
	overlay(files, prHeadFiles)
	return gitserver.SeedCommit{
		Files:          files,
		Parent:         parent,
		AuthorName:     "Octo Contributor",
		AuthorEmail:    "octo@example.com",
		AuthorWhen:     "2026-09-25T09:00:00Z",
		CommitterName:  refs.CommitterName,
		CommitterEmail: refs.CommitterEmail,
		CommitterWhen:  "2026-09-25T09:00:00Z",
		Message:        prTitle,
	}
}
