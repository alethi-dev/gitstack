package repoimport

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/alethi-dev/gitstack/internal/gs/config"
	"github.com/alethi-dev/gitstack/internal/gs/repoutil"
)

func TestRunRendersGitHubAppActionErrors(t *testing.T) {
	tests := []struct {
		name   string
		status int
		code   string
		msg    string
	}{
		{
			name:   "installation required",
			status: http.StatusForbidden,
			code:   "github_app_install_required",
			msg:    "Install the GitHub App on this repository, then retry.",
		},
		{
			name:   "app disabled",
			status: http.StatusServiceUnavailable,
			code:   "github_app_disabled",
			msg:    "GitHub App access is not configured.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tt.status)
				fmt.Fprintf(w, `{"error":{"code":%q,"message":%q,"details":{"install_url":"/github/install/start"}}}`, tt.code, tt.msg)
			}))
			defer server.Close()

			_, err := Run(context.Background(), &config.Config{Server: server.URL, Token: "token"}, Options{
				GitHubOwner: "acme",
				GitHubRepo:  "widgets",
			})
			if err == nil {
				t.Fatal("Run() error = nil, want structured server error")
			}
			want := tt.msg + "\nInstall the GitHub App: " + server.URL + "/github/install/start"
			if err.Error() != want {
				t.Fatalf("Run() error = %q, want %q", err, want)
			}
		})
	}
}

func TestRunPreservesFallbackForNonstandardError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream exploded", http.StatusBadGateway)
	}))
	defer server.Close()

	_, err := Run(context.Background(), &config.Config{Server: server.URL}, Options{})
	want := "status 502: upstream exploded"
	if err == nil || err.Error() != want {
		t.Fatalf("Run() error = %v, want %q", err, want)
	}
}

func TestImportErrorOmitsUntrustedInstallURLs(t *testing.T) {
	const (
		server  = "https://gitstack.example"
		message = "Install the GitHub App on this repository, then retry."
	)
	tests := []struct {
		name       string
		server     string
		installURL string
		wantURL    string
	}{
		{
			name:       "canonical root-relative",
			installURL: "/github/install/start",
			wantURL:    server + "/github/install/start",
		},
		{
			name:       "cross-origin absolute",
			installURL: "https://attacker.example/github/install/start",
		},
		{
			name:       "cross-origin absolute with different scheme",
			installURL: "http://gitstack.example/github/install/start",
		},
		{
			name:       "scheme-relative",
			installURL: "//attacker.example/github/install/start",
		},
		{
			name:       "javascript",
			installURL: "javascript:alert(1)",
		},
		{
			name:       "non-web",
			installURL: "mailto:admin@example.com",
		},
		{
			name:       "non-web configured base",
			server:     "ssh://gitstack.example",
			installURL: "/github/install/start",
		},
		{
			name:       "malformed",
			installURL: "%zz",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testServer := tt.server
			if testServer == "" {
				testServer = server
			}
			raw := []byte(fmt.Sprintf(
				`{"error":{"code":"github_app_install_required","message":%q,"details":{"install_url":%q}}}`,
				message,
				tt.installURL,
			))

			err := repoutil.GitHubAPIError(testServer, http.StatusForbidden, raw)
			want := message
			if tt.wantURL != "" {
				want += "\nInstall the GitHub App: " + tt.wantURL
			}
			if err.Error() != want {
				t.Fatalf("GitHubAPIError() = %q, want %q", err, want)
			}
		})
	}
}
