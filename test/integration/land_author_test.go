//go:build integration

package integration_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/login"
)

// A squash land of an owner branch is authored by the review's author,
// whoever lands it: at their GitHub noreply address when GitHub is
// connected, else at GitStack's noreply address on the server's host (its
// port stripped). The commits' own author email plays no part, and the
// committer stays the server. Neither author posts as themself.
func TestLandAuthoredByTheReviewAuthor(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	dataDir := filepath.Join(home, ".local", "share", "gs")
	envFile := filepath.Join(home, "server.env")
	dbURL := serverDB(t, dataDir)

	var url string
	tokens := map[string]string{}
	proc, err := bootOnFreePort(func(port int) ([]string, string, error) {
		url = fmt.Sprintf("http://127.0.0.1:%d", port)
		envBody := strings.Join(append([]string{
			"GITSTACK_PUBLIC_URL=" + url,
			"GITSTACK_LISTEN=" + fmt.Sprintf("127.0.0.1:%d", port),
			"GITSTACK_SOCKET=" + filepath.Join(dataDir, "server.sock"),
			"GITSTACK_SECRET_KEY=land-author-integration-secret-key",
			"GITSTACK_DATABASE_URL=" + dbURL,
			"GITSTACK_DEV_AUTH=true",
			"GITSTACK_SIGNUP_MODE=open",
			// No demo repo: seeding is most of a cold boot.
			"GITSTACK_SEED_DEMO=false",
		}, storageEnv(dataDir)...), "\n")
		if err := os.WriteFile(envFile, []byte(envBody), 0o600); err != nil {
			return nil, "", fmt.Errorf("write server env: %w", err)
		}
		// Mint before serve: the server reads the users once at boot.
		for _, h := range []string{"lander", "ada", "bo"} {
			tokens[h] = mintTokenWithEnv(t, envFile, h)
		}
		// ada connected GitHub; dev logins carry no GitHub account, so
		// record one the way Connect GitHub would.
		if _, err := openServerDB(t, dataDir).Exec(
			`UPDATE users SET github_id = 4242, github_login = 'ada-gh', display_name = 'Ada Lovelace' WHERE handle = 'ada'`,
		); err != nil {
			return nil, "", fmt.Errorf("link ada's github account: %w", err)
		}
		return append(os.Environ(), "HOME="+home, "GITSTACK_ENV_FILE="+envFile), url, nil
	})
	if err != nil {
		t.Fatalf("server not ready: %v", err)
	}
	t.Cleanup(proc.stop)

	homes := map[string]string{}
	for h, tok := range tokens {
		homes[h] = filepath.Join(home, "users", h)
		if err := os.MkdirAll(homes[h], 0o755); err != nil {
			t.Fatal(err)
		}
		// Not skipping git config installs gs's credential helper for this
		// server in the suite's own global git config, so gs's git finds
		// each user's token.
		if err := login.PersistAt(homes[h], url, tok, false); err != nil {
			t.Fatalf("seed %s creds: %v", h, err)
		}
	}
	gsAs := func(h, dir string, args ...string) string {
		t.Helper()
		out, err := runGSHome(homes[h], dir, args...)
		if err != nil {
			t.Fatalf("gs %v as %s: %v\n%s", args, h, err, out)
		}
		return out
	}
	srv := &planReadOnlyServer{url: url}

	gsAs("lander", t.TempDir(), "repo", "create", "authors")
	bare := serverBare(t, gitServer{dataDir: dataDir, url: url, token: tokens["lander"]}, "lander", "authors")
	seed := t.TempDir()
	mustGitIn(t, seed, "init", "-q", "--initial-branch=main")
	writeFile(t, seed, "README.md", "authors\n")
	mustGitIn(t, seed, "add", "README.md")
	mustGitIn(t, seed, "-c", "user.name=lander", "-c", "user.email=lander@gitstack.test", "commit", "-q", "-m", "bootstrap main")
	mustGitIn(t, seed, "-c", "credential.helper=", "push", "-q",
		strings.Replace(url, "http://", "http://gs:"+tokens["lander"]+"@", 1)+"/lander/authors.git", "HEAD:refs/heads/main")
	for _, h := range []string{"ada", "bo"} {
		if status, body := srv.api(t, "POST", tokens["lander"], "/repos/lander/authors/collaborators",
			map[string]any{"ulid": fetchULIDAt(url, tokens[h]), "role": "write"}); status != 200 {
			t.Fatalf("grant %s write: %d %s", h, status, body)
		}
	}

	land := func(author string) (authorLine, committerLine string) {
		t.Helper()
		parent := t.TempDir()
		gsAs(author, parent, "clone", "lander/authors", "c")
		clone := filepath.Join(parent, "c")
		// The commit's own author is a laptop address, which the land
		// does not copy.
		mustGitIn(t, clone, "config", "user.email", author+"@laptop.example")
		mustGitIn(t, clone, "config", "user.name", author+" laptop")
		gsAs(author, clone, "switch", "-c", author+"-change")
		writeFile(t, clone, author+".txt", author+"\n")
		gsAs(author, clone, "add", author+".txt")
		gsAs(author, clone, "commit", "-m", author+": add a file")
		gsAs(author, clone, "review", "create", "-t", author+": add a file")
		m := loadManifest(t, clone)
		if len(m.Reviews) != 1 {
			t.Fatalf("%s's stack = %+v", author, m.Reviews)
		}
		if status, body := srv.api(t, "POST", tokens["lander"], "/repos/lander/authors/reviews/"+m.Reviews[0].ReviewID+"/land",
			map[string]any{"merge_kind": "squash"}); status != 200 {
			t.Fatalf("land %s's review: %d %s", author, status, body)
		}
		return strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%an <%ae>", "refs/heads/main")),
			strings.TrimSpace(cacheGit(t, bare, "log", "-1", "--format=%cn <%ce>", "refs/heads/main"))
	}
	for _, tc := range []struct{ author, want string }{
		{"ada", "Ada Lovelace <4242+ada-gh@users.noreply.github.com>"},
		{"bo", "bo <bo@users.noreply.127.0.0.1>"},
	} {
		got, committer := land(tc.author)
		if got != tc.want {
			t.Errorf("%s's review landed by lander is authored by %q; want %q", tc.author, got, tc.want)
		}
		if committer != "gitstack-server <server@gitstack>" {
			t.Errorf("%s's land is committed by %q; want the server", tc.author, committer)
		}
	}
}
