package httpapi

import (
	"context"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/alethi-dev/gitstack/internal/log"
	"github.com/alethi-dev/gitstack/internal/server/actionsoidc"
	"github.com/alethi-dev/gitstack/internal/server/checks"
	"github.com/alethi-dev/gitstack/internal/server/cirequests"
	"github.com/alethi-dev/gitstack/internal/server/connect"
	"github.com/alethi-dev/gitstack/internal/server/connect/githubactions"
	"github.com/alethi-dev/gitstack/internal/server/githubapp"
	"github.com/alethi-dev/gitstack/internal/server/integrations"
	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

// A GitHub builder's workflow reports labels and findings to the checks
// API with its run's GitHub Actions OIDC token
// (docs/design/2026-12-05-policy-star-checks.md), never a builder token:
// a token stored as an Actions secret reaches every workflow that runs in
// the mirror, a review's, an approved lane's or a fork's included, and
// could answer any open request of the builder, main's push(p) among
// them. The run's token is bound to the run: the server takes a post only
// for the one check request the run answers.
//
//   - The auth middleware verifies the token (actionsoidc: GitHub's keys,
//     issuer, the server's URL as audience, expiry) and that its
//     repository is the GitHub repository the URL's repo is linked to.
//   - The checks API (actionsPostBuilder) then takes it only for the
//     request the body names, a GitHub builder's of that repo, when the
//     token's commit is the request's, its workflow is the builder's, and
//     its ref is the request's own branch, gitstack/ci/<request id>. A
//     push of the default branch dispatched on the branch itself runs
//     there instead; its token counts only for the run the server ties to
//     the request, the one named "gitstack <request id>" on that commit.

// checksPostRoute is the checks API's POST route, with the repo's
// namespace and name.
var checksPostRoute = regexp.MustCompile(`^/api/v1/repos/([^/]+)/([^/]+)/commits/[0-9a-f]{40,64}/checks$`)

// actionsOIDC is the server's verifier of Actions tokens, made once.
type actionsOIDC struct {
	once sync.Once
	v    *actionsoidc.Verifier
	err  error
}

// WithActionsOIDC sets the verifier of GitHub Actions tokens, a test's.
func (s *Server) WithActionsOIDC(v *actionsoidc.Verifier) {
	s.actionsOIDC.once.Do(func() {})
	s.actionsOIDC.v, s.actionsOIDC.err = v, nil
}

// actionsVerifier is the server's verifier of Actions tokens, for its
// public URL as audience.
func (s *Server) actionsVerifier() (*actionsoidc.Verifier, error) {
	s.actionsOIDC.once.Do(func() {
		aud := ""
		if s.cfg != nil {
			aud = s.cfg.PublicURL
		}
		s.actionsOIDC.v, s.actionsOIDC.err = actionsoidc.New(aud, nil)
	})
	return s.actionsOIDC.v, s.actionsOIDC.err
}

// authActionsOIDC authenticates a checks API post carrying a GitHub
// Actions token (raw) and serves it with no user and an
// integrationPrincipal of the URL's repo that holds the token's claims;
// the checks API picks the builder from the request the body names. A
// token that does not verify, or whose repository is not the one the
// repo is linked to, is denied.
func (s *Server) authActionsOIDC(w http.ResponseWriter, r *http.Request, raw string, next http.Handler) {
	m := checksPostRoute.FindStringSubmatch(r.URL.Path)
	if m == nil || r.Method != http.MethodPost {
		s.deny(w, r)
		return
	}
	v, err := s.actionsVerifier()
	if err != nil {
		log.WarnContext(r.Context(), "checks: no verifier of GitHub Actions tokens", "err", err)
		s.deny(w, r)
		return
	}
	claims, err := v.Verify(r.Context(), raw)
	if err != nil {
		log.InfoContext(r.Context(), "checks: a GitHub Actions token did not verify", "err", err)
		s.deny(w, r)
		return
	}
	rec, ok := s.repos.Get(r.Context(), m[1], m[2])
	if !ok || !rec.GitHubLink.Configured() || !actionsRepoMatches(rec.GitHubLink, claims) {
		s.deny(w, r)
		return
	}
	ctx := context.WithValue(r.Context(), ctxKeyIntegration, integrationPrincipal{RepoID: rec.ID, Actions: &claims})
	ctx = context.WithValue(ctx, ctxKeyAuthVia, "actions_oidc")
	next.ServeHTTP(w, r.WithContext(ctx))
}

// isActionsOIDCRequest reports whether r is a checks API post whose
// bearer credential (token) is shaped like a GitHub Actions token.
func isActionsOIDCRequest(r *http.Request, token string) bool {
	return r.Method == http.MethodPost && actionsoidc.LooksLikeJWT(token) && checksPostRoute.MatchString(r.URL.Path)
}

// actionsRepoMatches reports whether c was issued to a run in link's
// repository: its name, and its id when the link has one.
func actionsRepoMatches(link registry.GitHubLink, c actionsoidc.Claims) bool {
	if !strings.EqualFold(c.Repository, link.Owner+"/"+link.Repo) {
		return false
	}
	return link.RepoID == 0 || c.RepositoryID == strconv.FormatInt(link.RepoID, 10)
}

// actionsPostBuilder is the GitHub builder whose check request id the
// run c was issued to answers, or a refusal: the request must be a
// GitHub builder's of rec, and c's commit, workflow and ref must be the
// request's (actionsBinding).
func (s *Server) actionsPostBuilder(ctx context.Context, rec *registry.Repo, c actionsoidc.Claims, id string) (integrations.Integration, error) {
	if s.ciRequests == nil || s.integrations == nil {
		return integrations.Integration{}, &resultRefusal{503, "no_requests", "this server keeps no check results"}
	}
	req, ok, err := s.ciRequests.GetCheckRequest(ctx, id)
	if err != nil {
		return integrations.Integration{}, err
	}
	if !ok || req.RepoID != rec.ID {
		return integrations.Integration{}, &resultRefusal{404, "unknown_request", "this repository has no check request " + id}
	}
	in, ok, err := s.integrations.Get(ctx, req.IntegrationID)
	if err != nil {
		return integrations.Integration{}, err
	}
	if !ok || in.RepoID != rec.ID || in.Kind != checks.KindGitHub {
		return integrations.Integration{}, &resultRefusal{403, "oidc_mismatch", "check request " + id + " is not a GitHub builder's"}
	}
	if msg := actionsBinding(rec, in, req, c, func() bool { return s.actionsRunAnswers(ctx, rec, req, c) }); msg != "" {
		return integrations.Integration{}, &resultRefusal{403, "oidc_mismatch", msg}
	}
	return in, nil
}

// actionsBinding is why the run c was issued to may not post for check
// request req of GitHub builder in, "" when it may: c's commit is req's,
// its workflow is in's, and its ref is req's own branch; or, for a push
// of rec's default branch dispatched on the branch, the branch, with
// runAnswers saying the run is the one tied to req.
func actionsBinding(rec *registry.Repo, in integrations.Integration, req cirequests.CheckRequest, c actionsoidc.Claims, runAnswers func() bool) string {
	if c.SHA != req.SHA {
		return "the GitHub Actions run is on commit " + c.SHA + ", not the check request's " + req.SHA
	}
	workflow := ".github/workflows/" + in.Settings[githubactions.SettingWorkflow]
	path, ref, ok := strings.Cut(c.WorkflowRef, "@")
	if !ok || ref != c.Ref || !strings.EqualFold(path, c.Repository+"/"+workflow) {
		return "the GitHub Actions run is not of the builder's workflow, " + workflow
	}
	if c.Ref == githubapp.CheckRequestRef(req.ID) {
		return ""
	}
	base := "refs/heads/" + rec.BaseBranch()
	if req.Target == connect.TargetPush && req.Ref == base && c.Ref == base && runAnswers() {
		return ""
	}
	return "the GitHub Actions run is on " + c.Ref + ", not the check request's branch " + githubapp.CheckRequestRef(req.ID)
}

// actionsRunAnswers reports whether c's run is the one GitHub lists for
// req's commit under req's run-name ("gitstack <request id>") on rec's
// default branch, from rec's own repository: the run the server ties to
// a push of the default branch dispatched on the branch
// (recordActionsResult).
func (s *Server) actionsRunAnswers(ctx context.Context, rec *registry.Repo, req cirequests.CheckRequest, c actionsoidc.Claims) bool {
	lister := s.runLister()
	if lister == nil {
		return false
	}
	runs, err := lister.ListActionsRuns(ctx, rec.GitHubLink, req.SHA)
	if err != nil {
		log.WarnContext(ctx, "checks: list Actions runs", "repo", rec.QualifiedName(), "sha", req.SHA, "err", err)
		return false
	}
	for _, run := range runs {
		if strconv.FormatInt(run.ID, 10) != c.RunID {
			continue
		}
		id, ok := githubactions.RequestOfRunName(run.DisplayTitle)
		fromRepo := rec.GitHubLink.RepoID == 0 || (run.HeadRepository != nil && run.HeadRepository.ID == rec.GitHubLink.RepoID)
		return ok && id == req.ID && run.HeadBranch == rec.BaseBranch() && run.HeadSHA == req.SHA && fromRepo
	}
	return false
}
