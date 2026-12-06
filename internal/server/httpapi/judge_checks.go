package httpapi

import (
	"context"

	"github.com/alethi-dev/gitstack/internal/policyscript"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
	"github.com/alethi-dev/gitstack/internal/server/review/checkpolicy"
	reviewpolicy "github.com/alethi-dev/gitstack/internal/server/review/policy"
	"github.com/alethi-dev/gitstack/internal/server/review/store"
)

// The judge's side of policy.star's checks
// (docs/design/2026-12-05-policy-star-checks.md, decisions 8, 9, 10 and
// 12): every evaluation of a review reads what its per-review checks
// reported (r.checks, ScriptCheckReader), and a check() requirement is met
// only by a result that answers a request GitStack sent, from the builder
// the script names (requestedReader, checkpolicy.EvaluateRequested).

// builderRequestReader is the store read behind the requested-results
// gate (checks.Store).
type builderRequestReader interface {
	BuilderRequests(ctx context.Context, ns, name string, shas []string) (checks.BuilderRequests, error)
	ReviewChecksVersion(ctx context.Context, repoID string, reviewIDs []string) (string, error)
}

// builderRequests is the store of builders' requests and results, nil
// without one.
func (s *Server) builderRequests() builderRequestReader {
	st, _ := s.checks.(builderRequestReader)
	return st
}

// hasBuilders reports whether rec may hold check requests at all: only a
// repo with a builder (a CI integration) can, so a repo without one reads
// none and costs no query.
func hasBuilders(rec *registry.Repo) bool {
	return rec != nil && rec.CIIntegrations > 0
}

// ScriptCheckReader is rev's reader of r.checks for policy.star
// (ReviewCheckResults at its latest tip, each check's result from the
// builder the base branch's script names, dismissed findings naming their
// dismisser's handle), for reviewpolicy.ScriptFuncs. Nil when rec has no
// builder or this server keeps no check results: there is nothing to read.
func (s *Server) ScriptCheckReader(ctx context.Context, rec *registry.Repo, rev *store.Review) reviewpolicy.CheckReader {
	if rev == nil || len(rev.Patchsets) == 0 || !hasBuilders(rec) || s.ciRequests == nil || s.checkResults() == nil {
		return nil
	}
	tip := rev.Patchsets[len(rev.Patchsets)-1].TipSHA
	return func(pins func() reviewpolicy.CheckPins) (map[string]policyscript.CheckResult, error) {
		return s.ReviewCheckResults(ctx, rec, rev.ReviewID, tip, pins, s.handleAt(ctx))
	}
}

// handleAt resolves an account's ULID to its handle, "" for none.
func (s *Server) handleAt(ctx context.Context) func(string) string {
	resolve := reviewpolicy.UserResolver(ctx, s.users)
	return func(ulid string) string {
		if _, h, ok := resolve(ulid); ok {
			return h
		}
		return ""
	}
}

// reviewChecksVersion is the aggregate's Deps.ChecksVersion.
func (s *Server) reviewChecksVersion(ctx context.Context, rec *registry.Repo, reviewIDs []string) (string, error) {
	st := s.builderRequests()
	if st == nil || rec == nil {
		return "", nil
	}
	return st.ReviewChecksVersion(ctx, rec.ID, reviewIDs)
}

// requestedFor reads rec's builders and their requests on shas when any
// of policies gates on requested results (checkpolicy.Policy.Requested),
// in one read; the zero value otherwise, which costs nothing.
func (s *Server) requestedFor(ctx context.Context, rec *registry.Repo, shas []string, policies ...checkpolicy.Policy) (checks.BuilderRequests, error) {
	want := false
	for _, p := range policies {
		if p.Requested() {
			want = true
			for _, sp := range p.Specs {
				shas = append(append(append(shas, sp.Tip), sp.SameDiff...), sp.Carried...)
			}
		}
	}
	st := s.builderRequests()
	if !want || st == nil || !hasBuilders(rec) {
		return checks.BuilderRequests{}, nil
	}
	return st.BuilderRequests(ctx, rec.Namespace, rec.Name, uniqueNonEmpty(shas))
}

// uniqueNonEmpty is ss without empty strings or repeats, in order.
func uniqueNonEmpty(ss []string) []string {
	out := make([]string, 0, len(ss))
	seen := map[string]bool{}
	for _, s := range ss {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
