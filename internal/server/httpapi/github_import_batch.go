package httpapi

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/identity/users"
	"github.com/alethi-dev/gitstack/internal/server/importbatch"
	uiserver "github.com/alethi-dev/gitstack/ui/server"
)

// ImportBatchImporter is the importbatch.Importer behind the import page's
// batches: each repository goes through ImportGitHubRepo, the same import
// gs repo import and the single-repo web form use, and each new org through
// importOrgNamespace, the same org gate an org import applies. The batch
// adds no guard of its own.
func (s *Server) ImportBatchImporter() importbatch.Importer {
	return batchImporter{s: s}
}

type batchImporter struct{ s *Server }

// caller is the batch owner as the import sees a signed-in user: the
// stored row plus the org roles the auth middleware would load.
func (b batchImporter) caller(ctx context.Context, ownerULID string) (*users.User, bool) {
	u, ok := b.s.users.ByULID(ctx, ownerULID)
	if !ok {
		return nil, false
	}
	if b.s.orgMembers != nil {
		u.OrgMemberships = b.s.orgMembers.MembershipsFor(ctx, u.ULID)
	}
	return u, true
}

func (b batchImporter) ImportRepo(ctx context.Context, ownerULID string, item importbatch.Item) importbatch.Result {
	caller, ok := b.caller(ctx, ownerULID)
	if !ok {
		return importbatch.Result{Code: "user_missing", Message: "The account that started this import no longer exists."}
	}
	rec, err := b.s.ImportGitHubRepo(ctx, uiserver.GitHubImportRequest{
		Caller: caller, Owner: item.GitHubOwner, Repo: item.GitHubRepo, DeferBackfill: true,
	})
	if err != nil {
		return batchRefusal(err)
	}
	return importbatch.Result{Namespace: rec.Namespace, Name: rec.Name}
}

func (b batchImporter) EnsureOrg(ctx context.Context, ownerULID string, item importbatch.Item) importbatch.Result {
	caller, ok := b.caller(ctx, ownerULID)
	if !ok {
		return importbatch.Result{Code: "user_missing", Message: "The account that started this import no longer exists."}
	}
	handle, refusal := b.s.importOrgNamespace(ctx, caller, githubapp.RepoInfo{
		Owner: item.GitHubOwner, InstallationID: item.InstallationID,
		OwnerAvatarURL: item.OwnerAvatarURL, OwnerID: item.OwnerGitHubID,
	})
	if refusal != nil {
		return batchRefusal(refusal)
	}
	return importbatch.Result{Namespace: handle}
}

func (b batchImporter) Backfill(ctx context.Context, ns, name string) error {
	if b.s.ghPoller == nil {
		return nil
	}
	rec, ok := b.s.repos.Get(ctx, ns, name)
	if !ok {
		return nil
	}
	_, err := b.s.ghPoller.Sync(ctx, *rec)
	return err
}

// batchRefusal turns an import failure into the batch item's record. Only
// the admission pool's overload waits and retries: it clears as soon as
// other imports finish. Every other refusal (plan, storage, size,
// membership) is final for the item and the rest of the batch carries on.
func batchRefusal(err error) importbatch.Result {
	var e *uiserver.GitHubRepoError
	if !errors.As(err, &e) {
		return importbatch.Result{Code: "internal", Message: "internal error"}
	}
	res := importbatch.Result{Code: e.Code, Message: e.Message}
	if e.Code == "create_import_overloaded" {
		secs, _ := strconv.Atoi(e.RetryAfter)
		if secs <= 0 {
			secs = 10
		}
		res.RetryAfter = time.Duration(secs) * time.Second
	}
	return res
}
