package httpapi

import (
	"context"
	"io"
	"net/http"

	"github.com/alethi-dev/gitstack/internal/server/gitserver"
	"github.com/alethi-dev/gitstack/internal/server/vouch"
)

// The vouch gate (docs/design/2026-11-24-vouch.md): with a [vouch] table
// in a repo's policy, a denounced account may not comment, reply or LGTM,
// and an unvouched one may not file issues or push lanes when the table
// requires a vouch for them. The git side's callbacks share this Gate for
// lane pushes (Vouch).

// newVouchGate is the Gate New builds: it reads through the server's git
// side as wired at call time, so the WithGitReads and WithGitOps the serve
// node calls after New are the ones read.
func (s *Server) newVouchGate() *vouch.Gate {
	cfg := vouch.Config{Settings: serverVouchReads{s}, Reads: serverVouchReads{s}, Repos: s.repos, Accounts: serverVouchAccounts{s}}
	if s.cfg != nil {
		cfg.PublicURL = s.cfg.PublicURL
	}
	return vouch.New(cfg)
}

// Vouch is the server's vouch gate, for the git side's callbacks.
func (s *Server) Vouch() *vouch.Gate { return s.vouch }

// serverVouchReads reads the policy and the trust list through the git
// side the server holds now.
type serverVouchReads struct{ s *Server }

func (r serverVouchReads) ReadConfig(ctx context.Context, repo gitserver.RepoID, rev string, paths []string) (gitserver.ConfigFiles, error) {
	return r.s.settings.ReadConfig(ctx, repo, rev, paths)
}

func (r serverVouchReads) ResolveRev(ctx context.Context, repo gitserver.RepoID, rev string) (gitserver.ResolvedRev, error) {
	return r.s.git.ResolveRev(ctx, repo, rev)
}

func (r serverVouchReads) StatBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, error) {
	return r.s.git.StatBlob(ctx, req)
}

func (r serverVouchReads) OpenBlob(ctx context.Context, req gitserver.BlobRequest) (gitserver.BlobInfo, io.ReadCloser, error) {
	return r.s.git.OpenBlob(ctx, req)
}

// serverVouchAccounts finds accounts in the database WithAdminDB wired,
// read at call time; none before it.
type serverVouchAccounts struct{ s *Server }

func (a serverVouchAccounts) ByNames(ctx context.Context, logins, handles []string) ([]vouch.Account, error) {
	if a.s.sqlDB == nil {
		return nil, nil
	}
	return vouch.NewAccounts(a.s.sqlDB).ByNames(ctx, logins, handles)
}

// writeVouchRefusal answers a refused action: 403 (503 when the list could
// not be read) with the refusal's code and message, and in details the
// entry that would let them in, its file, where to ask, and the list that
// denounced them, each when there is one.
func writeVouchRefusal(w http.ResponseWriter, r *vouch.Refusal) {
	details := map[string]any{}
	for k, v := range map[string]string{"entry": r.Entry, "file": r.File, "request_url": r.RequestURL, "source": r.Source} {
		if v != "" {
			details[k] = v
		}
	}
	if len(details) == 0 {
		details = nil
	}
	writeErrDetails(w, r.HTTPStatus(), r.Code, r.Text(), details)
}
