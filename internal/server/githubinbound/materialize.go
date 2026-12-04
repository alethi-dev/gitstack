package githubinbound

// OriginGitHubPR is the Review.Origin value flagging a PR-synced review.
// The git side (gitserver.PullRequests) materializes those reviews from
// this package's PR projection.
const OriginGitHubPR = "github-pr"
