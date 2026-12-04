package githubapp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/server/repos/registry"
)

func TestWriteTokenPrefersActingToken(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/9/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"itok","expires_at":"2999-01-01T00:00:00Z"}`))
	})
	ts := httptest.NewServer(mux)
	defer ts.Close()

	p := newTestGHProvider(t, ts.URL)
	link := registry.GitHubLink{Owner: "acme", Repo: "site", RepoID: 4242, InstallationID: 9}

	// Acting token present: returned verbatim, issueToken not consulted, and the
	// context stays untagged. A user-token write spends the USER's bucket (id 0),
	// so observeRateLimit must drop its headers rather than poison installation 9.
	got, actingCtx, err := p.writeToken(context.Background(), link, "user-tok")
	if err != nil || got != "user-tok" {
		t.Fatalf("writeToken(acting) = %q, %v; want \"user-tok\", nil", got, err)
	}
	if id := rateLimitInstallation(actingCtx); id != 0 {
		t.Fatalf("writeToken(acting) ctx installation = %d; want 0 (user bucket, untagged)", id)
	}

	// No acting token + a real installation: mints the installation token and
	// tags the context with the installation whose REST budget the write spends.
	tok, botCtx, err := p.writeToken(context.Background(), link, "")
	if err != nil || tok != "itok" {
		t.Fatalf("writeToken(bot) = %q, %v; want \"itok\", nil", tok, err)
	}
	if id := rateLimitInstallation(botCtx); id != 9 {
		t.Fatalf("writeToken(bot) ctx installation = %d; want 9 (installation bucket)", id)
	}

	// No acting token + no installation: falls through to issueToken's error.
	noInstall := registry.GitHubLink{} // InstallationID == 0 → issueToken would error
	if _, _, err := p.writeToken(context.Background(), noInstall, ""); !errors.Is(err, ErrInstallationRequired) {
		t.Fatalf("writeToken(bot, no install) err = %v; want ErrInstallationRequired", err)
	}
}
