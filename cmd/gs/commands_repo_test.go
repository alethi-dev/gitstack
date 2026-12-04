package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/clone"
	"github.com/alethi-dev/gitstack/internal/gs/config"
)

func TestCreateRepoForInitGitHub(t *testing.T) {
	cases := []struct {
		name           string
		visibility     string
		wantVisibility string
	}{
		{"defaults to private", "", "private"},
		{"explicit public passes through", "public", "public"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotAuth string
			var gotBody struct {
				Namespace   string `json:"namespace"`
				Name        string `json:"name"`
				GitHubOwner string `json:"github_owner"`
				Visibility  string `json:"visibility"`
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotMethod, gotPath = r.Method, r.URL.Path
				gotAuth = r.Header.Get("Authorization")
				_ = json.NewDecoder(r.Body).Decode(&gotBody)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"clone_url":"http://`+r.Host+`/acme/payments.git"}`)
			}))
			defer srv.Close()

			cfg := &config.Config{Server: srv.URL, Token: "tok123"}
			url, err := createRepoForInit(context.Background(), cfg, "acme", "payments", true, "octo", tc.visibility)
			if err != nil {
				t.Fatalf("createRepoForInit: %v", err)
			}
			// The GitHub path must use the clone URL the server returned,
			// not one built from the configured server address.
			if url != srv.URL+"/acme/payments.git" {
				t.Errorf("clone URL = %q; want the server-returned URL", url)
			}
			if gotMethod != http.MethodPost || gotPath != "/api/v1/repos/create/github" {
				t.Errorf("request = %s %s; want POST /api/v1/repos/create/github", gotMethod, gotPath)
			}
			if gotAuth != "Bearer tok123" {
				t.Errorf("auth = %q; want %q", gotAuth, "Bearer tok123")
			}
			if gotBody.Namespace != "acme" || gotBody.Name != "payments" {
				t.Errorf("body repo = %s/%s; want acme/payments", gotBody.Namespace, gotBody.Name)
			}
			if gotBody.GitHubOwner != "octo" {
				t.Errorf("github_owner = %q; want octo", gotBody.GitHubOwner)
			}
			if gotBody.Visibility != tc.wantVisibility {
				t.Errorf("visibility = %q; want %q", gotBody.Visibility, tc.wantVisibility)
			}
		})
	}
}

// A clone URL the server sends for gs init --github on another host is
// refused before it becomes the clone's origin.
func TestCreateRepoForInitGitHubRefusesForeignCloneURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"clone_url":"--upload-pack=touch /tmp/x"}`)
	}))
	defer srv.Close()
	cfg := &config.Config{Server: srv.URL, Token: "tok123"}
	_, err := createRepoForInit(context.Background(), cfg, "acme", "payments", true, "octo", "")
	if err == nil || !strings.Contains(err.Error(), "the server sent the clone URL") {
		t.Fatalf("err = %v; want the clone URL refused", err)
	}
}

func TestCreateRepoForInitPlain(t *testing.T) {
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"clone_url":"http://elsewhere.example/zz.git"}`)
	}))
	defer srv.Close()

	cfg := &config.Config{Server: srv.URL, Token: "tok123"}
	url, err := createRepoForInit(context.Background(), cfg, "acme", "payments", false, "", "")
	if err != nil {
		t.Fatalf("createRepoForInit: %v", err)
	}
	if gotPath != "/api/v1/repos" {
		t.Errorf("path = %q; want /api/v1/repos", gotPath)
	}
	// The plain path keeps the historical behavior: build the URL from the
	// configured server, ignore the response body's clone_url.
	if want := clone.BuildCloneURL(srv.URL, "acme", "payments"); url != want {
		t.Errorf("clone URL = %q; want %q", url, want)
	}
}

func TestCloneCreatedRepo(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", src).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	dst := filepath.Join(t.TempDir(), "payments")

	var hydrated []string
	err := cloneCreatedRepo(context.Background(), src, dst, func(_ context.Context, wd string) error {
		hydrated = append(hydrated, wd)
		return nil
	})
	if err != nil {
		t.Fatalf("cloneCreatedRepo: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err != nil {
		t.Errorf("clone destination missing .git: %v", err)
	}
	if len(hydrated) != 1 || hydrated[0] != dst {
		t.Errorf("hydrate calls = %v; want exactly one for %q", hydrated, dst)
	}
}

func TestCloneCreatedRepoCloneFails(t *testing.T) {
	// Destination already exists and is non-empty: git clone refuses, and
	// hydration must not run.
	src := filepath.Join(t.TempDir(), "src.git")
	if out, err := exec.Command("git", "init", "--bare", "--initial-branch=main", src).CombinedOutput(); err != nil {
		t.Fatalf("init bare: %v\n%s", err, out)
	}
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(dst, "occupied.txt"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	hydrateCalls := 0
	err := cloneCreatedRepo(context.Background(), src, dst, func(context.Context, string) error {
		hydrateCalls++
		return nil
	})
	if err == nil {
		t.Fatal("expected an error cloning into a non-empty directory")
	}
	if hydrateCalls != 0 {
		t.Errorf("hydrate ran %d times after a failed clone; want 0", hydrateCalls)
	}
}

// Server warnings print one per line, prefixed, and nothing at all when the
// response carries none (older servers send no warnings field).
func TestPrintServerWarnings(t *testing.T) {
	var buf bytes.Buffer
	printServerWarnings(&buf, nil)
	if buf.Len() != 0 {
		t.Fatalf("no warnings printed %q", buf.String())
	}
	printServerWarnings(&buf, []string{"GitHub will refuse GitStack's pushes to main: ...", "second"})
	if got, want := buf.String(), "warning: GitHub will refuse GitStack's pushes to main: ...\nwarning: second\n"; got != want {
		t.Errorf("printed %q; want %q", got, want)
	}
}
