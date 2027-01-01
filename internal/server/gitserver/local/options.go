package local

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/codesearch"
	"github.com/alethi-dev/gitstack/internal/gitcmd"
	"github.com/alethi-dev/gitstack/internal/server/config"
	"github.com/alethi-dev/gitstack/internal/server/gitserver"
)

// Option configures a Server.
type Option func(*options)

type options struct {
	credentials Credentials
	commit      config.CommitConfig
	minFree     int64
	diskPath    string
	codeSearch  *codesearch.Engine
	publisher   Publisher
	renamer     gitserver.RenameCallbacks
	archiver    gitserver.ArchiveCallbacks
	rewriter    Rewriter
}

// WithArchiver sets the app's part of an archive (ArchiveRepo). Without it
// ArchiveRepo fails.
func WithArchiver(a gitserver.ArchiveCallbacks) Option {
	return func(o *options) { o.archiver = a }
}

// WithRenamer sets the app's part of a rename (RenameRepo). Without it
// RenameRepo fails: nothing would record the new name.
func WithRenamer(r gitserver.RenameCallbacks) Option {
	return func(o *options) { o.renamer = r }
}

// Credentials answers the one callback the GitHub operations need: the
// mirror remote of a repo, with a fresh token.
type Credentials interface {
	MirrorCredentials(ctx context.Context, repo gitserver.RepoID) (gitserver.Remote, error)
}

// WithCredentials sets where the GitHub operations get each repo's mirror
// remote. Without it they fail as if no repo had a GitHub link.
func WithCredentials(c Credentials) Option {
	return func(o *options) { o.credentials = c }
}

// WithCommitConfig sets the identity and signing of the commits the git
// side makes itself (a seeded repo's first commit).
func WithCommitConfig(c config.CommitConfig) Option {
	return func(o *options) { o.commit = c }
}

// WithMinFreeBytes sets the free-space low-water mark of the disk at
// disk, where an import's clone lands (the storage core's folder): an
// import is abandoned when free space drops below it mid-clone. 0
// disables the check; "" watches the repo root's disk.
func WithMinFreeBytes(n int64, disk string) Option {
	return func(o *options) { o.minFree, o.diskPath = n, disk }
}

// seedIdentity is the fallback identity of a seeded repo's first commit.
var seedIdentity = gitcmd.Identity{
	AuthorName:     "gitstack",
	AuthorEmail:    "noreply@gitstack.local",
	CommitterName:  "gitstack",
	CommitterEmail: "noreply@gitstack.local",
}

// seedCommitOptions is the configured commit identity, falling back to
// seedIdentity field by field, with the configured signing.
func (o options) seedCommitOptions() gitcmd.CommitOptions {
	identity := gitcmd.Identity{
		AuthorName:     o.commit.AuthorName,
		AuthorEmail:    o.commit.AuthorEmail,
		CommitterName:  o.commit.CommitterName,
		CommitterEmail: o.commit.CommitterEmail,
	}.WithFallback(seedIdentity)
	return gitcmd.CommitOptions{Identity: identity, Signing: o.commit.Signing}
}

// remote asks for repo's mirror remote. A repo with no link (or no
// credentials source at all) is an error.
func (s *Server) remote(ctx context.Context, repo gitserver.RepoID) (string, error) {
	if s.opts.credentials == nil {
		return "", errNoMirror
	}
	r, err := s.opts.credentials.MirrorCredentials(ctx, repo)
	if err != nil {
		return "", err
	}
	if !r.Enabled || r.URL == "" {
		return "", errNoMirror
	}
	return r.URL, nil
}
