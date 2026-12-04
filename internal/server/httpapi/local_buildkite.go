package httpapi

import (
	"net/http"
	"strings"

	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite"
	"github.com/alethi-dev/gitstack/internal/server/connect/buildkite/fakebuildkite"
)

// UseLocalBuildkite points the Buildkite connector at the sandbox's
// stand-in for Buildkite (connect/buildkite/fakebuildkite) instead of
// api.buildkite.com, and serves the stand-in's page under
// fakebuildkite.Path, ahead of the router. The connector's calls and the
// stand-in's webhook deliveries both stay in-process. The serve node calls
// it only for GITSTACK_BUILDKITE_MODE=local, which needs dev login.
func (s *Server) UseLocalBuildkite() (*fakebuildkite.Fake, buildkite.CI) {
	fake := fakebuildkite.New(fakebuildkite.Options{
		Token: fakebuildkite.SandboxToken, Scopes: []string{"read_builds", "write_builds"},
		Pipelines: fakebuildkite.SandboxPipelines, Steps: fakebuildkite.SandboxSteps, Client: fakebuildkite.InProcess(s.Handler),
	})
	s.localBuildkite = fake.Handler()
	return fake, buildkite.CI{BaseURL: "http://buildkite.local" + fakebuildkite.Path + "/api",
		Client: fakebuildkite.InProcess(func() http.Handler { return fake.Handler() })}
}

// withLocalBuildkite serves the stand-in's paths from bk and the rest from
// next.
func withLocalBuildkite(bk, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == fakebuildkite.Path || strings.HasPrefix(r.URL.Path, fakebuildkite.Path+"/") {
			bk.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}
